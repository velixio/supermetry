package writer

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	errInvalidRow = &pgconn.PgError{Code: "22021"}
	errAway       = errors.New("connection reset")
)

// queueEvents returns a writer with count events, whose session IDs are 1, 2, 3 ...
func queueEvents(t *testing.T, count int) *Writer {
	t.Helper()
	w := New(nil, nil, count, 20*time.Millisecond, time.Hour)
	for id := range count {
		if !w.Enqueue(Event{SessionID: int64(id + 1)}) {
			t.Fatal("event rejected")
		}
	}
	return w
}

// An invalid row splits the batch. The database goes away after the first half,
// and the server stops: the first half is not written again.
func TestStopInTheMiddleOfASplitBatchWritesNoRowTwice(t *testing.T) {
	w := queueEvents(t, 8)
	ctx, stop := context.WithCancel(t.Context())
	written, away, stopped := map[int64]int{}, 0, false
	poison := PoisonDropped.Load()
	err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
		if away > 0 {
			away-- // it is back for the last writes
			return errAway
		}
		for _, row := range rows {
			if row.SessionID == 2 {
				return errInvalidRow
			}
		}
		for _, row := range rows {
			written[row.SessionID]++
		}
		if !stopped && written[4] == 1 && written[5] == 0 {
			away, stopped = 2, true
			stop()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 8; id++ {
		if want := map[bool]int{true: 0, false: 1}[id == 2]; written[id] != want {
			t.Errorf("row %d was written %d times, want %d", id, written[id], want)
		}
	}
	if dropped := PoisonDropped.Load() - poison; dropped != 1 {
		t.Errorf("%d invalid rows counted, want 1", dropped)
	}
	if len(w.slots) != 0 {
		t.Errorf("%d places are still taken", len(w.slots))
	}
}

// A part can fail for the moment first and turn out to be invalid at the next
// attempt. That is no reason to stop taking events.
func TestAnInvalidRowAfterATemporaryErrorDoesNotEndTheWriter(t *testing.T) {
	w := queueEvents(t, 4)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	written, attempts := make(chan int64, 100), 0
	done := make(chan error, 1)
	go func() {
		done <- w.runEvents(ctx, func(_ context.Context, rows []Event) error {
			if attempts++; attempts == 2 {
				return errAway
			}
			for _, row := range rows {
				if row.SessionID == 2 {
					return errInvalidRow
				}
			}
			for _, row := range rows {
				written <- row.SessionID
			}
			return nil
		})
	}()
	for range 3 {
		select {
		case <-written:
		case err := <-done:
			t.Fatalf("the writer has ended: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("rows are missing")
		}
	}
	// The batch gives its places in the queue back just after its last write.
	for deadline := time.Now().Add(5 * time.Second); !w.Enqueue(Event{SessionID: 5}); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the writer does not take events any more")
		}
	}
	if id := <-written; id != 5 {
		t.Fatalf("row %d was written again", id)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Any mix of invalid rows, temporary errors and a stop: each valid row is written
// once.
func TestEveryValidRowIsWrittenOnce(t *testing.T) {
	for seed := range uint64(300) {
		synctest.Test(t, func(t *testing.T) { writeRandomBatches(t, seed) })
	}
}

func writeRandomBatches(t *testing.T, seed uint64) {
	random := rand.New(rand.NewPCG(seed, 1))
	count := 1 + random.IntN(40)
	w := queueEvents(t, count)
	invalid := map[int64]bool{}
	for range random.IntN(4) {
		invalid[int64(1+random.IntN(count))] = true
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	time.AfterFunc(time.Minute, stop)
	written := map[int64]int{}
	attempts, stopAt := 0, random.IntN(12)
	err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
		if attempts++; attempts == stopAt {
			stop()
		}
		if attempts < stopAt+3 && random.IntN(3) == 0 {
			return errAway
		}
		for _, row := range rows {
			if invalid[row.SessionID] {
				return errInvalidRow
			}
		}
		for _, row := range rows {
			written[row.SessionID]++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	for id := int64(1); id <= int64(count); id++ {
		if want := map[bool]int{true: 0, false: 1}[invalid[id]]; written[id] != want {
			t.Fatalf("seed %d: row %d of %d was written %d times, want %d", seed, id, count, written[id], want)
		}
	}
	if len(w.slots) != 0 {
		t.Fatalf("seed %d: %d places are still taken", seed, len(w.slots))
	}
}

// Clicks are added up in the database, so a cell must not be written twice, and an
// invalid one must not end the writer.
func TestAnInvalidHeatmapCellIsDroppedAlone(t *testing.T) {
	w := New(nil, nil, 10, time.Millisecond, time.Hour)
	for path := range int32(8) {
		if !w.EnqueueHeatmap(HeatmapEvent{SiteID: 1, PathID: path, Clicks: [][2]int{{1, 1}}}) {
			t.Fatal("clicks rejected")
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	written, writes := map[int32]int32{}, 0
	err := w.runHeatmaps(ctx, func(_ context.Context, cells map[heatmapCell]int32) error {
		for cell := range cells {
			if cell.pathID == 3 {
				return errInvalidRow
			}
		}
		if writes++; writes == 2 { // after the first part
			stop()
			return errAway
		}
		if writes == 1 && w.stopped() {
			t.Error("the writer takes no events any more")
		}
		for cell, clicks := range cells {
			written[cell.pathID] += clicks
		}
		if len(written) == 7 {
			stop()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for path := range int32(8) {
		if want := map[bool]int32{true: 0, false: 1}[path == 3]; written[path] != want {
			t.Errorf("clicks of page %d: %d, want %d", path, written[path], want)
		}
	}
	if len(w.heatmapSlots) != 0 {
		t.Errorf("%d places are still taken", len(w.heatmapSlots))
	}
}

// Every row is refused, as when a partition is missing, and each try takes a
// second. A stop must not wait until the whole batch is split.
func TestAStopDuringALongSplitHasALimit(t *testing.T) {
	const count = 200
	for name, run := range map[string]func(ctx context.Context, w *Writer, write func() error) error{
		"events": func(ctx context.Context, w *Writer, write func() error) error {
			for range count {
				w.Enqueue(Event{SessionID: 1})
			}
			return w.runEvents(ctx, func(_ context.Context, rows []Event) error { return write() })
		},
		"heatmaps": func(ctx context.Context, w *Writer, write func() error) error {
			for path := range int32(count) {
				w.EnqueueHeatmap(HeatmapEvent{SiteID: 1, PathID: path, Clicks: [][2]int{{1, 1}}})
			}
			return w.runHeatmaps(ctx, func(_ context.Context, cells map[heatmapCell]int32) error { return write() })
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := New(nil, nil, count, 20*time.Millisecond, time.Hour)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				invalid, abandoned := PoisonDropped.Load(), ShutdownAbandoned.Load()
				tries, stoppedAt := 0, time.Time{}
				err := run(ctx, w, func() error {
					time.Sleep(time.Second)
					if tries++; tries == 20 {
						stoppedAt = time.Now()
						stop()
					}
					return errInvalidRow
				})
				if took := time.Since(stoppedAt); took > shutdownTimeout+2*time.Second {
					t.Errorf("the stop took %v", took)
				}
				invalid, abandoned = PoisonDropped.Load()-invalid, ShutdownAbandoned.Load()-abandoned
				if err == nil || invalid == 0 || abandoned == 0 || invalid+abandoned != count {
					t.Errorf("%d invalid and %d abandoned of %d, err = %v", invalid, abandoned, count, err)
				}
			})
		})
	}
}

func (w *Writer) stopped() bool {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	return !w.accepting
}
