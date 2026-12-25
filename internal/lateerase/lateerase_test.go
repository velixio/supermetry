package lateerase

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

func TestWaitIsForTransactionsThatHoldTheLock(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := Lock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	// Other writers do not wait for each other.
	if err := pgx.BeginFunc(ctx, pool, func(other pgx.Tx) error { return Lock(ctx, other) }); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Wait(ctx, pool) }()
	select {
	case err := <-done:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Nothing is left behind.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return Lock(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

func TestWaitGivesUp(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := Lock(ctx, tx); err != nil {
			return err
		}
		began := time.Now()
		if err := Wait(ctx, pool); err == nil || time.Since(began) < waitLimit/2 {
			t.Errorf("err = %v after %s", err, time.Since(began))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A long transaction holds up the erasure, but not the writers that come meanwhile, and
// the erasure does not wait for those.
func TestWaitHoldsNobodyUp(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	slow, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(ctx) }()
	if err := Lock(ctx, slow); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Wait(ctx, pool) }()
	time.Sleep(200 * time.Millisecond)
	next, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Rollback(ctx) }()
	began := time.Now()
	if _, err := next.Exec(ctx, `set local lock_timeout='5s'`); err != nil {
		t.Fatal(err)
	}
	if err := Lock(ctx, next); err != nil {
		t.Fatalf("a writer waited %s: %v", time.Since(began), err)
	}
	t.Logf("a writer waited %s", time.Since(began))
	select {
	case err := <-done:
		t.Fatalf("did not wait: %v", err)
	default:
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil { // next is still open
		t.Fatal(err)
	}
}

func TestARowIsLateByEitherClock(t *testing.T) {
	oldMonotonic, oldWall := monotonicSince, wallSince
	defer func() { monotonicSince, wallSince = oldMonotonic, oldWall }()
	now := time.Now()
	if Late(now) || !Late(now.Add(-After)) || !Late(now.Add(-After).Round(0)) || !Late(time.Time{}) {
		t.Fatal("the real clocks")
	}
	for _, c := range []struct {
		name            string
		monotonic, wall time.Duration
		late            bool
	}{
		{"new", time.Second, time.Second, false},
		{"old", After, After, true},
		{"the server was suspended", time.Second, time.Hour, true},
		{"the clock was set back", After, -time.Hour, true},
	} {
		monotonicSince = func(time.Time) time.Duration { return c.monotonic }
		wallSince = func(time.Time) time.Duration { return c.wall }
		if Late(now) != c.late {
			t.Errorf("%s: late = %v", c.name, !c.late)
		}
	}
}

func request(t *testing.T, pool *pgxpool.Pool, user []byte) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into app_erasure_requests(site_id,user_hash,status,requested_by)
values (7,$1,'pending','user:1') on conflict do nothing`, user); err != nil {
		t.Fatal(err)
	}
}

func project(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into orgs(id,name,slug) overriding system value values (1,'O','o');
insert into sites(id,org_id,public_id,name,kind,timezone,retention_class) overriding system value values (7,1,'lateerase001','P','app','UTC',30)`); err != nil {
		t.Fatal(err)
	}
}

// A writer that is not in the list, because it takes the lock after the list was read,
// finds the request, also if its transaction began before the request.
func TestAWriterThatWaitDoesNotSeeFindsTheRequest(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	project(t, pool)
	user := bytes.Repeat([]byte("u"), 32)
	// An administrator has chosen another default.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set default_transaction_isolation='repeatable read'`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, TxOptions)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select count(*) from sites`); err != nil { // its first snapshot
		t.Fatal(err)
	}
	request(t, pool, user)
	if err := Wait(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := Lock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	found, err := Find(ctx, tx, []Row{{Site: 7, Received: time.Now().Add(-time.Hour), User: user}})
	if err != nil || !found[0].User {
		t.Fatalf("found = %+v, %v", found, err)
	}
}

// Writers and erasures at the same time: when the pass of an erasure begins, every row of
// its user is stored already, or is never stored.
func TestNoRowPassesBetweenWaitAndFind(t *testing.T) {
	pool, _ := testpg.New(t)
	project(t, pool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := pool.Exec(ctx, `create table rows_of(user_hash bytea not null)`); err != nil {
		t.Fatal(err)
	}
	const users = 60
	hash := func(n int64) []byte { return bytes.Repeat([]byte{byte(n)}, 32) }
	var user, stored, leftOut atomic.Int64
	var writers sync.WaitGroup
	for range 6 {
		writers.Go(func() {
			for ctx.Err() == nil {
				err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
					if err := Lock(ctx, tx); err != nil {
						return err
					}
					of := hash(user.Load())
					found, err := Find(ctx, tx, []Row{{Site: 7, Received: time.Now().Add(-time.Hour), User: of}})
					if err != nil {
						return err
					}
					if found[0].User {
						leftOut.Add(1)
						return nil
					}
					stored.Add(1)
					_, err = tx.Exec(ctx, `insert into rows_of select $1 from pg_sleep(random()*0.01)`, of)
					return err
				})
				if err != nil && ctx.Err() == nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for n := range int64(users) {
		user.Store(n)
		time.Sleep(20 * time.Millisecond)
		request(t, pool, hash(n))
		if err := Wait(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `delete from rows_of where user_hash=$1`, hash(n)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	writers.Wait()
	var left int
	if err := pool.QueryRow(context.Background(), `select count(*) from rows_of`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows are left, %v", left, err)
	}
	if stored.Load() == 0 || leftOut.Load() == 0 {
		t.Errorf("stored %d, left out %d: the test did not test anything", stored.Load(), leftOut.Load())
	}
	t.Logf("stored %d, left out %d", stored.Load(), leftOut.Load())
}

// Only this lock, in this database, counts, and a role without any rights sees it.
func TestTheListOfHolders(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	begin := func(pool *pgxpool.Pool) pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}
	reader := begin(pool)
	role := pgx.Identifier{fmt.Sprintf("late_erase_%d", time.Now().UnixNano())}.Sanitize()
	if _, err := reader.Exec(ctx, `create role `+role+` nosuperuser; set local role `+role); err != nil { // rolled back at the end
		t.Fatal(err)
	}
	var super bool
	if err := reader.QueryRow(ctx, `select rolsuper or pg_has_role(current_user,'pg_monitor','usage') from pg_roles where rolname=current_user`).Scan(&super); err != nil || super {
		t.Fatalf("the role has rights: %v, %v", super, err)
	}
	mine := func(tx pgx.Tx) (id string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select virtualtransaction from pg_locks where pid=pg_backend_pid() limit 1`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	listed := func(id string) bool {
		t.Helper()
		var holders []string
		if err := reader.QueryRow(ctx, holdersSQL).Scan(&holders); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(holders, id)
	}

	other := begin(pool)
	if _, err := other.Exec(ctx, `select pg_advisory_xact_lock_shared($1),pg_advisory_xact_lock_shared(0,$2)`, lockID+1000, lockID); err != nil {
		t.Fatal(err)
	}
	if listed(mine(other)) {
		t.Error("another lock counts")
	}
	holder := begin(pool)
	if err := Lock(ctx, holder); err != nil {
		t.Fatal(err)
	}
	if !listed(mine(holder)) {
		t.Error("the holder is not listed for a role without rights")
	}

	config := pool.Config()
	config.ConnConfig.Database = "postgres"
	config.ConnConfig.RuntimeParams = map[string]string{}
	elsewhere, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(elsewhere.Close)
	far := begin(elsewhere)
	if err := Lock(ctx, far); err != nil {
		t.Fatal(err)
	}
	if listed(mine(far)) {
		t.Error("a holder in another database counts")
	}
}
