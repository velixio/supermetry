package appingest

import (
	"time"

	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/salts"
	"supermetry/internal/sites"
)

// Places is room in the queue, held for the events of one request. A front door
// takes it before it stores or answers anything, so a full queue refuses the
// request as a whole and the sender can send it again. A Places is used by one
// goroutine at a time. A nil Places, of a server without App Monitoring, accepts
// nothing.
type Places struct {
	in *Intake
	n  int
}

// Reserve holds room for n events of the site. When there is none, the events
// are counted as dropped and ok is false: answer "try again later". A request
// never needs more than the whole queue. Release what was not used.
func (in *Intake) Reserve(site sites.Site, now time.Time, n int) (p *Places, ok bool) {
	p = &Places{in: in}
	return p, p.Grow(site, now, n)
}

// Grow makes sure that there is room for at least n events, or reports false
// and counts n events as dropped.
func (p *Places) Grow(site sites.Site, now time.Time, n int) bool {
	more := min(n, int(p.in.size)) - p.n
	if more <= 0 {
		return true
	}
	if !p.in.hold(more) {
		health.AppIngestQueueFull.Add(uint64(n))
		for range n {
			p.in.Drop(site, now, dropstats.AppRateLimited)
		}
		return false
	}
	p.n += more
	return true
}

// Split moves the room for one event to a Places of its own, for an event that
// is accepted after the request.
func (p *Places) Split() *Places {
	one := &Places{in: p.in}
	if p.n > 0 {
		p.n--
		one.n = 1
	}
	return one
}

// Join takes back what Split gave, when the event is accepted now after all.
func (p *Places) Join(one *Places) {
	p.n += one.n
	one.n = 0
}

// Accept is Intake.Accept for an event that has room already.
func (p *Places) Accept(site sites.Site, budgetKey string, now time.Time, ev Event) Outcome {
	if p == nil {
		return Outcome{}
	}
	return p.in.accept(site, budgetKey, now, ev, p)
}

// Release gives back what was not used.
func (p *Places) Release() {
	if p == nil {
		return
	}
	p.in.places.Add(-int64(p.n))
	p.n = 0
}

// hold takes n places, all or none.
func (in *Intake) hold(n int) bool {
	in.stateMu.RLock()
	defer in.stateMu.RUnlock()
	if in.closed {
		return false
	}
	for {
		held := in.places.Load()
		if held+int64(n) > in.size {
			return false
		}
		if in.places.CompareAndSwap(held, held+int64(n)) {
			return true
		}
	}
}

// enqueue puts an event on the queue, in a place of p when it has one. The
// channel has room for every place, so the send never waits.
func (in *Intake) enqueue(q Queued, p *Places) bool {
	if p == nil || p.n == 0 {
		p = &Places{in: in}
		if !in.hold(1) {
			return false
		}
		p.n = 1
		defer p.Release()
	}
	in.stateMu.RLock()
	defer in.stateMu.RUnlock()
	if in.closed {
		return false
	}
	in.queued.Add(1) // before the send, so Settled never sees an event handled but not yet counted
	in.ch <- q
	p.n--
	return true
}

// settle records that the writer is done with n events, stored or given up on,
// and frees their places.
func (in *Intake) settle(n int) {
	in.handled.Add(int64(n))
	in.places.Add(-int64(n))
}

// lose counts events that were accepted but will never be stored.
func (in *Intake) lose(events []Queued, reason dropstats.Reason) {
	health.AppIngestWriteFailed.Add(uint64(len(events)))
	if in.dropStats == nil {
		return
	}
	for _, q := range events {
		tz := q.TZ
		if tz == nil {
			tz = time.UTC
		}
		in.dropStats.Record(q.SiteID, salts.LocalDay(q.ReceivedAt, tz), reason, "")
	}
}
