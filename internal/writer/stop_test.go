package writer

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/health"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

// A connection falls silent while the last write is under way, and then the server stops.
// The write ends some seconds later, and its rows are stored exactly once when the
// database can be reached.
func TestAStopWithASilentConnection(t *testing.T) {
	const both = stopAttempt + shutdownTimeout + 3*time.Second // some for the end of the connections
	for _, tt := range []struct {
		name      string
		silence   func(*testpg.Link)
		away      bool // the database cannot be reached after that
		stored    bool
		abandoned int64
		limit     time.Duration
	}{
		{"before the commit", func(l *testpg.Link) { l.SilenceAt(testpg.CopyDone) }, false, true, 0, both},
		{"at the commit", func(l *testpg.Link) { l.SilenceAt(testpg.Commit) }, false, true, 0, both},
		{"after the commit", func(l *testpg.Link) { l.SilenceAfter(testpg.Commit) }, false, true, 0, stopAttempt + 3*time.Second},
		{"before the commit, then away", func(l *testpg.Link) { l.SilenceAt(testpg.CopyDone) }, true, false, 1, both},
		{"after the commit, then away", func(l *testpg.Link) { l.SilenceAfter(testpg.Commit) }, true, true, 1, both},
	} {
		for _, rows := range []string{"event", "heatmap"} {
			t.Run(rows+" "+tt.name, func(t *testing.T) {
				t.Cleanup(func() {
					for _, what := range []string{"event rows", "heatmap cells"} {
						health.SetWriterProblem(what, health.WriterFine)
					}
				})
				direct, _ := testpg.New(t)
				ctx := context.Background()
				if err := db.Migrate(ctx, direct); err != nil {
					t.Fatal(err)
				}
				day := utcDay(time.Now())
				if err := db.EnsurePartitions(ctx, direct, day, day.AddDate(0, 0, 1)); err != nil {
					t.Fatal(err)
				}
				pool, link := testpg.Linked(t, direct)
				silent := make(chan struct{})
				link.WhenSilent(func() { close(silent) })
				tt.silence(link)

				w := New(pool, nil, 10, 10*time.Millisecond, time.Hour)
				w.SetTrackingPolicy(privacy.Anonymous, reliabilityRegistry{site: sites.Site{ID: 1, PublicID: "site", TZ: time.UTC}})
				running, stop := context.WithCancel(ctx)
				defer stop()
				done := make(chan error, 1)
				go func() { done <- w.Run(running) }()
				count := `select count(*) from events`
				if rows == "event" {
					w.Enqueue(reliabilityEvent(day))
				} else {
					count = `select coalesce(sum(clicks), 0) from heatmap_cells`
					w.EnqueueHeatmap(HeatmapEvent{SiteID: 1, LocalDay: day, PathID: 1, ViewportWidth: 1200, Clicks: [][2]int{{1, 1}}})
				}
				select {
				case <-silent:
				case <-time.After(20 * time.Second):
					t.Fatal("no write reached the database")
				}
				if tt.away {
					link.Set(true)
				}
				abandoned, began := ShutdownAbandoned.Load(), time.Now()
				stop()
				var err error
				select {
				case err = <-done:
				case <-time.After(time.Minute):
					t.Fatal("the writer did not stop within a minute")
				}
				took := time.Since(began)
				t.Logf("stopped after %s, %v", took.Round(100*time.Millisecond), err)
				if took > tt.limit {
					t.Errorf("the stop took %s, want at most %s", took, tt.limit)
				}
				var stored int
				if err := direct.QueryRow(ctx, count).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if tt.stored != (stored == 1) || stored > 1 {
					t.Errorf("stored %d times, want stored once: %v", stored, tt.stored)
				}
				if got := ShutdownAbandoned.Load() - abandoned; got != tt.abandoned {
					t.Errorf("%d rows counted as lost, want %d", got, tt.abandoned)
				}
				if err != nil && tt.abandoned == 0 {
					t.Errorf("the writer ended with %v", err)
				}
			})
		}
	}
}

// Without a stop, too: a commit whose answer is lost is not repeated.
func TestALostAnswerToACommitDoesNotStoreEventsTwice(t *testing.T) {
	direct, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, direct); err != nil {
		t.Fatal(err)
	}
	day := utcDay(time.Now())
	if err := db.EnsurePartitions(ctx, direct, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	pool, link := testpg.Linked(t, direct)
	link.Cut(testpg.Commit)
	w := New(pool, nil, 10, 10*time.Millisecond, time.Hour)
	w.SetTrackingPolicy(privacy.Anonymous, reliabilityRegistry{site: sites.Site{ID: 1, PublicID: "site", TZ: time.UTC}})
	running, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.Run(running) }()
	w.Enqueue(reliabilityEvent(day))
	for deadline := time.Now().Add(20 * time.Second); len(w.slots) > 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := direct.QueryRow(ctx, `select count(*) from events`).Scan(&stored); err != nil || stored != 1 || link.Cuts() != 1 {
		t.Errorf("stored %d times, %v, %d lost answers", stored, err, link.Cuts())
	}
}
