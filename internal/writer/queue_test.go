package writer

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Queue entries are recycled, so an event must never be seen twice, lost, or mixed
// with another event while producers and the batch loop run at the same time.
func TestQueuedEventsAreRecycledIntact(t *testing.T) {
	const producers, each = 8, 4000
	w := New(nil, nil, 512, time.Millisecond, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	seen := make(map[int64]int) // only the batch loop touches it until done
	var mixed atomic.Int64
	done := make(chan error, 1)
	go func() {
		done <- w.runEvents(ctx, func(_ context.Context, batch []Event) error {
			for _, event := range batch {
				seen[event.SessionID]++
				if event.Country != strconv.FormatInt(event.SessionID, 10) || (event.EngagementMS != 0) != (event.SessionID%2 == 0) {
					mixed.Add(1)
				}
			}
			return nil
		})
	}()
	var group sync.WaitGroup
	for producer := range producers {
		group.Go(func() {
			for i := range each {
				id := int64(producer*each + i + 1)
				event := Event{SessionID: id}
				event.Country = strconv.FormatInt(id, 10)
				if id%2 == 0 { // left unset otherwise: a stale value would show
					event.EngagementMS = 1
				}
				for !w.Enqueue(event) {
					time.Sleep(50 * time.Microsecond)
				}
			}
		})
	}
	group.Wait()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(seen) != producers*each || mixed.Load() != 0 || len(w.slots) != 0 {
		t.Fatalf("wrote %d of %d events, %d mixed up, %d slots still taken", len(seen), producers*each, mixed.Load(), len(w.slots))
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("event %d written %d times", id, count)
		}
	}
}
