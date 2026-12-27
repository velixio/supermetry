package health

import (
	"sync"
	"sync/atomic"
	"time"
)

type acceptedCounter struct {
	Counter
	mu      sync.Mutex
	seconds [60]struct {
		at    int64
		count uint64
	}
}

func (c *acceptedCounter) Add(delta uint64) {
	c.Counter.Add(delta)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().Unix()
	b := &c.seconds[now%int64(len(c.seconds))]
	if b.at != now {
		b.at = now
		b.count = 0
	}
	b.count += delta
}

// Rate includes idle seconds, even before the first event after startup.
func (c *acceptedCounter) Rate() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().Unix()
	var total uint64
	for i := range c.seconds {
		b := &c.seconds[i]
		if b.at > now || now-b.at >= int64(len(c.seconds)) {
			b.count = 0
		}
		total += b.count
	}
	return float64(total) / float64(len(c.seconds))
}

type queueDepth struct{ slots atomic.Int64 }

func (q *queueDepth) Add(delta int64) { q.slots.Add(delta) }
func (q *queueDepth) Load() float64   { return float64(q.slots.Load()) }

type closeLag struct{ due atomic.Pointer[time.Time] }

// SetDue keeps lag ticking between close attempts, including during an outage.
func (l *closeLag) SetDue(due time.Time) {
	if due.IsZero() {
		l.due.Store(nil)
		return
	}
	l.due.Store(&due)
}

func (l *closeLag) Load() float64 {
	if due := l.due.Load(); due != nil {
		return max(0, time.Since(*due).Seconds())
	}
	return 0
}
