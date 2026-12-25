package obsmetrics

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

func startOutageWriter(t *testing.T, pool *pgxpool.Pool, o testpg.OutageOptions) (w *Writer, stop func()) {
	t.Helper()
	w = NewWriter(pool, nil, WriterConfig{QueuePoints: o.Size, Flush: 10 * time.Millisecond, Now: func() time.Time { return testNow },
		Drop: func(site int32, _ time.Time, reason dropstats.Reason) {
			if site == 7 && reason == dropstats.AppNotStored {
				o.Lost()
			}
		}}, nil)
	w.stopLimit = o.StopLimit
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = w.Run(ctx); close(done) }()
	return w, func() { cancel(); <-done }
}

func TestPointsSurviveAnOutage(t *testing.T) {
	testpg.Outages(t, `select count(*), count(distinct value) from metric_points`, fixture,
		func(t *testing.T, pool *pgxpool.Pool, o testpg.OutageOptions) testpg.OutageWriter {
			w, stop := startOutageWriter(t, pool, o)
			return testpg.OutageWriter{Add: func(i int, refused bool) bool {
				name := "m"
				if refused {
					name = "m\x00"
				}
				_, ok := w.Enqueue([]Point{gaugePoint(name, i%5, float64(i))})
				return ok
			}, Stop: stop}
		})
}

// A cumulative counter is turned into steps before the write, so that a repeated attempt does
// not turn them again.
func TestCounterStaysRightAfterAnOutage(t *testing.T) {
	direct := fixture(t)
	pool, link := testpg.Linked(t, direct)
	w, stop := startOutageWriter(t, pool, testpg.OutageOptions{StopLimit: 4 * time.Second, Lost: func() { t.Error("lost") }})
	defer stop()
	key := SeriesKey{Name: "requests", Kind: "counter", Attrs: map[string]string{}}
	send := func(i int) {
		t.Helper()
		total := float64(10 * i)
		if _, ok := w.Enqueue([]Point{{SiteID: 7, SeriesKey: key, Hash: key.Hash(), Start: testNow.Add(-time.Hour), TS: testNow.Add(time.Duration(i) * time.Second), Value: &total, Cumulative: true}}); !ok {
			t.Fatal("not accepted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	send(1)
	send(2)
	link.Set(true)
	send(3)
	send(4)
	time.Sleep(time.Second)
	link.Set(false)
	link.Cut(testpg.Commit)
	send(5)
	var sum float64
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if err := direct.QueryRow(t.Context(), `select coalesce(sum(value), 0) from metric_points`).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		if sum == 40 {
			break
		}
	}
	send(6)
	time.Sleep(300 * time.Millisecond)
	if err := direct.QueryRow(t.Context(), `select sum(value) from metric_points`).Scan(&sum); err != nil || sum != 50 {
		t.Errorf("sum %v, %v; want 50, all steps after the first reading", sum, err)
	}
}

// A batch that waits for the database does not make each new point wake the writer.
func TestPointsBeingWrittenDoNotWakeTheWriter(t *testing.T) {
	w := NewWriter(nil, nil, WriterConfig{Batch: 2, Now: func() time.Time { return testNow }}, nil)
	w.Enqueue([]Point{gaugePoint("m", 0, 1), gaugePoint("m", 1, 1)})
	<-w.wake
	taken := w.take()
	w.Enqueue([]Point{gaugePoint("m", 2, 1)})
	if len(w.wake) != 0 {
		t.Error("one waiting point woke the writer")
	}
	w.Enqueue([]Point{gaugePoint("m", 3, 1)})
	if len(w.wake) != 1 {
		t.Error("a full batch did not wake the writer")
	}
	w.finished(taken)
	if w.queued != 2 || w.held != 0 {
		t.Errorf("%d queued, %d held", w.queued, w.held)
	}
}
