package querylimit

import (
	"context"
	"sync"
	"time"
)

// Flights lets equal reports that are asked for at the same time share one run.
// The zero value is ready to use.
type Flights struct {
	mu      sync.Mutex
	running map[flightKey]*flight
}

type flightKey struct {
	kind kind
	key  string
}

// flight is one run for its clients. It ends when the last of them has left.
// It has no wait limit of its own: each client has one, so that an export or an
// alert is not bound by the limit of a person who asked first.
type flight struct {
	clock
	start  time.Time
	limit  time.Duration
	cancel context.CancelFunc
	done   chan struct{}
	value  any
	err    error

	turn    sync.Mutex // orders the changes of clients and queued
	clients map[*client]struct{}
	queued  int
}

// client is one caller of Do.
type client struct {
	ctx    context.Context
	limit  *Limiter
	scope  scope
	refuse context.CancelCauseFunc
	timer  *time.Timer
}

// Do runs fn, or waits for the result of a run with the same key. All
// statements of fn together may take limit, not counting the time they wait.
// Background reads and those of people run on their own, because they wait in
// different queues. fn gets a context that ends when nobody waits any more.
func (g *Flights) Do(ctx context.Context, l *Limiter, key string, limit time.Duration, fn func(context.Context) (any, error)) (any, error) {
	over, refuse := context.WithCancelCause(ctx)
	defer refuse(nil)
	c := &client{ctx: ctx, limit: l, scope: scopeOf(ctx), refuse: refuse}
	id := flightKey{kind: l.kindOf(ctx), key: key}
	f := g.join(id, c, limit, fn)
	defer g.leave(id, f, c)
	if r, ok := c.scope.(*request); ok && !r.end.IsZero() {
		end := time.AfterFunc(time.Until(r.end), func() {
			if f.waits() {
				refuse(errBusy)
			} else {
				refuse(errTimeout)
			}
		})
		defer end.Stop()
	}
	select {
	case <-f.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return f.value, f.err
	case <-over.Done():
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, context.Cause(over)
	}
}

func (g *Flights) join(id flightKey, c *client, limit time.Duration, fn func(context.Context) (any, error)) *flight {
	g.mu.Lock()
	defer g.mu.Unlock()
	f := g.running[id]
	if f == nil {
		f = &flight{start: time.Now(), limit: limit, done: make(chan struct{}), clients: map[*client]struct{}{}}
		ctx, cancel := context.WithCancel(context.WithoutCancel(c.ctx))
		f.cancel = cancel
		if g.running == nil {
			g.running = map[flightKey]*flight{}
		}
		g.running[id] = f
		go func() {
			defer cancel()
			f.value, f.err = fn(context.WithValue(ctx, scopeKey{}, scope(f)))
			g.forget(id, f)
			close(f.done)
		}()
	}
	f.turn.Lock()
	defer f.turn.Unlock()
	f.clients[c] = struct{}{}
	if f.queued > 0 {
		c.begin()
	}
	return f
}

// leave ends the run after its last client. Whoever comes later gets a new run,
// also when this one has not stopped yet.
func (g *Flights) leave(id flightKey, f *flight, c *client) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f.turn.Lock()
	defer f.turn.Unlock()
	if f.queued > 0 {
		c.end()
	}
	delete(f.clients, c)
	if len(f.clients) == 0 {
		f.cancel()
		if g.running[id] == f {
			delete(g.running, id)
		}
	}
}

func (g *Flights) forget(id flightKey, f *flight) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running[id] == f {
		delete(g.running, id)
	}
}

// begin and end tell the client's own scope that its run waits for a place.
func (c *client) begin() {
	c.scope.wait(1)
	if until := c.scope.until(c.ctx, c.limit); !until.IsZero() {
		c.timer = time.AfterFunc(time.Until(until), func() { c.refuse(errBusy) })
	}
}

func (c *client) end() {
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.scope.wait(-1)
}

func (f *flight) wait(change int) {
	f.clock.wait(change)
	f.turn.Lock()
	defer f.turn.Unlock()
	before := f.queued
	f.queued += change
	for c := range f.clients {
		switch {
		case before == 0:
			c.begin()
		case f.queued == 0:
			c.end()
		}
	}
}

func (f *flight) waits() bool {
	f.turn.Lock()
	defer f.turn.Unlock()
	return f.queued > 0
}

// until is without a limit: the clients watch their own.
func (f *flight) until(context.Context, *Limiter) time.Time { return time.Time{} }

// refusal asks the clients, because each has a limit of its own.
func (f *flight) refusal(context.Context, *Limiter) time.Time {
	f.turn.Lock()
	defer f.turn.Unlock()
	var first time.Time
	for c := range f.clients {
		if at := c.scope.refusal(c.ctx, c.limit); !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

func (f *flight) left() (time.Duration, bool) {
	return f.limit - time.Since(f.start) + f.total(), true
}
