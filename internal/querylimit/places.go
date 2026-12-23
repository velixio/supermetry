package querylimit

import (
	"context"
	"sync"
)

// kind is what a read is for.
type kind int

const (
	website kind = iota
	app
	background
	kinds
)

// maxPerKind is the most reads of one kind at once.
const maxPerKind = 16

// Places are the reads that may run at once in one process. They take at most
// half of the pool: the intake, sign-in and background work use the same
// connections.
//
// Website analytics and App Monitoring share them, because on a small server
// half of the pool is one or two connections, too few to divide. Either may use
// all of them while the other is idle. When both wait, a free place goes to the
// one with fewer running reads, or else to the one that did not get the last
// place. So neither waits for the whole queue of the other.
type Places struct {
	total int64

	mu      sync.Mutex
	free    int64
	running [kinds]int64
	queue   [kinds][]*waiter
	last    kind // website or app: which of the two got the last place
	// afterBackground: the last place went to a background read.
	afterBackground bool
}

type waiter struct{ granted chan struct{} }

// NewPlaces returns the places for a pool of maxConns connections.
func NewPlaces(maxConns int32) *Places {
	total := min(max(int64(maxConns)/2, 1), 2*maxPerKind)
	return &Places{total: total, free: total}
}

func (p *Places) acquire(ctx context.Context, k kind) error {
	p.mu.Lock()
	w := &waiter{granted: make(chan struct{})}
	p.queue[k] = append(p.queue[k], w)
	p.grant()
	p.mu.Unlock()
	select {
	case <-w.granted:
		return nil
	case <-ctx.Done():
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, other := range p.queue[k] {
		if other == w {
			p.queue[k] = append(p.queue[k][:i:i], p.queue[k][i+1:]...)
			return ctx.Err()
		}
	}
	// The place came at the same moment.
	p.giveBack(k)
	return ctx.Err()
}

func (p *Places) release(k kind) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.giveBack(k)
}

func (p *Places) giveBack(k kind) {
	p.running[k]--
	p.free++
	p.grant()
}

func (p *Places) grant() {
	for p.free > 0 {
		k := p.next()
		if k == kinds {
			return
		}
		w := p.queue[k][0]
		p.queue[k] = p.queue[k][1:]
		p.free--
		p.running[k]++
		if p.afterBackground = k == background; !p.afterBackground {
			p.last = k
		}
		close(w.granted)
	}
}

// next picks the kind that gets the next free place, or kinds for none.
// Background reads go first, so that an alert does not wait behind the reports
// in the queue, but they take at most half of the places. If there is only one
// place, they get every second turn while others wait.
func (p *Places) next() kind {
	others := len(p.queue[website])+len(p.queue[app]) > 0
	if len(p.queue[background]) > 0 && p.running[background] < (p.total+1)/2 &&
		!(p.total == 1 && p.afterBackground && others) {
		return background
	}
	best := kinds
	for _, k := range []kind{website, app} {
		if len(p.queue[k]) == 0 || p.running[k] >= maxPerKind {
			continue
		}
		if best == kinds || p.running[k] < p.running[best] ||
			p.running[k] == p.running[best] && p.last == best {
			best = k
		}
	}
	return best
}
