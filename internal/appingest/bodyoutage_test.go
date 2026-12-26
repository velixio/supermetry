package appingest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/lateerase"
	"supermetry/internal/testpg"
)

// bodyOutage is a running writer whose database can be taken away.
type bodyOutage struct {
	*BodyWriter
	pool *pgxpool.Pool // stays connected
	link *testpg.Link
	stop func() // waits for the end

	mu      sync.Mutex
	dropped []string
}

func startBodies(t *testing.T, cfg BodyWriterConfig, set ...func(*BodyWriter)) *bodyOutage {
	t.Helper()
	pool, _, _ := writerFixture(t)
	linked, link := testpg.Linked(t, pool)
	o := &bodyOutage{pool: pool, link: link}
	cfg.FlushEvery = 10 * time.Millisecond
	cfg.Drop = func(site int32, _ time.Time, reason dropstats.Reason) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.dropped = append(o.dropped, fmt.Sprint(site, " ", reason == dropstats.AppNotStored))
	}
	o.BodyWriter = NewBodyWriter(linked, cfg)
	for _, set := range set { // before Run, which reads them
		set(o.BodyWriter)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = o.Run(ctx); close(done) }()
	o.stop = func() { cancel(); <-done }
	t.Cleanup(o.stop)
	o.Enqueue(testBody(7, "first")) // so that it knows the partition
	waitFor(t, func() bool { return countBodies(t, pool) == 1 })
	return o
}

func (o *bodyOutage) drops() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.dropped, ",")
}

func (o *bodyOutage) empty() bool {
	return o.places.Load() == 0 && o.jsonBytes.Load() == 0 && o.queuedBytes.Load() == 0
}

func TestBodiesWaitForTheDatabase(t *testing.T) {
	o := startBodies(t, BodyWriterConfig{})
	before := health.AppBodyWriteFailed.Load()
	o.link.Set(true)
	for i := range 40 {
		if !o.Enqueue(bodyWithFile(7, fmt.Sprint("e", i), 10)) {
			t.Fatal("not accepted")
		}
	}
	time.Sleep(3 * time.Second) // longer than the one retry of before
	o.link.Set(false)
	waitFor(t, func() bool { return countBodies(t, o.pool) == 41 })
	waitFor(t, o.empty)
	if n := health.AppBodyWriteFailed.Load() - before; n != 0 || o.drops() != "" {
		t.Errorf("%d counted as lost, %s", n, o.drops())
	}
}

// What is being written keeps its places, so an outage does not make the queue longer.
func TestKeptBodiesCountAgainstTheQueue(t *testing.T) {
	o := startBodies(t, BodyWriterConfig{QueueSize: 10})
	o.link.Set(true)
	accepted := 0
	for i := range 30 {
		if o.Enqueue(testBody(7, fmt.Sprint("e", i))) {
			accepted++
		}
		time.Sleep(5 * time.Millisecond) // the writer takes some of them
	}
	if accepted != 10 {
		t.Errorf("accepted %d, want 10", accepted)
	}
	o.link.Set(false)
	waitFor(t, func() bool { return countBodies(t, o.pool) == 11 })
}

func TestBodiesAreLimitedByTheirSize(t *testing.T) {
	w := NewBodyWriter(nil, BodyWriterConfig{BodyBytes: 3000})
	big := testBody(7, "big")
	big.Message = strings.Repeat("a", 2000)
	if !w.Enqueue(big) || w.Enqueue(big) || !w.Enqueue(testBody(7, "small")) {
		t.Error("the second large body does not fit, a small one does")
	}
}

// The commit arrived, but not its answer.
func TestBodiesAfterAnUnclearCommitAreStoredOnce(t *testing.T) {
	o := startBodies(t, BodyWriterConfig{})
	before := health.AppBodyWriteFailed.Load()
	o.link.Cut(testpg.Commit)
	for i := range 20 {
		o.Enqueue(bodyWithFile(7, fmt.Sprint("e", i), 10))
	}
	waitFor(t, func() bool { return o.empty() })
	var files int
	if err := o.pool.QueryRow(t.Context(), `select count(*) from app_event_attachments`).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if n := health.AppBodyWriteFailed.Load() - before; o.link.Cuts() != 1 || countBodies(t, o.pool) != 21 || files != 20 || n != 0 || o.drops() != "" {
		t.Errorf("%d cuts, %d bodies, %d files, %d counted as lost, %s", o.link.Cuts(), countBodies(t, o.pool), files, n, o.drops())
	}
}

func TestStoppingBodyWriter(t *testing.T) {
	for name, back := range map[string]bool{"the database comes back": true, "it stays away": false} {
		t.Run(name, func(t *testing.T) {
			log := captureLog(t)
			o := startBodies(t, BodyWriterConfig{}, func(w *BodyWriter) { w.stopLimit = 4 * time.Second })
			o.link.Set(true)
			for i := range 5 {
				o.Enqueue(testBody(7, fmt.Sprint("e", i)))
			}
			if back {
				time.AfterFunc(2*time.Second, func() { o.link.Set(false) })
			}
			began := time.Now()
			o.stop()
			want, drops := 6, ""
			if !back {
				want, drops = 1, "7 true,7 true,7 true,7 true,7 true"
			}
			if n := countBodies(t, o.pool); n != want || o.drops() != drops || time.Since(began) > 6*time.Second {
				t.Errorf("%d stored, dropped %q after %s", n, o.drops(), time.Since(began))
			}
			// Nobody knows here what became of the events.
			if said := strings.Contains(log.String(), "their events may be lost too"); said == back || strings.Contains(log.String(), "app event details are lost") {
				t.Errorf("log: %s", log)
			}
		})
	}
}

func TestRefusedBodyIsCountedForItsProject(t *testing.T) {
	log := captureLog(t)
	o := startBodies(t, BodyWriterConfig{})
	bad := testBody(7, "bad\x00")
	o.Enqueue(testBody(7, "a"))
	o.Enqueue(bad)
	o.Enqueue(testBody(7, "b"))
	waitFor(t, o.empty)
	if countBodies(t, o.pool) != 3 || o.drops() != "7 true" {
		t.Errorf("%d stored, dropped %q", countBodies(t, o.pool), o.drops())
	}
	if !strings.Contains(log.String(), "the database does not take them; this does not affect their events") || strings.Contains(log.String(), "may be lost too") {
		t.Errorf("log: %s", log)
	}
}

// The transaction of a silent connection keeps the keys of the bodies and the lock of
// erasures until the database gives it up.
func TestBodiesAfterASilentConnection(t *testing.T) {
	for name, stop := range map[string]bool{"running": false, "stopping": true} {
		t.Run(name, func(t *testing.T) {
			o := startBodies(t, BodyWriterConfig{})
			o.link.SilenceAt(testpg.Commit)
			for i := range 20 {
				o.Enqueue(bodyWithFile(7, fmt.Sprint("e", i), 10))
			}
			if stop {
				time.Sleep(100 * time.Millisecond)
				o.stop()
			}
			waitFor(t, o.empty)
			if n := countBodies(t, o.pool); n != 21 || o.drops() != "" {
				t.Errorf("%d stored, dropped %q", n, o.drops())
			}
			if err := lateerase.Wait(t.Context(), o.pool); err != nil {
				t.Error(err)
			}
		})
	}
}
