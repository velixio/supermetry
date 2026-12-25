package appmonitors

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

// link stands between a pool and the database.
type link struct {
	mu     sync.Mutex
	down   bool
	open   map[net.Conn]bool
	commit bool // cut the connection after the answer to the next commit
	cuts   int
	dial   pgconn.DialFunc
}

func (l *link) set(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
	for c := range l.open {
		if down {
			_ = c.Close()
			delete(l.open, c)
		}
	}
}

func (l *link) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return nil, &net.OpError{Op: "dial", Err: errors.New("refused by the test")}
	}
	c, err := l.dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	w := &linkedConn{Conn: c, l: l}
	l.open[w] = true
	return w, nil
}

type linkedConn struct {
	net.Conn
	l   *link
	cut atomic.Bool
}

func (c *linkedConn) Write(p []byte) (int, error) {
	c.l.mu.Lock()
	if c.l.commit && bytes.Contains(p, []byte("commit\x00")) {
		c.l.commit = false
		c.l.cuts++
		c.cut.Store(true)
	}
	c.l.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *linkedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == nil && c.cut.Load() { // the database answered, so it has committed
		_ = c.Conn.Close()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

// newLinked returns a fixture whose store reaches the database through l. The pool of
// the fixture does not.
func newLinked(t *testing.T) (*fixture, *link) {
	t.Helper()
	f := newFixture(t)
	config := f.pool.Config()
	l := &link{open: map[net.Conn]bool{}, dial: config.ConnConfig.DialFunc}
	config.ConnConfig.DialFunc = l.Dial
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.store = NewStore(pool, func() time.Time { return f.now })
	return f, l
}

type dropCounts struct {
	mu sync.Mutex
	m  map[dropstats.Reason]int
}

func (d *dropCounts) drop(_ int32, _ time.Time, reason dropstats.Reason) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.m == nil {
		d.m = map[dropstats.Reason]int{}
	}
	d.m[reason]++
}

func (d *dropCounts) String() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprint(d.m)
}

func every(slug, at string) CheckIn {
	return CheckIn{SiteID: 7, Slug: slug, Environment: "production", ID: NewUUID(), Status: StatusOK, At: ts(at), Config: intervalCfg("1 minute", 1, 5)}
}

func (f *fixture) stored(t *testing.T, status string) (n int) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `select count(*) from app_checkins where status=$1`, status).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func await(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

func TestCheckInsWaitForTheDatabase(t *testing.T) {
	f, l := newLinked(t)
	var drops dropCounts
	w := NewWriter(f.store, 0, nil, drops.drop)
	defer w.Close()
	w.Enqueue(every("job", "2026-11-20T10:00:00Z"))
	await(t, "the first check-in", func() bool { return f.stored(t, StatusOK) == 1 })
	l.set(true)
	for i := range 30 {
		w.Enqueue(every("job", fmt.Sprintf("2026-11-20T10:01:%02dZ", i)))
		time.Sleep(100 * time.Millisecond)
	}
	l.set(false)
	await(t, "all check-ins", func() bool { return f.stored(t, StatusOK) == 31 })
	if drops.String() != "map[]" {
		t.Errorf("drops: %s", &drops)
	}
}

func TestStoppingWriterUsesItsTime(t *testing.T) {
	f, l := newLinked(t)
	var drops dropCounts
	w := NewWriter(f.store, 0, nil, drops.drop)
	l.set(true)
	for i := range 10 {
		w.Enqueue(every("job", fmt.Sprintf("2026-11-20T10:01:%02dZ", i)))
	}
	time.AfterFunc(5*time.Second, func() { l.set(false) })
	w.Close()
	if n := f.stored(t, StatusOK); n != 10 || drops.String() != "map[]" {
		t.Errorf("stored %d of 10, drops %s", n, &drops)
	}
}

func TestStoppingWriterCountsWhatIsLost(t *testing.T) {
	f, l := newLinked(t)
	var drops dropCounts
	stats := &countStats{}
	w := NewWriter(f.store, 0, stats, drops.drop)
	l.set(true)
	for i := range 10 {
		w.Enqueue(every("job", fmt.Sprintf("2026-11-20T10:01:%02dZ", i)))
	}
	began := time.Now()
	w.Close()
	if took := time.Since(began); took < shutdownTimeout-time.Second || took > shutdownTimeout+3*time.Second {
		t.Errorf("the stop took %s", took)
	}
	if want := fmt.Sprint(map[dropstats.Reason]int{dropstats.AppNotStored: 10}); drops.String() != want || stats.get("checkin_write_failed") != 10 {
		t.Errorf("drops %s, failed %d", &drops, stats.get("checkin_write_failed"))
	}
}

func TestCommitWithoutAnAnswerIsStoredOnce(t *testing.T) {
	f, l := newLinked(t)
	var drops dropCounts
	w := NewWriter(f.store, 0, nil, drops.drop)
	w.Enqueue(every("job", "2026-11-20T10:00:00Z"))
	await(t, "the first check-in", func() bool { return f.stored(t, StatusOK) == 1 })
	failed := every("job", "2026-11-20T10:01:00Z")
	failed.Status = StatusError
	l.mu.Lock()
	l.commit = true
	l.mu.Unlock()
	w.Enqueue(failed)
	w.Close()
	if l.cuts != 1 {
		t.Fatalf("%d commits cut", l.cuts)
	}
	if n, events := f.stored(t, StatusError), f.events(t); n != 1 || len(events) != 1 || drops.String() != "map[]" {
		t.Errorf("stored %d, events %v, drops %s", n, events, &drops)
	}
}

// The database refuses one check-in; the others go on, and the refused one is counted.
func TestRefusedCheckInIsNotStored(t *testing.T) {
	f, _ := newLinked(t)
	var drops dropCounts
	w := NewWriter(f.store, 0, nil, drops.drop)
	w.Enqueue(every("job", "2026-11-20T10:00:00Z"))
	bad := every("job", "2026-11-20T10:01:00Z")
	bad.Release = "a\x00b"
	w.Enqueue(bad)
	w.Enqueue(every("job", "2026-11-20T10:02:00Z"))
	w.Close()
	if want := fmt.Sprint(map[dropstats.Reason]int{dropstats.AppNotStored: 1}); f.stored(t, StatusOK) != 2 || drops.String() != want {
		t.Errorf("stored %d, drops %s", f.stored(t, StatusOK), &drops)
	}
}

// A job reports on time, but the database is away. Nothing may call it missed when the
// database is back, whichever comes first, the writer or the sweep.
func TestJobOnTimeIsNotMissedAfterAnOutage(t *testing.T) {
	f, l := newLinked(t)
	w := NewWriter(f.store, 0, nil, nil)
	defer w.Close()
	w.Enqueue(every("job", "2026-11-20T10:00:00Z"))
	await(t, "the first check-in", func() bool { return f.stored(t, StatusOK) == 1 })
	l.set(true)
	w.Enqueue(every("job", "2026-11-20T10:01:00Z"))
	time.Sleep(4 * time.Second) // the writer pauses for seconds now
	f.now = ts("2026-11-20T10:02:30Z")
	l.set(false)
	if err := Job(f.store, w).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ok, missed := f.stored(t, StatusOK), f.stored(t, StatusMissed); ok != 2 || missed != 0 {
		t.Errorf("ok %d, missed %d", ok, missed)
	}
	f.now = ts("2026-11-20T10:03:30Z") // this time the job did not run
	if err := Job(f.store, w).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if missed := f.stored(t, StatusMissed); missed != 1 {
		t.Errorf("missed %d, want 1", missed)
	}
}

func TestSweepWaitsOnlyForEarlierCheckIns(t *testing.T) {
	rec := &fakeRecorder{release: make(chan struct{})}
	w := NewWriter(rec, 0, nil, nil)
	usable := func(context.Context) bool { return true }
	if ok, err := w.settled(t.Context(), 0, usable); !ok || err != nil {
		t.Fatal("nothing waits")
	}
	w.Enqueue(CheckIn{})
	go func() {
		time.Sleep(200 * time.Millisecond)
		w.Enqueue(CheckIn{}) // later: never recorded before the wait ends
		rec.release <- struct{}{}
	}()
	if ok, err := w.settled(t.Context(), 10*time.Second, usable); !ok || err != nil {
		t.Errorf("settled = %v, %v", ok, err)
	}
	// A writer that never gets on does not hold up the sweep for good.
	began := time.Now()
	if ok, _ := w.settled(t.Context(), 1500*time.Millisecond, usable); ok || time.Since(began) > 5*time.Second {
		t.Errorf("settled = %v after %s", ok, time.Since(began))
	}
	// The time in which the database cannot be used does not count.
	asked := 0
	began = time.Now()
	if ok, _ := w.settled(t.Context(), 1500*time.Millisecond, func(context.Context) bool { asked++; return asked > 2 }); ok || time.Since(began) < 3*time.Second {
		t.Errorf("settled = %v after %s", ok, time.Since(began))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.settled(ctx, time.Minute, usable); err == nil {
		t.Error("a stop ends the wait")
	}
	close(rec.release)
	w.Close()
}

// Somebody holds the lock of one monitor: its check-ins wait, in order, the others are
// stored, and the sweep says nothing about this monitor.
func TestLockedMonitorHoldsUpOnlyItself(t *testing.T) {
	f, _ := newLinked(t)
	f.store.lockWait = 100 * time.Millisecond
	w := NewWriter(f.store, 0, nil, nil)
	w.Enqueue(every("locked", "2026-11-20T10:00:00Z"))
	w.Enqueue(every("free", "2026-11-20T10:00:00Z"))
	await(t, "the first check-ins", func() bool { return f.stored(t, StatusOK) == 2 })
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `select from app_monitors where slug='locked' for update`); err != nil {
		t.Fatal(err)
	}
	failed := every("locked", "2026-11-20T10:01:10Z")
	failed.Status = StatusError
	w.Enqueue(failed)
	w.Enqueue(every("locked", "2026-11-20T10:01:20Z"))
	w.Enqueue(every("free", "2026-11-20T10:01:00Z"))
	await(t, "the free monitor", func() bool { return f.stored(t, StatusOK) == 3 })
	if !w.keeps(7, "locked", "production") || w.keeps(7, "free", "production") {
		t.Error("only the locked monitor waits")
	}
	if missed, _, err := f.store.sweep(t.Context(), ts("2026-11-20T10:02:30Z"), w.keeps); missed != 0 || err != nil {
		t.Errorf("missed %d, %v", missed, err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	await(t, "the locked monitor", func() bool { return f.stored(t, StatusOK) == 4 })
	w.Close()
	var status []string
	for _, e := range f.events(t) {
		status = append(status, e.Status)
	}
	if got := strings.Join(status, " "); got != "error ok" {
		t.Errorf("events %q, want the failure before the recovery", got)
	}
}

// After the limit the sweep looks at the monitor again, and its check-ins are given up
// only if the database takes others.
func TestSetAsideHasALimit(t *testing.T) {
	rec := &slugRecorder{refuse: "locked"}
	var drops dropCounts
	w := NewWriter(rec, 3, nil, drops.drop)
	w.Enqueue(CheckIn{Slug: "locked"})
	await(t, "it is set aside", func() bool { return w.keeps(0, "locked", "") })
	w.Enqueue(CheckIn{Slug: "locked"})
	await(t, "the second one too", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.asideCount == 2 })
	if !w.Enqueue(CheckIn{Slug: "other"}) {
		t.Error("one place is free")
	}
	await(t, "the other monitor", func() bool { return rec.count("other") == 1 })
	w.mu.Lock()
	a := w.aside[monitorKey{0, "locked", ""}]
	a.since = a.since.Add(-keepLimit)
	w.mu.Unlock()
	if w.keeps(0, "locked", "") {
		t.Error("the sweep leaves the monitor out for good")
	}
	rec.allow()
	w.Close()
	if n := rec.count("locked"); n != 2 || drops.String() != "map[]" {
		t.Errorf("stored %d, drops %s", n, &drops)
	}
}

func TestCheckInThatIsNeverTakenIsGivenUp(t *testing.T) {
	rec := &slugRecorder{refuse: "locked"}
	var drops dropCounts
	w := NewWriter(rec, 0, nil, drops.drop)
	w.limit = 500 * time.Millisecond
	w.Enqueue(CheckIn{Slug: "locked"})
	time.Sleep(time.Second)
	if drops.String() != "map[]" {
		t.Error("given up although the database took nothing since")
	}
	w.Enqueue(CheckIn{Slug: "other"})
	want := fmt.Sprint(map[dropstats.Reason]int{dropstats.AppNotStored: 1})
	await(t, "it is given up", func() bool { return drops.String() == want })
	w.Close()
}

type slugRecorder struct {
	mu     sync.Mutex
	refuse string
	stored map[string]int
}

func (r *slugRecorder) Record(_ context.Context, ci CheckIn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ci.Slug == r.refuse {
		return &pgconn.PgError{Code: "55P03"}
	}
	if r.stored == nil {
		r.stored = map[string]int{}
	}
	r.stored[ci.Slug]++
	return nil
}

func (r *slugRecorder) allow() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse = ""
}

func (r *slugRecorder) count(slug string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stored[slug]
}

// silentAtRollback stops answering at the first rollback. The connection stays open.
type silentAtRollback struct {
	net.Conn
	silent *atomic.Bool
	lost   atomic.Bool
}

func (c *silentAtRollback) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "rollback") {
		c.silent.Store(true)
	}
	if c.silent.Load() {
		c.lost.Store(true)
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *silentAtRollback) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if c.lost.Load() && err == nil {
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}

func TestStopDoesNotWaitForARollback(t *testing.T) {
	f := newFixture(t)
	config := f.pool.Config()
	dial, silent := config.ConnConfig.DialFunc, &atomic.Bool{}
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &silentAtRollback{Conn: conn, silent: silent}, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { go pool.Close() }) // it waits for a connection that is stuck
	w := NewWriter(NewStore(pool, nil), 0, nil, nil)
	unknown := every("unknown", "2026-11-20T10:00:00Z")
	unknown.Config = nil // refused, with a rollback
	w.Enqueue(unknown)
	await(t, "the rollback", silent.Load)
	done := make(chan struct{})
	go func() { w.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("the stop waits for the answer to a rollback")
	}
}

// lockedRecorder refuses every check-in of some projects, after a wait.
type lockedRecorder struct {
	mu     sync.Mutex
	locked map[int32]bool
	tries  map[int32]int
	stored map[int32][]string
}

func (r *lockedRecorder) Record(_ context.Context, ci CheckIn) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tries[ci.SiteID]++
	if r.locked[ci.SiteID] {
		time.Sleep(20 * time.Millisecond)
		return &pgconn.PgError{Code: "55P03"}
	}
	r.stored[ci.SiteID] = append(r.stored[ci.SiteID], ci.Slug+" "+ci.ID)
	return nil
}

// Each locked monitor costs a wait. A project with many of them must not use up the time
// of the others.
func TestLockedProjectHoldsUpOnlyItself(t *testing.T) {
	rec := &lockedRecorder{locked: map[int32]bool{7: true, 8: true}, tries: map[int32]int{}, stored: map[int32][]string{}}
	w := NewWriter(rec, 0, nil, nil)
	const monitors = 45
	for _, id := range []string{"1", "2"} {
		for i := range monitors {
			w.Enqueue(CheckIn{SiteID: 7, Slug: fmt.Sprint("m", i), ID: id})
		}
	}
	w.Enqueue(CheckIn{SiteID: 8, Slug: "one"})
	w.Enqueue(CheckIn{SiteID: 9, Slug: "other"})
	stored := func(site int32) int {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.stored[site])
	}
	await(t, "the other project", func() bool { return stored(9) == 1 })
	rec.mu.Lock()
	if rec.tries[7] > 10 {
		t.Errorf("%d tries of the locked project came first", rec.tries[7])
	}
	rec.locked[8] = false // it does not have to wait for a try of each monitor of project 7
	before := rec.tries[7]
	rec.mu.Unlock()
	await(t, "the second project", func() bool { return stored(8) == 1 })
	rec.mu.Lock()
	if n := rec.tries[7] - before; n > 5 {
		t.Errorf("%d tries of the locked project came before the second one", n)
	}
	rec.locked[7] = false
	rec.mu.Unlock()
	await(t, "the locked project", func() bool { return stored(7) == 2*monitors })
	seen := map[string]bool{}
	for _, s := range rec.stored[7] {
		if slug, id, _ := strings.Cut(s, " "); id == "2" && !seen[slug+" 1"] {
			t.Errorf("the second check-in of %s was stored first", slug)
		}
		seen[s] = true
	}
	w.Enqueue(CheckIn{SiteID: 7, Slug: "new"})
	await(t, "a new monitor", func() bool { return stored(7) == 2*monitors+1 })
	w.Close()
	if len(w.locked) != 0 {
		t.Errorf("still locked: %v", w.locked)
	}
}

// During a restart two servers can run at once. The old one stores a check-in after the
// new one has stored a later check-in of the same monitor.
func TestOlderCheckInDoesNotMoveTheSlotBack(t *testing.T) {
	hourly := func(at, status string) CheckIn {
		ci := every("hourly", at)
		ci.Config, ci.Status = intervalCfg("1 hour", 1, 5), status
		return ci
	}
	for _, tc := range []struct {
		name, sweep, late string
		newer             bool
	}{
		{name: "a newer one is stored", late: "2026-11-20T10:00:00Z", newer: true},
		{name: "after a missed one, and a newer one is stored", sweep: "2026-11-20T10:02:00Z", late: "2026-11-20T10:00:00Z", newer: true},
		{name: "after a missed one that covers several slots", sweep: "2026-11-20T15:30:00Z", late: "2026-11-20T10:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.now = ts("2026-11-20T16:00:00Z")
			record := func(ci CheckIn) {
				t.Helper()
				if err := f.store.Record(t.Context(), ci); err != nil {
					t.Fatal(err)
				}
			}
			next := func() (at time.Time) {
				t.Helper()
				if err := f.pool.QueryRow(t.Context(), `select next_expected_at from app_monitors`).Scan(&at); err != nil {
					t.Fatal(err)
				}
				return at
			}
			record(hourly("2026-11-20T09:00:00Z", StatusOK))
			if tc.sweep != "" {
				if missed, _, err := f.store.Sweep(t.Context(), ts(tc.sweep)); missed != 1 || err != nil {
					t.Fatalf("missed %d, %v", missed, err)
				}
			}
			if tc.newer {
				record(hourly("2026-11-20T11:00:00Z", StatusOK))
			}
			before := next()
			record(hourly(tc.late, StatusOK))
			if after := next(); !after.Equal(before) {
				t.Errorf("the next slot moved from %s to %s", before, after)
			}
		})
	}
}

// With many locked projects the first tries alone would take longer than the sweep waits.
func TestManyLockedProjectsCostLittle(t *testing.T) {
	const projects = 14
	rec := &lockedRecorder{locked: map[int32]bool{}, tries: map[int32]int{}, stored: map[int32][]string{}}
	w := NewWriter(rec, 0, nil, nil)
	rec.mu.Lock()
	for site := range int32(projects) {
		rec.locked[site] = true
	}
	rec.mu.Unlock()
	for i := range 5 {
		for site := range int32(projects) {
			w.Enqueue(CheckIn{SiteID: site, Slug: fmt.Sprint("m", i)})
		}
	}
	w.Enqueue(CheckIn{SiteID: 100, Slug: "free"})
	await(t, "the free project", func() bool { rec.mu.Lock(); defer rec.mu.Unlock(); return len(rec.stored[100]) == 1 })
	rec.mu.Lock()
	tries := 0
	for _, n := range rec.tries {
		tries += n
	}
	clear(rec.locked)
	rec.mu.Unlock()
	if tries > 2*projects {
		t.Errorf("%d tries came before the free project", tries)
	}
	w.Close()
}

// The clock of the server was a day ahead for one sweep, or for one check-in. The next
// check-in corrects the monitor, so that a job that then stops is reported on time.
func TestClockThatWasAheadIsCorrected(t *testing.T) {
	crontab := &Config{ScheduleType: ScheduleCrontab, Schedule: "0 * * * *", TZ: "UTC", MarginMinutes: 1, MaxRuntimeMinutes: 5}
	for name, config := range map[string]*Config{"interval": intervalCfg("1 hour", 1, 5), "crontab": crontab} {
		for _, wrong := range []string{"sweep", "check-in"} {
			t.Run(name+"/"+wrong, func(t *testing.T) {
				f := newFixture(t)
				record := func(at string) {
					t.Helper()
					ci := every("hourly", at)
					ci.Config, f.now = config, ts(at)
					if err := f.store.Record(t.Context(), ci); err != nil {
						t.Fatal(err)
					}
				}
				sweep := func(at string, want int) {
					t.Helper()
					f.now = ts(at)
					if missed, _, err := f.store.Sweep(t.Context(), f.now); missed != want || err != nil {
						t.Fatalf("%s: missed %d, %v, want %d", at, missed, err, want)
					}
				}
				record("2026-11-20T09:00:00Z")
				if wrong == "sweep" {
					sweep("2026-11-21T09:30:00Z", 1)
				} else {
					record("2026-11-21T09:30:00Z")
				}
				record("2026-11-20T10:00:00Z")
				var last, next time.Time
				if err := f.pool.QueryRow(t.Context(), `select last_checkin_at, next_expected_at from app_monitors`).Scan(&last, &next); err != nil {
					t.Fatal(err)
				}
				if !last.Equal(ts("2026-11-20T10:00:00Z")) || !next.Equal(ts("2026-11-20T11:00:00Z")) {
					t.Errorf("last %s, next %s", last.UTC(), next.UTC())
				}
				sweep("2026-11-20T10:30:00Z", 0)
				sweep("2026-11-20T11:02:00Z", 1)
			})
		}
	}
}

// The end of a run corrects the monitor too, whether the clock was ahead during the run or
// already when it began.
func TestEndOfARunCorrectsAClockThatWasAhead(t *testing.T) {
	crontab := &Config{ScheduleType: ScheduleCrontab, Schedule: "0 * * * *", TZ: "UTC", MarginMinutes: 1, MaxRuntimeMinutes: 30}
	for name, tc := range map[string]struct {
		config      *Config
		start, next string
	}{
		"interval, during the run": {intervalCfg("1 hour", 1, 30), "2026-11-20T09:00:00Z", "2026-11-20T10:00:00Z"},
		"crontab, during the run":  {crontab, "2026-11-20T09:00:00Z", "2026-11-20T10:00:00Z"},
		"interval, at the start":   {intervalCfg("1 hour", 1, 30), "2026-11-21T09:00:00Z", "2026-11-20T10:10:00Z"},
		"crontab, at the start":    {crontab, "2026-11-21T09:00:00Z", "2026-11-20T10:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			run := every("hourly", tc.start)
			run.Config = tc.config
			record := func(at, status string) {
				t.Helper()
				run.At, run.Status, f.now = ts(at), status, ts(at)
				if err := f.store.Record(t.Context(), run); err != nil {
					t.Fatal(err)
				}
			}
			sweep := func(at time.Time, want int) {
				t.Helper()
				f.now = at
				if missed, _, err := f.store.Sweep(t.Context(), at); missed != want || err != nil {
					t.Fatalf("%s: missed %d, %v, want %d", at, missed, err, want)
				}
			}
			record(tc.start, StatusInProgress)
			if tc.start < "2026-11-21" {
				sweep(ts("2026-11-21T09:30:00Z"), 1)
			}
			record("2026-11-20T09:10:00Z", StatusOK)
			var last, next time.Time
			if err := f.pool.QueryRow(t.Context(), `select last_checkin_at, next_expected_at from app_monitors`).Scan(&last, &next); err != nil {
				t.Fatal(err)
			}
			if !last.Equal(run.At) || !next.Equal(ts(tc.next)) {
				t.Errorf("last %s, next %s", last.UTC(), next.UTC())
			}
			sweep(ts(tc.next).Add(-time.Minute), 0)
			sweep(ts(tc.next).Add(2*time.Minute), 1)
		})
	}
}

// The same without a check-in after the clock was corrected: the sweep brings the slot back,
// and the next missed run reaches the threshold on time.
func TestSweepCorrectsAClockThatWasAhead(t *testing.T) {
	for name, tc := range map[string]struct {
		config     Config
		due, quiet string
	}{
		"interval": {*intervalCfg("1 hour", 1, 5), "2026-11-20T10:35:00Z", "2026-11-20T10:30:00Z"},
		"crontab":  {Config{ScheduleType: ScheduleCrontab, Schedule: "0 * * * *", TZ: "UTC", MarginMinutes: 1, MaxRuntimeMinutes: 5}, "2026-11-20T10:02:00Z", "2026-11-20T09:59:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tc.config.FailureThreshold = 2
			sweep := func(at string, want int) {
				t.Helper()
				f.now = ts(at)
				if missed, _, err := f.store.Sweep(t.Context(), f.now); missed != want || err != nil {
					t.Fatalf("%s: missed %d, %v, want %d", at, missed, err, want)
				}
			}
			ci := every("hourly", "2026-11-20T09:00:00Z")
			ci.Config, f.now = &tc.config, ci.At
			if err := f.store.Record(t.Context(), ci); err != nil {
				t.Fatal(err)
			}
			sweep("2026-11-21T09:30:00Z", 1)
			sweep("2026-11-20T09:31:00Z", 0)
			sweep(tc.quiet, 0)
			if n := len(f.events(t)); n != 0 {
				t.Errorf("%d events below the threshold", n)
			}
			sweep(tc.due, 1)
			if e := f.events(t); len(e) != 1 || e[0].Status != StatusMissed {
				t.Errorf("events %v", e)
			}
		})
	}
}

// A sweep that began before the job ran waits for the writer until the database is back. The
// check-in is then later than the time of the sweep, but not in the future.
func TestSweepThatWaitedLeavesTheSlot(t *testing.T) {
	for name, config := range map[string]*Config{
		"interval": intervalCfg("1 hour", 1, 5),
		"crontab":  {ScheduleType: ScheduleCrontab, Schedule: "0 * * * *", TZ: "UTC", MarginMinutes: 1, MaxRuntimeMinutes: 5},
	} {
		t.Run(name, func(t *testing.T) {
			f, l := newLinked(t)
			var clock atomic.Pointer[time.Time]
			set := func(at string) { now := ts(at); clock.Store(&now) }
			var began atomic.Bool
			asked := make(chan struct{})
			f.store.now = func() time.Time {
				if began.CompareAndSwap(true, false) {
					defer close(asked)
				}
				return *clock.Load()
			}
			w := NewWriter(f.store, 0, nil, nil)
			defer w.Close()
			send := func(slug, at string) {
				t.Helper()
				ci := every(slug, at)
				ci.Config = config
				if !w.Enqueue(ci) {
					t.Fatal("the queue is full")
				}
			}
			set("2026-11-20T09:00:00Z")
			send("hourly", "2026-11-20T09:00:00Z")
			await(t, "the first check-in", func() bool { return f.stored(t, StatusOK) == 1 })

			l.set(true)
			set("2026-11-20T09:55:00Z")
			send("other", "2026-11-20T09:55:00Z") // the sweep waits for this one
			swept := make(chan error, 1)
			began.Store(true) // the next to ask for the time is the sweep: nothing can be stored now
			go func() { swept <- Job(f.store, w).Run(t.Context()) }()
			<-asked
			set("2026-11-20T10:00:00Z")
			send("hourly", "2026-11-20T10:00:00Z")
			set("2026-11-20T10:10:00Z")
			l.set(false)
			if err := <-swept; err != nil {
				t.Fatal(err)
			}
			await(t, "all check-ins", func() bool { return f.stored(t, StatusOK) == 3 })
			for _, at := range []string{"2026-11-20T10:11:00Z", "2026-11-20T10:59:00Z"} {
				set(at)
				if _, _, err := f.store.Sweep(t.Context(), ts(at)); err != nil {
					t.Fatal(err)
				}
			}
			// The other job does not run again, so it is missed.
			var next time.Time
			var n int
			if err := f.pool.QueryRow(t.Context(), `select next_expected_at, (select count(*) from app_checkins c where c.monitor_id=m.id and c.status='missed')
from app_monitors m where slug='hourly'`).Scan(&next, &n); err != nil {
				t.Fatal(err)
			}
			if n != 0 || !next.Equal(ts("2026-11-20T11:00:00Z")) {
				t.Errorf("%d missed, next %s", n, next.UTC())
			}
		})
	}
}

// A long run ends after the clock was ahead, and later runs have checked in since it began.
func TestEndOfALongRunCountsFromTheLatestRun(t *testing.T) {
	for name, config := range map[string]*Config{
		"interval": intervalCfg("1 hour", 1, 600),
		"crontab":  {ScheduleType: ScheduleCrontab, Schedule: "0 * * * *", TZ: "UTC", MarginMinutes: 1, MaxRuntimeMinutes: 600},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			record := func(id, at, status string) {
				t.Helper()
				f.now = ts(at)
				if err := f.checkin(t, at, id, status, config); err != nil {
					t.Fatal(err)
				}
			}
			record(id1, "2026-11-20T09:00:00Z", StatusInProgress)
			record(id2, "2026-11-20T10:00:00Z", StatusOK)
			record(id3, "2026-11-20T11:00:00Z", StatusOK)
			f.sweep(t, "2026-11-21T11:30:00Z") // the wrong clock
			record(id1, "2026-11-20T11:45:00Z", StatusOK)
			var next time.Time
			if err := f.pool.QueryRow(t.Context(), `select next_expected_at from app_monitors`).Scan(&next); err != nil {
				t.Fatal(err)
			}
			if !next.Equal(ts("2026-11-20T12:00:00Z")) {
				t.Errorf("next %s", next.UTC())
			}
			if missed, _ := f.sweep(t, "2026-11-20T11:46:00Z"); missed != 0 {
				t.Error("a job that ran on time is reported as missed")
			}
			if missed, _ := f.sweep(t, "2026-11-20T12:02:00Z"); missed != 1 {
				t.Error("the run at 12:00 is not reported as missed")
			}
		})
	}
}

// Only a slot that the clock put too far away moves.
func TestSweepLeavesOtherSlots(t *testing.T) {
	f := newFixture(t)
	record := func(slug, at string, config Config) {
		t.Helper()
		ci := every(slug, at)
		ci.Config = &config
		if err := f.store.Record(t.Context(), ci); err != nil {
			t.Fatal(err)
		}
	}
	crontab := func(schedule string, margin int) Config {
		return Config{ScheduleType: ScheduleCrontab, Schedule: schedule, TZ: "UTC", MarginMinutes: margin, MaxRuntimeMinutes: 5}
	}
	f.now = ts("2026-11-20T09:59:30Z")
	record("long", "2026-11-20T09:00:00Z", *intervalCfg("1 year", 1, 5))
	record("yearly", "2026-11-20T09:00:00Z", crontab("0 0 1 1 *", 1))
	record("early", "2026-11-20T09:58:30Z", crontab("0 * * * *", 5)) // it was for the slot at 10:00
	record("changed", "2026-11-20T09:00:00Z", *intervalCfg("1 hour", 1, 5))
	record("changed", "2026-11-20T09:10:00Z", *intervalCfg("1 year", 1, 5))
	record("skew", "2026-11-20T10:00:10Z", *intervalCfg("1 hour", 1, 5)) // by a server whose clock is a little ahead
	record("paused", "2026-11-21T09:00:00Z", *intervalCfg("1 hour", 1, 5))
	if _, err := f.pool.Exec(t.Context(), `update app_monitors set status='disabled' where slug='paused'`); err != nil {
		t.Fatal(err)
	}
	slots := func() (all string) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `select string_agg(slug || ' ' || next_expected_at, ', ' order by slug) from app_monitors`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := slots()
	if missed, _, err := f.store.Sweep(t.Context(), f.now); missed != 0 || err != nil {
		t.Fatalf("missed %d, %v", missed, err)
	}
	if after := slots(); after != before {
		t.Errorf("before %s\nafter  %s", before, after)
	}
}

// The transaction of a silent connection keeps the monitor locked until the database gives
// it up. The check-ins of its project wait for that, and none is stored twice or lost.
func TestCheckInsAfterASilentConnection(t *testing.T) {
	f := newFixture(t)
	pool, link := testpg.Linked(t, f.pool)
	store := NewStore(pool, func() time.Time { return f.now })
	var drops dropCounts
	w := NewWriter(store, 0, nil, drops.drop)
	defer w.Close()
	w.Enqueue(every("job", "2026-11-20T10:00:00Z"))
	await(t, "the first check-in", func() bool { return f.stored(t, StatusOK) == 1 })
	link.SilenceAt(testpg.Commit)
	for _, at := range []string{"2026-11-20T10:01:00Z", "2026-11-20T10:02:00Z"} {
		w.Enqueue(every("job", at))
	}
	await(t, "the others", func() bool { return f.stored(t, StatusOK) == 3 })
	if drops.String() != "map[]" {
		t.Errorf("drops %s", &drops)
	}
	var left int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and state='idle in transaction'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d transactions left open, %v", left, err)
	}
}
