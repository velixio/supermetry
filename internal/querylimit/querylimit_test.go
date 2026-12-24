package querylimit

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// smallPool returns a pool of n connections on a database of its own.
func smallPool(t *testing.T, n int32) *pgxpool.Pool {
	t.Helper()
	base, _ := testpg.New(t)
	config := base.Config()
	config.MaxConns = n
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func sleep(ctx context.Context, db DB, seconds float64) error {
	var out string
	return db.QueryRow(ctx, `select pg_sleep($1)::text`, seconds).Scan(&out)
}

// sleeping counts the statements of this database that still run pg_sleep.
func sleeping(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
where datname = current_database() and pid <> pg_backend_pid() and state = 'active' and query like 'select pg_sleep%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("not in time: %s", what)
}

func (l *Limiter) waitingAndRunning() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.callers {
		n += c.reads
	}
	return n
}

func begin(t *testing.T, l *Limiter, pool *pgxpool.Pool, caller string) (DB, func()) {
	t.Helper()
	db, done, err := l.Begin(WithCaller(context.Background(), caller), pool)
	if err != nil {
		t.Fatalf("%s: %v", caller, err)
	}
	t.Cleanup(done)
	return db, done
}

func TestTimeLimitCancelsTheStatementAndKeepsTheConnection(t *testing.T) {
	pool := smallPool(t, 1)
	l := New(1, 300*time.Millisecond)
	ctx := context.Background()
	var before, after int
	if err := pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	db, done, err := l.Begin(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = sleep(ctx, db, 30)
	done()
	if !IsTimeout(err) || Detail(err) == "" || time.Since(start) > 10*time.Second {
		t.Fatalf("err = %v after %v, want the time limit", err, time.Since(start))
	}
	// The only connection of the pool is the same one, idle and without the limit.
	var timeout string
	if err := pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('statement_timeout')`).Scan(&after, &timeout); err != nil {
		t.Fatal(err)
	}
	if after != before || timeout != "0" {
		t.Fatalf("connection %d with statement_timeout %s, want %d without one", after, timeout, before)
	}
	if n := sleeping(t, pool); n != 0 {
		t.Fatalf("%d statements still run", n)
	}
}

func TestTimeLimitIsForAllStatementsTogether(t *testing.T) {
	pool := smallPool(t, 1)
	l := New(1, 500*time.Millisecond)
	ctx := context.Background()
	db, done, err := l.Begin(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for i := range 100 {
		if err := sleep(ctx, db, 0.1); err != nil {
			if !IsTimeout(err) || i == 0 {
				t.Fatalf("statement %d: %v", i, err)
			}
			return
		}
	}
	t.Fatal("100 statements of 100 ms ran under a limit of 500 ms")
}

func TestPlacesAreSharedBetweenCallers(t *testing.T) {
	pool := smallPool(t, 8) // 4 places, 2 for one caller
	l := New(8, 200*time.Millisecond)
	_, done1 := begin(t, l, pool, "a")
	_, done2 := begin(t, l, pool, "a")
	// a has its share. It waits, but does not keep the others out.
	_, _, err := l.Begin(WithCaller(context.Background(), "a"), pool)
	if !errors.Is(err, errBusy) || Detail(err) == "" {
		t.Fatalf("third read of a: %v, want busy", err)
	}
	begin(t, l, pool, "b")
	begin(t, l, pool, "c")
	if _, _, err := l.Begin(WithCaller(context.Background(), "d"), pool); !errors.Is(err, errBusy) {
		t.Fatalf("fifth read: %v, want busy", err)
	}
	if n := pool.Stat().AcquiredConns(); n != 4 {
		t.Fatalf("%d connections in use, want half of the pool", n)
	}
	done1()
	_, done1 = begin(t, l, pool, "a") // its share is free again
	done1()
	done1() // a second call changes nothing
	begin(t, l, pool, "d")
	if _, _, err := l.Begin(WithCaller(context.Background(), "e"), pool); !errors.Is(err, errBusy) {
		t.Fatalf("read after a double done: %v, want busy", err)
	}
	done2()
	if l.callers["a"] != nil {
		t.Fatal("a has no reads left, but the limiter still remembers it")
	}
}

func TestClientGoneWhileWaiting(t *testing.T) {
	pool := smallPool(t, 2) // 1 place
	l := New(2, time.Minute)
	_, done := begin(t, l, pool, "a")
	ctx, cancel := context.WithCancel(WithCaller(context.Background(), "b"))
	got := make(chan error, 1)
	go func() {
		_, _, err := l.Begin(ctx, pool)
		got <- err
	}()
	eventually(t, "b waits", func() bool { return l.waitingAndRunning() == 2 })
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) || Detail(err) != "" {
		t.Fatalf("err = %v, want canceled", err)
	}
	done()
	if n := l.waitingAndRunning(); n != 0 || len(l.callers) != 0 {
		t.Fatalf("%d reads of %d callers are left", n, len(l.callers))
	}
	_, done = begin(t, l, pool, "c")
	done()
}

func TestClientGoneWhileRunning(t *testing.T) {
	pool := smallPool(t, 2)
	l := New(2, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	db, done, err := l.Begin(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		err := sleep(ctx, db, 60)
		done()
		got <- err
	}()
	eventually(t, "the statement runs", func() bool { return sleeping(t, pool) == 1 })
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	eventually(t, "PostgreSQL stops the statement", func() bool { return sleeping(t, pool) == 0 })
	eventually(t, "the connection is free", func() bool { return pool.Stat().AcquiredConns() == 0 })
	db, done = begin(t, l, pool, "")
	defer done()
	if err := sleep(context.Background(), db, 0); err != nil {
		t.Fatal(err)
	}
}

func TestNoConnectionInTime(t *testing.T) {
	pool := smallPool(t, 1)
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	l := New(1, 100*time.Millisecond)
	if _, _, err := l.Begin(context.Background(), pool); !errors.Is(err, errBusy) {
		t.Fatalf("err = %v, want busy", err)
	}
	if n := l.waitingAndRunning(); n != 0 {
		t.Fatalf("%d reads are left", n)
	}
}

// Writers and alerts use the pool without a place. Reads must leave them
// connections, however many reads there are.
func TestReadsLeaveConnectionsForTheIntake(t *testing.T) {
	pool := smallPool(t, 4)
	l := New(4, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	const reads = 30
	ended := make(chan struct{}, reads)
	for i := range reads {
		go func() {
			defer func() { ended <- struct{}{} }()
			db, done, err := l.Begin(WithCaller(ctx, fmt.Sprint("user:", i)), pool)
			if err != nil {
				return
			}
			defer done()
			_ = sleep(ctx, db, 60)
		}()
	}
	defer func() {
		cancel()
		for range reads {
			<-ended
		}
	}()
	eventually(t, "the places are used up", func() bool {
		return l.waitingAndRunning() == reads && sleeping(t, pool) == 2
	})
	write, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if _, err := pool.Exec(write, `create table intake (n int)`); err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		if _, err := pool.Exec(write, `insert into intake values ($1)`, i); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if n := sleeping(t, pool); n != 2 {
		t.Fatalf("%d reads run after the writes, want 2", n)
	}
}

// After five runs on a connection PostgreSQL would use one plan for all values.
func TestReadsKeepPlansForTheirValues(t *testing.T) {
	pool := smallPool(t, 1)
	limit := New(1, time.Minute)
	for i := range 8 {
		db, done := begin(t, limit, pool, "a")
		var n int
		if err := db.QueryRow(context.Background(), "select count(*) from pg_class where oid = $1", i).Scan(&n); err != nil {
			t.Fatal(err)
		}
		done()
	}
	website := NewPlaces(1).Website(time.Minute)
	for i := range 8 {
		if err := website.Run(context.Background(), pool, time.Minute, func(tx pgx.Tx) error {
			var n int
			return tx.QueryRow(context.Background(), "select count(*) from pg_class where oid = $1", i).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
	}
	var generic, custom int
	if err := pool.QueryRow(context.Background(), `select sum(generic_plans), sum(custom_plans) from pg_prepared_statements where statement like '%pg_class where oid%' and statement not like '%pg_prepared%'`).Scan(&generic, &custom); err != nil {
		t.Fatal(err)
	}
	if generic != 0 || custom != 16 {
		t.Errorf("%d generic and %d custom plans, want 0 and 16", generic, custom)
	}
	var mode string
	if err := pool.QueryRow(context.Background(), "show plan_cache_mode").Scan(&mode); err != nil || mode != "auto" {
		t.Errorf("plan_cache_mode after the reads = %q, %v", mode, err)
	}
}

func TestWaitFitsIntoTheResponse(t *testing.T) {
	for _, c := range []struct{ limit, response, want time.Duration }{
		{10 * time.Second, time.Minute, 30 * time.Second}, // the defaults
		{40 * time.Second, time.Minute, 15 * time.Second},
		{58 * time.Second, time.Minute, time.Second},
		{5 * time.Minute, time.Minute, time.Second}, // does not fit at all
		{5 * time.Minute, 10 * time.Minute, 30 * time.Second},
		{2 * time.Second, time.Minute, 6 * time.Second},
	} {
		if got := New(4, c.limit).Within(c.response).wait; got != c.want {
			t.Errorf("limit %v, response %v: wait %v, want %v", c.limit, c.response, got, c.want)
		}
	}
}
