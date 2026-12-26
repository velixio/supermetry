package obsquota

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// A stop has 90 seconds for everything, so Close may not wait for a flush under way for as
// long as that flush may take. What it had to cut off is written once, if there is time.
func TestCloseDuringAFlush(t *testing.T) {
	const limit = 4 * time.Second
	for name, test := range map[string]struct {
		release time.Duration // of the lock that the flush waits for; 0 is after Close
		silent  bool          // the database does not answer either
	}{
		"the flush ends soon":          {release: limit / 8},
		"the flush takes too long":     {release: limit * 3 / 4},
		"the database stays busy":      {},
		"the database does not answer": {silent: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appquota0001','App','UTC',30,'app')`); err != nil {
				t.Fatal(err)
			}
			lock, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Rollback(ctx) }()
			if _, err := lock.Exec(ctx, `lock table obs_ingest_daily in exclusive mode`); err != nil {
				t.Fatal(err)
			}

			linked, link := testpg.Linked(t, pool)
			tr := New(linked, nil)
			tr.flushEvery, tr.closeLimit = 10*time.Millisecond, limit
			tr.Take(1, ClassLogs, 100, 0)
			tr.Start()
			for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
				if err := pool.QueryRow(ctx, `select exists(select 1 from pg_locks where relation='obs_ingest_daily'::regclass and not granted)`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
			}
			tr.Take(1, ClassLogs, 11, 0) // during the flush
			if test.silent {
				link.Silence()
			}
			released := make(chan error, 1)
			if test.release > 0 {
				time.AfterFunc(test.release, func() { released <- lock.Rollback(ctx) })
			}
			begin := time.Now()
			tr.Close()
			if took := time.Since(begin); took > limit+limit/4 {
				t.Errorf("Close took %s, its limit is %s", took, limit)
			}
			if test.release == 0 {
				return
			}
			if err := <-released; err != nil {
				t.Fatal(err)
			}
			var stored int64
			if err := pool.QueryRow(ctx, `select coalesce(sum(accepted),0)::bigint from obs_ingest_daily where site_id=1`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 111 {
				t.Errorf("%d log records are counted, want 111", stored)
			}
		})
	}
}

func TestAConnectionFallsSilentAtTheCommit(t *testing.T) {
	testpg.SilentCommit(t, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.Counter {
		if _, err := direct.Exec(t.Context(), `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appquota0001','App','UTC',30,'app')`); err != nil {
			t.Fatal(err)
		}
		tr := New(linked, nil)
		tr.flushEvery = 10 * time.Millisecond
		return testpg.Counter{Add: func() { tr.Take(1, ClassLogs, 1, 0) }, Start: tr.Start, Stop: func() { tr.CloseBy(time.Now().Add(30 * time.Second)) },
			Count: `select coalesce(sum(accepted),0)::bigint from obs_ingest_daily where site_id=1`}
	})
}
