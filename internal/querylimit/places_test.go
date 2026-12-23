package querylimit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (p *Places) state() (free int64, waiting int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, q := range p.queue {
		waiting += len(q)
	}
	return p.free, waiting
}

func TestPlacesAreHalfOfThePool(t *testing.T) {
	for conns, want := range map[int32]int64{1: 1, 2: 1, 3: 1, 4: 2, 5: 2, 16: 8, 64: 32, 500: 32} {
		if got := NewPlaces(conns).total; got != want {
			t.Errorf("%d connections: %d places, want %d", conns, got, want)
		}
	}
}

func take(t *testing.T, p *Places, k kind) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := p.acquire(ctx, k); err != nil {
		t.Fatalf("no place for kind %d: %v", k, err)
	}
}

// queued starts a read of kind k that has to wait and tells when it runs.
func queued(t *testing.T, p *Places, k kind) <-chan struct{} {
	t.Helper()
	_, before := p.state()
	done := make(chan struct{})
	go func() {
		_ = p.acquire(context.Background(), k)
		close(done)
	}()
	eventually(t, "the read waits", func() bool { _, n := p.state(); return n == before+1 })
	return done
}

func runs(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-time.After(50 * time.Millisecond):
		return false
	}
}

func TestOneKindUsesAllPlacesUntilTheOtherWaits(t *testing.T) {
	p := NewPlaces(4) // 2 places
	take(t, p, website)
	take(t, p, website)
	web, web2, monitoring := queued(t, p, website), queued(t, p, website), queued(t, p, app)
	p.release(website)
	if !runs(monitoring) || runs(web) {
		t.Fatal("the free place went to website analytics, which has one already")
	}
	p.release(app)
	if !runs(web) || runs(web2) {
		t.Fatal("the place of App Monitoring did not go back to the first website read")
	}
}

func TestOnePlaceGoesToBothKindsInTurn(t *testing.T) {
	p := NewPlaces(2) // 1 place
	take(t, p, website)
	first, second, monitoring, monitoring2 := queued(t, p, website), queued(t, p, website), queued(t, p, app), queued(t, p, app)
	for i, step := range []struct {
		ends kind
		runs <-chan struct{}
	}{{website, monitoring}, {app, first}, {website, monitoring2}, {app, second}} {
		p.release(step.ends)
		if !runs(step.runs) {
			t.Fatalf("step %d: the place did not go to the other kind", i)
		}
	}
}

func TestBackgroundReadsGoFirstButNotToAllPlaces(t *testing.T) {
	p := NewPlaces(4)
	take(t, p, website)
	take(t, p, website)
	web, alert, alert2 := queued(t, p, website), queued(t, p, background), queued(t, p, background)
	p.release(website)
	if !runs(alert) || runs(web) {
		t.Fatal("the alert did not go first")
	}
	p.release(website)
	if !runs(web) || runs(alert2) {
		t.Fatal("background reads took all places")
	}
}

func TestCancelledWaitGivesNothingAway(t *testing.T) {
	p := NewPlaces(8)
	var wg sync.WaitGroup
	var running atomic.Int64
	for i := range 400 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i%20)*100*time.Microsecond)
			defer cancel()
			k := kind(i % 3)
			if p.acquire(ctx, k) != nil {
				return
			}
			if n := running.Add(1); n > 4 {
				t.Errorf("%d reads at once, want at most 4", n)
			}
			time.Sleep(200 * time.Microsecond)
			running.Add(-1)
			p.release(k)
		}()
	}
	wg.Wait()
	if free, waiting := p.state(); free != 4 || waiting != 0 || p.running != [kinds]int64{} {
		t.Fatalf("%d places free, %d reads wait, running %v; want 4, 0 and none", free, waiting, p.running)
	}
}

// A place that comes at the moment the client leaves must not get lost.
func TestPlaceForACancelledReadComesBack(t *testing.T) {
	p := NewPlaces(2)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for range 200 {
		if p.acquire(gone, website) == nil {
			p.release(website)
		}
	}
	if free, waiting := p.state(); free != 1 || waiting != 0 {
		t.Fatalf("free %d, waiting %d", free, waiting)
	}
}

func TestPlaceComesBackWhenThePoolHasNoConnection(t *testing.T) {
	pool := smallPool(t, 1)
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	places := NewPlaces(1)
	web := places.Website(0)
	web.wait = 50 * time.Millisecond
	if err := web.Run(context.Background(), pool, time.Second, func(pgx.Tx) error { return nil }); !IsBusy(err) {
		t.Fatalf("err = %v, want busy", err)
	}
	if free, _ := places.state(); free != 1 {
		t.Fatalf("free %d, want 1", free)
	}
}

func TestWebsiteReadIsRefusedWhenNoPlaceComesFree(t *testing.T) {
	pool := smallPool(t, 2) // 1 place
	places := NewPlaces(2)
	web := places.Website(0)
	web.wait = 100 * time.Millisecond
	_, done := begin(t, places.App(time.Minute), pool, "a")
	err := web.Run(context.Background(), pool, time.Second, func(pgx.Tx) error { return nil })
	if !IsBusy(err) || Detail(err) == "" {
		t.Fatalf("err = %v, want busy", err)
	}
	// An export and the server's own work wait longer.
	for name, ctx := range map[string]context.Context{"export": Patient(context.Background()), "background": Background(context.Background())} {
		got := make(chan error, 1)
		go func() { got <- web.Run(ctx, pool, time.Second, func(pgx.Tx) error { return nil }) }()
		select {
		case err := <-got:
			t.Fatalf("%s did not wait: %v", name, err)
		case <-time.After(300 * time.Millisecond):
		}
		done()
		if err := <-got; err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, done = begin(t, places.App(time.Minute), pool, "a")
	}
	done()
}

func TestWebsiteReadGivesItsPlaceBack(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	run := func(ctx context.Context, timeout time.Duration) error {
		return web.Run(ctx, pool, timeout, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "select pg_sleep(30)")
			return err
		})
	}
	if err := run(context.Background(), 100*time.Millisecond); !IsTimeout(err) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() { got <- run(ctx, 0) }()
	eventually(t, "the statement runs", func() bool { return sleeping(t, pool) == 1 })
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	eventually(t, "PostgreSQL stops the statement", func() bool { return sleeping(t, pool) == 0 })
	if free, waiting := places.state(); free != 1 || waiting != 0 {
		t.Fatalf("%d places free, %d reads wait", free, waiting)
	}
	failed := errors.New("failed")
	if err := web.Run(context.Background(), pool, time.Second, func(pgx.Tx) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("err = %v", err)
	}
	if err := web.Run(context.Background(), pool, time.Second, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestReportTimeDoesNotCountTheWait(t *testing.T) {
	pool := smallPool(t, 2)
	places := NewPlaces(2)
	web := places.Website(0)
	sleepIn := func(ctx context.Context, seconds string) error {
		return web.Run(ctx, pool, time.Minute, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "select pg_sleep("+seconds+")")
			return err
		})
	}
	ctx, cancel := web.WithReport(context.Background(), 600*time.Millisecond)
	defer cancel()
	_, done := begin(t, places.App(time.Minute), pool, "a")
	time.AfterFunc(time.Second, done)
	if err := sleepIn(ctx, "0.1"); err != nil {
		t.Fatalf("a read that waited longer than the report may run: %v", err)
	}
	// The reads of one report share the time, also those of a report within it.
	inner, cancelInner := web.WithReport(ctx, time.Minute)
	defer cancelInner()
	if err := sleepIn(inner, "0.1"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := sleepIn(ctx, "30"); !IsTimeout(err) || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v, want a timeout when the time of the report is used up", err, time.Since(start))
	}
	if err := sleepIn(ctx, "0"); !IsTimeout(err) {
		t.Fatalf("next read of the report: %v, want a timeout", err)
	}
}
