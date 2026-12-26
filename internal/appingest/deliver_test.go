package appingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/testpg"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// captureLog returns what is logged during the test.
func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	out := &lockedBuffer{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return out
}

// holdConnections takes every connection of the pool until the returned
// function gives them back.
func holdConnections(t *testing.T, pool *pgxpool.Pool) func() {
	t.Helper()
	var held []*pgxpool.Conn
	for range pool.Config().MaxConns {
		c, err := pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	done := false
	free := func() {
		if !done {
			done = true
			for _, c := range held {
				c.Release()
			}
		}
	}
	t.Cleanup(free)
	return free
}

func runWriter(t *testing.T, w *Writer) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// deliverAll delivers batch and tries the waiting events until none is left or
// ctx ends. It returns the events that are not settled.
func deliverAll(ctx context.Context, w *Writer, batch []Queued) []Queued {
	var left []Queued
	if len(batch) > 0 {
		left = w.deliver(ctx, ctx, batch)
	}
	for len(left) == 0 && w.waiting.count > 0 && ctx.Err() == nil {
		sleep(ctx, time.Until(w.waiting.next))
		w.retryWaiting(ctx)
	}
	return append(left, w.waiting.takeAll()...)
}

func lostEvents(t *testing.T) func() uint64 {
	before := health.AppIngestWriteFailed.Load()
	return func() uint64 { return health.AppIngestWriteFailed.Load() - before }
}

func batchOf(ids ...string) []Queued {
	var out []Queued
	for i, id := range ids {
		out = append(out, queued(id, "fp", "1.0.0", testNow.Add(-time.Hour+time.Duration(i)*time.Second), 1))
	}
	return out
}

// The case that lost 262 of 400 accepted events: no connection for longer than
// an attempt waits, several times over, then the database is back.
func TestWriterKeepsEventsWhileNoConnectionIsFree(t *testing.T) {
	pool, in, _ := writerFixture(t)
	w := NewWriter(pool, in, WriterConfig{FlushEvery: 10 * time.Millisecond})
	w.attemptLimit = 50 * time.Millisecond
	lost := lostEvents(t)
	free := holdConnections(t, pool)
	stop := runWriter(t, w)
	for i := range 50 {
		if got := in.Accept(appSite(nil), "k", testNow, ev(fmt.Sprint("e", i))); got.Reason != "" {
			t.Fatal(got)
		}
	}
	time.Sleep(time.Second)
	free()
	waitFor(t, in.Settled)
	stop()
	if n := countEvents(t, pool); n != 50 || lost() != 0 {
		t.Fatalf("stored %d of 50, %d counted as lost", n, lost())
	}
}

func TestWriterKeepsEventsWhileTheTableIsLocked(t *testing.T) {
	pool, in, _ := writerFixture(t)
	w := NewWriter(pool, in, WriterConfig{FlushEvery: 10 * time.Millisecond})
	w.attemptLimit = 100 * time.Millisecond
	lost := lostEvents(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `lock table app_issues in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	stop := runWriter(t, w)
	for i := range 30 {
		e := ev(fmt.Sprint("e", i))
		e.Occurrences = 2
		in.Accept(appSite(nil), "k", testNow, e)
	}
	time.Sleep(time.Second)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, in.Settled)
	stop()
	var issues int64
	if err := pool.QueryRow(ctx, `select coalesce(sum(event_count),0) from app_issues`).Scan(&issues); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, pool); n != 30 || issues != 60 || lost() != 0 {
		t.Fatalf("stored %d of 30, issue count %d of 60, %d counted as lost", n, issues, lost())
	}
}

// During an outage the memory in use is bounded by the queue size, counting the
// events in the writer's hands, and the rest is refused.
func TestAFullQueueRefusesDuringAnOutageAndRecovers(t *testing.T) {
	pool, _, _ := writerFixture(t)
	in := NewIntake(Config{QueueSize: 20, KeyBudgetPerMinute: 1000})
	w := NewWriter(pool, in, WriterConfig{BatchSize: 5, FlushEvery: 10 * time.Millisecond})
	w.attemptLimit = 50 * time.Millisecond
	lost := lostEvents(t)
	free := holdConnections(t, pool)
	stop := runWriter(t, w)
	accepted := 0
	for round := range 10 {
		for i := range 10 {
			if in.Accept(appSite(nil), "k", testNow, ev(fmt.Sprintf("%d-%d", round, i))).Reason == "" {
				accepted++
			}
		}
		time.Sleep(20 * time.Millisecond) // the writer takes events off the queue meanwhile
	}
	if accepted != 20 {
		t.Fatalf("accepted %d events with room for 20", accepted)
	}
	free()
	waitFor(t, in.Settled)
	if got := in.Accept(appSite(nil), "k", testNow, ev("9-9")); got.Reason != "" {
		t.Fatalf("a refused event must be welcome after the outage: %+v", got)
	}
	stop()
	if n := countEvents(t, pool); n != 21 || lost() != 0 {
		t.Fatalf("stored %d of 21, %d counted as lost", n, lost())
	}
	if held := in.places.Load(); held != 0 {
		t.Fatalf("%d places still held", held)
	}
}

func TestOneBadEventLosesOnlyItself(t *testing.T) {
	pool, in, w := writerFixture(t)
	drops := dropstats.New(pool, dropstats.Options{})
	in.dropStats = drops
	logged := captureLog(t)
	for name, spoil := range map[string]func(*Event){
		"refused by the database": func(e *Event) { e.Release = "secret-marker\x00" },
		"broken constraint":       func(e *Event) { e.Kind = "secret-marker" },
		"impossible time":         func(e *Event) { e.TS = time.Date(300000, 1, 1, 0, 0, 0, 0, time.UTC) },
		"over a database limit":   func(e *Event) { e.Fingerprint = strings.Repeat(incompressible(), 40) },
	} {
		t.Run(name, func(t *testing.T) {
			lost := lostEvents(t)
			if _, err := pool.Exec(context.Background(), `truncate app_events`); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for i := range 64 {
				ids = append(ids, fmt.Sprint(name, i))
			}
			batch := batchOf(ids...)
			spoil(&batch[37].Event)
			if left := deliverAll(context.Background(), w, batch); len(left) != 0 {
				t.Fatalf("%d events left", len(left))
			}
			if n := countEvents(t, pool); n != 63 || lost() != 1 {
				t.Fatalf("stored %d of 63 good events, %d counted as lost", n, lost())
			}
		})
	}
	if s := logged.String(); strings.Contains(s, "secret-marker") || !strings.Contains(s, "the database refuses them") {
		t.Fatalf("log = %s", s)
	}
	if err := drops.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var invalid int
	if err := pool.QueryRow(context.Background(), `select sum(count) from site_drop_daily where site_id=7 and reason='app_invalid'`).Scan(&invalid); err != nil || invalid != 4 {
		t.Fatalf("Data health counts %d, want 4 (%v)", invalid, err)
	}
}

func incompressible() string {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "%x", i*7919*104729)
	}
	return b.String()
}

// The good events of every project are written before the refused ones of any
// project are searched for.
func TestRefusedEventsOfOneProjectDoNotHoldUpTheOthers(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	lost := lostEvents(t)
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(8,1,'appsite00002','B','UTC',30,'app'),(9,1,'appsite00003','C','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 60 {
		ids = append(ids, fmt.Sprint("e", i))
	}
	batch := batchOf(ids...)
	for i := range batch {
		batch[i].SiteID = int32(7 + i%3)
		if i%3 == 0 && i%2 == 0 {
			batch[i].Event.Kind = "refused"
		}
	}
	calls, others := 0, 0 // the transaction after which the other projects were stored
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		calls++
		err := pgx.BeginFunc(ctx, pool, fn)
		var n int
		if e := pool.QueryRow(ctx, `select count(*) from app_events where site_id<>7`).Scan(&n); e != nil {
			t.Error(e)
		}
		if n == 40 && others == 0 {
			others = calls
		}
		return err
	}
	if left := deliverAll(ctx, w, batch); len(left) != 0 {
		t.Fatalf("%d left", len(left))
	}
	// The whole batch, then each of the three projects once.
	if others == 0 || others > 4 {
		t.Errorf("the other projects were stored after %d transactions, want at most 4", others)
	}
	if n := countEvents(t, pool); n != 50 || lost() != 10 {
		t.Errorf("stored %d of 50, %d lost, want 10", n, lost())
	}
}

// The database refuses everything for a reason of its own and recovers at any
// point of a pass: no event is taken for a bad one.
func TestARecoveryDuringAPassLosesNothing(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	lost := lostEvents(t)
	internal := &pgconn.PgError{Code: "XX000", Message: "injected"}
	stored := 0
	for _, pattern := range []struct{ off, on, offAgain int }{{1, 1000, 0}, {1, 1, 9}, {1, 4, 9}, {1, 9, 30}} {
		// Single events are tried twice, so a pass over 8 takes at most 23.
		for off := pattern.off; off <= 25; off++ {
			calls := 0
			w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
				calls++
				if calls <= off || calls > off+pattern.on && calls <= off+pattern.on+pattern.offAgain {
					return internal
				}
				return pgx.BeginFunc(ctx, pool, fn)
			}
			var ids []string
			for i := range 8 {
				ids = append(ids, fmt.Sprintf("%v-%d-%d", pattern, off, i))
			}
			if left := deliverAll(ctx, w, batchOf(ids...)); len(left) != 0 {
				t.Fatalf("%d left", len(left))
			}
			stored += 8
			if n := countEvents(t, pool); n != stored || lost() != 0 {
				t.Fatalf("%+v, off for %d transactions: stored %d of %d, %d lost", pattern, off, n, stored, lost())
			}
		}
	}
}

// Sessions need fewer tables than errors, so a stored session proves nothing
// about a refused error.
func TestAStoredSessionPutsNoBlameOnErrors(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	lost := lostEvents(t)
	if _, err := pool.Exec(ctx, `create function refuse() returns trigger language plpgsql as $$ begin raise exception 'injected'; end $$;
create trigger refuse before insert on app_issues for each row execute function refuse()`); err != nil {
		t.Fatal(err)
	}
	batch := batchOf("a", "b", "session")
	batch[2].Event.Kind, batch[2].Event.Fingerprint = "session", ""
	_, err := w.store(ctx, firstAttempt, batch)
	if w.waiting.count != 2 || err == nil || lost() != 0 || countEvents(t, pool) != 1 {
		t.Fatalf("%d wait, %d lost, %d stored, err %v", w.waiting.count, lost(), countEvents(t, pool), err)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse on app_issues`); err != nil {
		t.Fatal(err)
	}
	if left := deliverAll(ctx, w, nil); len(left) != 0 || countEvents(t, pool) != 3 {
		t.Fatalf("%d left, %d stored of 3", len(left), countEvents(t, pool))
	}
}

// A batch that takes longer than the database allows is stored in smaller parts,
// and an event that is too slow alone does not hold up the others.
func TestASlowDatabaseGetsSmallerBatches(t *testing.T) {
	pool, _, w := writerFixture(t)
	lost := lostEvents(t)
	if _, err := pool.Exec(context.Background(), `create function slow() returns trigger language plpgsql as $$ begin
perform pg_sleep(case when new.event_id = 'e0' then 5 else 0.01 end); return new; end $$;
create trigger slow before insert on app_events for each row execute function slow()`); err != nil {
		t.Fatal(err)
	}
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local statement_timeout = '400ms'`); err != nil {
				return err
			}
			return fn(tx)
		})
	}
	var ids []string
	for i := range 100 {
		ids = append(ids, fmt.Sprint("e", i))
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			var n int
			if pool.QueryRow(ctx, `select count(*) from app_events`).Scan(&n) == nil && n == 99 {
				cancel()
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	left := deliverAll(ctx, w, batchOf(ids...))
	if n := countEvents(t, pool); n != 99 || len(left) != 1 || left[0].Event.ID != "e0" || lost() != 0 {
		t.Fatalf("stored %d of 99, %d left, %d lost", n, len(left), lost())
	}
}

// A database that refuses everything for a reason of its own is not taken for
// bad events, however often it does.
func TestADatabaseThatRefusesEverythingLosesNothing(t *testing.T) {
	pool, in, w := writerFixture(t)
	ctx := context.Background()
	lost := lostEvents(t)
	if _, err := pool.Exec(ctx, `alter table app_issue_hashes rename to away`); err != nil {
		t.Fatal(err)
	}
	stop := runWriter(t, w)
	for i := range 8 {
		in.Accept(appSite(nil), "k", testNow, ev(fmt.Sprint("e", i)))
	}
	time.Sleep(1500 * time.Millisecond)
	if in.places.Load() != 8 || lost() != 0 {
		t.Fatalf("holding %d of 8, %d lost", in.places.Load(), lost())
	}
	if _, err := pool.Exec(ctx, `alter table away rename to app_issue_hashes`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, in.Settled)
	stop()
	if n := countEvents(t, pool); n != 8 || lost() != 0 {
		t.Fatalf("stored %d of 8, %d lost", n, lost())
	}
}

// A single event in a partition that retention dropped meanwhile fails once,
// because the writer remembers the partition.
func TestALoneEventSurvivesADroppedPartition(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	lost := lostEvents(t)
	old := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	deliverAll(ctx, w, []Queued{queued("a", "fp", "1", old, 1)})
	if _, err := pool.Exec(ctx, `drop table app_events_202603`); err != nil {
		t.Fatal(err)
	}
	deliverAll(ctx, w, []Queued{queued("b", "fp", "1", old, 1)})
	if n := countEvents(t, pool); n != 1 || lost() != 0 {
		t.Fatalf("stored %d of 1, %d lost", n, lost())
	}
}

// commitWith replaces the commit of the first n transactions.
func commitWith(w *Writer, n int, commit func(ctx context.Context, tx pgx.Tx) error) *int {
	calls := 0
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		calls++
		if calls > n {
			return pgx.BeginFunc(ctx, w.pool, fn)
		}
		tx, err := w.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return commit(ctx, tx)
	}
	return &calls
}

func TestAnUnclearCommitStoresNothingTwiceAndLosesNothing(t *testing.T) {
	lostAnswer := errors.New("injected: the answer got lost")
	for name, commit := range map[string]func(context.Context, pgx.Tx) error{
		"committed": func(ctx context.Context, tx pgx.Tx) error {
			return errors.Join(tx.Commit(ctx), lostAnswer)
		},
		"rolled back": func(ctx context.Context, tx pgx.Tx) error {
			return errors.Join(tx.Rollback(ctx), lostAnswer)
		},
		"still running, then committed": func(_ context.Context, tx pgx.Tx) error {
			time.AfterFunc(700*time.Millisecond, func() { _ = tx.Commit(context.Background()) })
			return io.ErrUnexpectedEOF
		},
		"still running, then rolled back": func(_ context.Context, tx pgx.Tx) error {
			time.AfterFunc(700*time.Millisecond, func() { _ = tx.Rollback(context.Background()) })
			return io.ErrUnexpectedEOF
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			lost := lostEvents(t)
			calls := commitWith(w, 1, commit)
			batch := batchOf("a", "b", "c")
			if left := deliverAll(context.Background(), w, batch); len(left) != 0 {
				t.Fatalf("%d left", len(left))
			}
			if n, issue := countEvents(t, pool), readIssue(t, pool, "fp"); n != 3 || issue.EventCount != 3 || lost() != 0 {
				t.Fatalf("events %d, issue count %d, want 3 and 3; %d lost, %d transactions", n, issue.EventCount, lost(), *calls)
			}
		})
	}
}

// The network path dies at commit and the database does not notice. It ends the
// transaction itself after a while, so the writer goes on.
func TestATransactionLeftOpenDoesNotStopTheWriter(t *testing.T) {
	pool, _, w := writerFixture(t)
	lost := lostEvents(t)
	w.silenceLimit = 500 * time.Millisecond
	var open pgx.Tx
	commitWith(w, 1, func(_ context.Context, tx pgx.Tx) error { open = tx; return io.ErrUnexpectedEOF })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	left := deliverAll(ctx, w, batchOf("a", "b", "c"))
	_ = open.Rollback(context.Background())
	if n, issue := countEvents(t, pool), readIssue(t, pool, "fp"); len(left) != 0 || n != 3 || issue.EventCount != 3 || lost() != 0 {
		t.Fatalf("%d left, stored %d of 3, issue count %d, %d lost", len(left), n, issue.EventCount, lost())
	}
}

func TestTheDatabaseIsToldToNoticeADeadConnection(t *testing.T) {
	pool, _, w := writerFixture(t)
	var idle, probe string
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := fn(tx); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select current_setting('idle_in_transaction_session_timeout'), current_setting('tcp_keepalives_idle')`).Scan(&idle, &probe)
		})
	}
	if err := w.flush(context.Background(), batchOf("a")); err != nil {
		t.Fatal(err)
	}
	if idle != "10s" || probe != "10" {
		t.Fatalf("idle limit %q, keepalive after %q", idle, probe)
	}
}

// After a crash the database can give the id of a transaction it never recorded
// to another one, or not know the id at all.
func TestACommitTheDatabaseForgotIsWrittenAgain(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	var other string
	if err := pool.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	for _, xid := range []string{other, "99999999999"} {
		stored, err := w.committed(ctx, &unclearCommit{xid: xid, sample: batchOf("a")[0], cause: io.EOF})
		if err != nil || stored {
			t.Fatalf("xid %s: stored=%v err=%v", xid, stored, err)
		}
	}
}

func TestShutdownEndsInTimeAndSaysWhatIsLost(t *testing.T) {
	pool, _, _ := writerFixture(t)
	drops := dropstats.New(pool, dropstats.Options{})
	in := NewIntake(Config{QueueSize: 100, DropStats: drops})
	w := NewWriter(pool, in, WriterConfig{BatchSize: 4, FlushEvery: 10 * time.Millisecond})
	w.attemptLimit, w.shutdownLimit = 100*time.Millisecond, 400*time.Millisecond
	logged := captureLog(t)
	lost := lostEvents(t)
	free := holdConnections(t, pool)
	stop := runWriter(t, w)
	for i := range 11 {
		e := ev(fmt.Sprint("e", i))
		e.Release = "secret-marker"
		in.Accept(appSite(nil), "k", testNow, e)
	}
	time.Sleep(150 * time.Millisecond)
	started := time.Now()
	stop()
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("shutdown took %v with a limit of 400ms", took)
	}
	if got := in.Accept(appSite(nil), "k", testNow, ev("late")); !got.QueueFull {
		t.Fatalf("accepted after the shutdown: %+v", got)
	}
	if lost() != 11 || !strings.Contains(logged.String(), "lost=11") || strings.Contains(logged.String(), "secret-marker") {
		t.Fatalf("%d counted as lost, log = %s", lost(), logged.String())
	}
	free()
	if err := drops.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `select count from site_drop_daily where site_id=7 and reason='app_rate_limited'`).Scan(&n); err != nil || n != 12 {
		t.Fatalf("Data health counts %d, want 11 lost and 1 refused (%v)", n, err)
	}
}

// The database comes back during the shutdown: a write that waits for its next
// attempt is tried at once, and everything is stored.
func TestShutdownStoresWhatIsThere(t *testing.T) {
	pool, in, _ := writerFixture(t)
	w := NewWriter(pool, in, WriterConfig{BatchSize: 4, FlushEvery: 10 * time.Millisecond})
	w.attemptLimit = 50 * time.Millisecond
	lost := lostEvents(t)
	free := holdConnections(t, pool)
	stop := runWriter(t, w)
	for i := range 11 {
		in.Accept(appSite(nil), "k", testNow, ev(fmt.Sprint("e", i)))
	}
	time.AfterFunc(500*time.Millisecond, free)
	time.Sleep(200 * time.Millisecond)
	stop()
	if n := countEvents(t, pool); n != 11 || lost() != 0 {
		t.Fatalf("stored %d of 11, %d lost", n, lost())
	}
}

func TestAnUnclearCommitAtShutdownIsReportedAsUnclear(t *testing.T) {
	_, in, w := writerFixture(t)
	w.flushEvery, w.shutdownLimit = 10*time.Millisecond, 200*time.Millisecond
	logged := captureLog(t)
	lost := lostEvents(t)
	var open pgx.Tx
	commitWith(w, 1, func(_ context.Context, tx pgx.Tx) error { open = tx; return io.ErrUnexpectedEOF })
	stop := runWriter(t, w)
	in.Accept(appSite(nil), "k", testNow, ev("a"))
	waitFor(t, func() bool { return strings.Contains(logged.String(), "asking the database") })
	stop()
	_ = open.Rollback(context.Background())
	if lost() != 0 || !strings.Contains(logged.String(), "lost=0 unclear=1") {
		t.Fatalf("%d lost, log = %s", lost(), logged.String())
	}
}

func TestPlacesAreHeldForARequest(t *testing.T) {
	in := NewIntake(Config{QueueSize: 3})
	site := appSite(nil)
	p, ok := in.Reserve(site, testNow, 2)
	if !ok {
		t.Fatal("no room in an empty queue")
	}
	if got := in.Accept(site, "k", testNow, ev("other")); got.Reason != "" {
		t.Fatal(got)
	}
	if got := in.Accept(site, "k", testNow, ev("one too many")); !got.QueueFull {
		t.Fatalf("took a place that was promised: %+v", got)
	}
	before := health.AppIngestQueueFull.Load()
	if _, ok := in.Reserve(site, testNow, 2); ok || health.AppIngestQueueFull.Load() != before+2 {
		t.Fatal("a refused request must count its events")
	}
	later := p.Split()
	for _, id := range []string{"a", "b"} {
		from := p
		if id == "b" {
			from = later
		}
		if got := from.Accept(site, "k", testNow, ev(id)); got.Reason != "" {
			t.Fatalf("%s: %+v", id, got)
		}
		from.Release()
	}
	if len(drain(in)) != 3 || in.places.Load() != 0 {
		t.Fatalf("places held: %d", in.places.Load())
	}
	// A request can ask for more than the queue holds and still be served.
	if p, ok := in.Reserve(site, testNow, 50); !ok || in.places.Load() != 3 {
		t.Fatalf("ok=%v places=%d", ok, in.places.Load())
	} else {
		p.Release()
	}
}

func TestBlame(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want fault
	}{
		{context.DeadlineExceeded, faultDatabase},
		{&pgconn.ConnectError{}, faultDatabase},
		{io.ErrUnexpectedEOF, faultDatabase},
		{&pgconn.PgError{Code: "57P01"}, faultDatabase},
		{&pgconn.PgError{Code: "53300"}, faultDatabase},
		{&pgconn.PgError{Code: "25006"}, faultDatabase},
		{&pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}, faultDatabase},
		{&pgconn.PgError{Code: "57014", Message: "COPY from stdin failed: unable to encode"}, faultUnsure},
		{&pgconn.PgError{Code: "42P01"}, faultDatabase},
		{&pgconn.PgError{Code: "42501"}, faultDatabase},
		{&pgconn.PgError{Code: "XX000"}, faultUnsure},
		{errors.New("something else"), faultUnsure},
		{&pgconn.PgError{Code: "22021"}, faultEvent},
		{&pgconn.PgError{Code: "23514"}, faultEvent},
	} {
		if got := blame(fmt.Errorf("write: %w", tc.err)); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestDescribeQuotesNoData(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("upsert: %w", &pgconn.PgError{Code: "22P02", Message: `invalid input "secret-marker"`, Detail: "secret-marker"}),
		fmt.Errorf("unable to encode secret-marker: %w", errors.New("secret-marker")),
	} {
		if s := describe(err); s == "" || strings.Contains(s, "secret-marker") {
			t.Errorf("describe = %q", s)
		}
	}
}

// The database is back 1.6 seconds after the stop began. The writer finds that out soon, so
// that there is time left to write. Pauses that go on growing would end after 1.5 s and 3.1 s.
func TestAStopTriesEventsSoonAfterTheDatabaseIsBack(t *testing.T) {
	const away = 1600 * time.Millisecond
	for name, cause := range map[string]error{"away": io.EOF, "with an unclear error": &pgconn.PgError{Code: "XX000"}} {
		t.Run(name, func(t *testing.T) {
			pool, in, _ := writerFixture(t)
			w := NewWriter(pool, in, WriterConfig{FlushEvery: 10 * time.Millisecond})
			var back atomic.Pointer[time.Time]
			tried := make(chan struct{}, 1)
			w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
				if at := back.Load(); at == nil || time.Now().Before(*at) {
					select {
					case tried <- struct{}{}:
					default:
					}
					return cause
				}
				return pgx.BeginFunc(ctx, pool, fn)
			}
			stop := runWriter(t, w)
			in.Accept(appSite(nil), "k", testNow, ev("a"))
			<-tried
			at := time.Now().Add(away)
			back.Store(&at)
			stop()
			if late, n := time.Since(at), countEvents(t, pool); n != 1 || late > time.Second {
				t.Errorf("%d of 1 stored, %s after the database was back", n, late)
			}
		})
	}
	t.Run("a commit without an answer", func(t *testing.T) {
		pool, in, _ := writerFixture(t)
		var xid string
		if err := pool.QueryRow(t.Context(), `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
			t.Fatal(err)
		}
		linked, link := testpg.Linked(t, pool)
		for _, tt := range []struct{ stop, back time.Duration }{{0, away}, {3400 * time.Millisecond, 3300 * time.Millisecond}} {
			w := NewWriter(linked, in, WriterConfig{})
			stopping := make(chan struct{})
			w.tries = dbretry.Tries{Stopping: stopping}
			link.Set(true)
			at := time.Now().Add(max(tt.stop, tt.back))
			time.AfterFunc(tt.stop, func() { close(stopping) })
			time.AfterFunc(tt.back, func() { link.Set(false) })
			_, err := w.committed(t.Context(), &unclearCommit{xid: xid, sample: batchOf("a")[0], cause: io.EOF})
			if late := time.Since(at); err != nil || late > time.Second {
				t.Errorf("stop after %s, back after %s: %v, known %s later", tt.stop, tt.back, err, late)
			}
		}
	})
}
