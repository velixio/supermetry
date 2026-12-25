package spans

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func largeSpan(i int) Span {
	s := mkSpan(i, testNow)
	s.Name = strings.Repeat("n", 200) + fmt.Sprint(i)
	s.Description = strings.Repeat("d", 2000) + fmt.Sprint(i)
	s.Attrs = map[string]string{}
	for k := range 20 {
		s.Attrs[fmt.Sprint("key ", i, k)] = strings.Repeat("v", 100) + fmt.Sprint(i, k)
	}
	return s
}

// The number of spans alone would let large ones take a multiple of this.
func TestSpansAreLimitedByTheirMemory(t *testing.T) {
	const limit = 16 << 20
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	w := NewWriter(nil, WriterConfig{QueueBytes: limit}, nil, nil)
	accepted := 0
	for accepted < defaultQueueSpans {
		batch := make([]Span, 100)
		for i := range batch {
			batch[i] = largeSpan(accepted + i)
		}
		if !w.Enqueue(batch) {
			break
		}
		accepted += len(batch)
	}
	used := heap() - before
	if accepted == defaultQueueSpans || used < limit/2 || used > limit*3/2 {
		t.Errorf("%d large spans take %d MiB, the limit is %d MiB", accepted, used>>20, limit>>20)
	}
	runtime.KeepAlive(w)
}

// Something that is alone too large is taken, because its sender would repeat it for ever.
func TestAnEmptyQueueTakesALargeBatch(t *testing.T) {
	w := NewWriter(nil, WriterConfig{QueueBytes: 100}, nil, nil)
	if !w.Enqueue([]Span{largeSpan(1)}) || w.Enqueue([]Span{largeSpan(2)}) {
		t.Error("want the first one only")
	}
}

// A batch that waits for the database does not make each new span wake the writer.
func TestSpansBeingWrittenDoNotWakeTheWriter(t *testing.T) {
	w := NewWriter(nil, WriterConfig{Batch: 2, Flush: time.Hour}, nil, nil)
	w.Enqueue([]Span{mkSpan(0, testNow), mkSpan(1, testNow)})
	<-w.wake
	taken := w.take()
	w.Enqueue([]Span{mkSpan(2, testNow)})
	if len(w.wake) != 0 {
		t.Error("one waiting span woke the writer")
	}
	w.Enqueue([]Span{mkSpan(3, testNow)})
	if len(w.wake) != 1 {
		t.Error("a full batch did not wake the writer")
	}
	w.finished(len(taken), size(taken))
	if w.queued != 2 || w.held != 0 || w.queuedBytes != size(w.queue[0])+size(w.queue[1]) {
		t.Errorf("%d queued, %d held, %d bytes", w.queued, w.held, w.queuedBytes)
	}
}

// Writing a full queue takes some memory beside it, but not another multiple of it.
func TestWritingSpansTakesLittleMoreMemory(t *testing.T) {
	const limit = 32 << 20
	pool := fixture(t, "UTC")
	defer debug.SetGCPercent(debug.SetGCPercent(10)) // so that garbage counts for little
	heap := func() uint64 {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	runtime.GC()
	before := heap()
	w := newTestWriter(pool, WriterConfig{QueueBytes: limit}, &countStats{}, nil)
	accepted := 0
	for w.Enqueue([]Span{largeSpan(accepted)}) {
		accepted++
	}
	runtime.GC()
	waiting := heap() - before
	var peak atomic.Uint64
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
				peak.Store(max(peak.Load(), heap()-min(before, heap())))
			}
		}
	}()
	w.flushAll(t.Context(), newKeeper(nil))
	close(done)
	<-ended
	t.Logf("%d spans, %d MiB waiting, at most %d MiB while they were written", accepted, waiting>>20, peak.Load()>>20)
	if n := count(t, pool); n != accepted || peak.Load() > waiting+limit {
		t.Errorf("%d of %d stored, %d MiB waiting, %d MiB at most", n, accepted, waiting>>20, peak.Load()>>20)
	}
}
