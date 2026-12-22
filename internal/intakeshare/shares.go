// Package intakeshare divides what an intake endpoint can hold at once, such as
// request slots or body bytes, between the clients that send to it.
package intakeshare

import (
	"cmp"
	"context"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"supermetry/internal/clientip"
)

// Limits on the requests that wait for a share: all together, those of one
// origin (see Client), and those of one client.
const (
	maxWaiting       = 1024
	maxOriginWaiting = maxWaiting / 2
	maxClientWaiting = 128
)

// Client is one sender: a network address (an IPv6 address counts by its /64)
// using one key. Clients at the same address, or in the same IPv6 /48, which is
// the most a provider gives to one customer, have the same origin. It is held in
// memory only while a request is served, and must not be logged or stored.
type Client struct {
	network netip.Prefix
	key     string
}

func (c Client) origin() netip.Prefix {
	if c.network.Addr().Is6() {
		p, _ := c.network.Addr().Prefix(48)
		return p
	}
	return c.network
}

// ClientOf returns the sender of r. Requests whose address is unknown count as
// one address.
func ClientOf(r *http.Request, trusted []netip.Prefix, key string) Client {
	c := Client{key: key}
	if ip, ok := clientip.Resolve(r, trusted); ok {
		bits := ip.BitLen()
		if ip.Is6() {
			bits = 64
		}
		c.network, _ = ip.Prefix(bits)
	}
	return c
}

// Shares is a fixed amount divided between clients. A client may take more only
// while it holds no more than what is left over. The first client can so hold
// half of the total, the next one half of the rest, and so on. The clients of
// one origin together hold at most three times what is left, so three quarters of
// the total. A client that holds nothing gets whatever is left; nothing is left
// once about log2(total) clients of different origins each hold all they can.
//
// Shares made with NewTurns leave only a small part (1/32) to those that hold nothing.
// Requests that find no room take turns: room that comes free is kept for the
// next one, however much it needs, and origins that wait get equal amounts. This
// suits something that always comes free soon.
type Shares struct {
	total int64
	turns bool

	mu      sync.Mutex
	used    int64
	peak    int64 // highest use so far
	held    map[Client]int64
	origins map[netip.Prefix]int64
	waiting []*waiter // in order of due, then arrival; none can go at the moment

	// For turns: each origin is due after what it was given while others
	// waited. An origin that starts to wait is due now.
	now int64
	due map[netip.Prefix]int64
}

type waiter struct {
	client Client
	n      int64
	due    int64         // for turns
	ready  chan struct{} // closed once the waiter has its share
}

// New returns shares of total, at least 1.
func New(total int64) *Shares {
	return &Shares{total: max(total, 1), held: map[Client]int64{}, origins: map[netip.Prefix]int64{}}
}

// NewTurns returns Shares of total that requests take in turns.
func NewTurns(total int64) *Shares {
	s := New(total)
	s.turns, s.due = true, map[netip.Prefix]int64{}
	return s
}

// Take gives n more to c, or reports false. It never waits.
func (s *Shares) Take(c Client, n int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.take(c, n)
}

func (s *Shares) take(c Client, n int64) bool {
	origin, left := c.origin(), s.total-s.used
	if s.turns {
		if n > left || s.origins[origin] > 0 && left-n < s.total/32 {
			return false
		}
	} else if s.held[c]+n > left || s.origins[origin]+n > 3*left {
		return false
	}
	s.held[c] += n
	s.origins[origin] += n
	s.used += n
	s.peak = max(s.peak, s.used)
	return true
}

// Give returns n of what c holds.
func (s *Shares) Give(c Client, n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used -= n
	if s.held[c] -= n; s.held[c] <= 0 {
		delete(s.held, c)
	}
	origin := c.origin()
	if s.origins[origin] -= n; s.origins[origin] <= 0 {
		delete(s.origins, origin)
	}
	s.serve()
}

// serve lets waiting requests go. For turns, one that does not fit holds up all
// after it, or only those of its own origin when that origin holds something: it
// may be waiting for nothing else.
func (s *Shares) serve() {
	kept := false
	var passed map[netip.Prefix]bool // origins with a request that did not fit
	s.waiting = slices.DeleteFunc(s.waiting, func(w *waiter) bool {
		origin := w.client.origin()
		if kept || passed[origin] {
			return false
		}
		if !s.take(w.client, w.n) {
			if s.turns {
				kept = s.origins[origin] == 0
				if passed == nil {
					passed = map[netip.Prefix]bool{}
				}
				passed[origin] = true
			}
			return false
		}
		s.now = max(s.now, w.due)
		close(w.ready)
		return true
	})
	if len(s.waiting) == 0 {
		clear(s.due)
	}
}

// Wait is Take that waits up to d for enough to come free. It reports false when
// that did not happen, ctx ended, or too many requests wait already.
func (s *Shares) Wait(ctx context.Context, c Client, n int64, d time.Duration) bool {
	s.mu.Lock()
	if !(s.turns && len(s.waiting) > 0) && s.take(c, n) {
		s.mu.Unlock()
		return true
	}
	if n > s.total || !s.mayWait(c) {
		s.mu.Unlock()
		return false
	}
	w := &waiter{client: c, n: n, ready: make(chan struct{})}
	if s.turns {
		w.due = max(s.now, s.due[c.origin()])
		s.due[c.origin()] = w.due + n
	}
	s.waiting = append(s.waiting, w)
	slices.SortStableFunc(s.waiting, func(a, b *waiter) int { return cmp.Compare(a.due, b.due) })
	s.serve() // it may be the next one
	s.mu.Unlock()

	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-w.ready:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.Index(s.waiting, w)
	if i < 0 {
		return true // the share arrived at the last moment
	}
	s.waiting = slices.Delete(s.waiting, i, i+1)
	s.serve() // the room may have been kept for this one
	return false
}

func (s *Shares) mayWait(c Client) bool {
	ofClient, ofOrigin, origin := 0, 0, c.origin()
	for _, w := range s.waiting {
		if w.client.origin() == origin {
			ofOrigin++
			if w.client == c {
				ofClient++
			}
		}
	}
	return len(s.waiting) < maxWaiting && ofOrigin < maxOriginWaiting && ofClient < maxClientWaiting
}

// Used returns how much is taken now, and the most that ever was.
func (s *Shares) Used() (now, peak int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used, s.peak
}
