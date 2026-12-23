package appingest

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"supermetry/internal/dropstats"
)

// longestWait is how long an event with an unclear error may wait after the
// database took other events. Until then the database may be at fault itself.
const longestWait = 5 * time.Minute

// smallestStep is the least number of waiting events tried at once. Finding the
// bad ones among them seldom takes more refused writes than maxRefused.
const smallestStep = 8

// waiting holds the events the database refused with an unclear error, which can
// be the fault of the event or of the database, and refused parts that are not
// searched to the end yet (see maxRefused). They are beside the batch, so new
// events are always written, and one of those may settle whose fault it is. They
// keep their places in the queue, so there is a bound: a quarter of the queue for
// one project and half of it for all.
type waiting struct {
	bySite map[int32][]Queued // the next to try first
	count  int
	next   time.Time // when they are tried again
	pause  time.Duration
	step   int // how many are tried at once
	logged time.Time
}

// wait puts refused events among the waiting ones: those that were not tried
// alone yet to the front, the others to the back.
func (w *Writer) wait(unsearched, tried []Queued, err error) {
	if len(unsearched)+len(tried) == 0 {
		return
	}
	w.waiting.putFront(unsearched)
	for _, q := range tried {
		w.waiting.bySite[q.SiteID] = append(w.waiting.bySite[q.SiteID], q)
	}
	w.waiting.count += len(tried)
	size := int(w.in.size)
	over := w.waiting.shorten(size/4, size/2)
	w.giveUp(over, "app events dropped, too many wait after the database refused them", err)
	if now := time.Now(); w.waiting.count > 0 && now.Sub(w.waiting.logged) >= retryLogEvery {
		w.waiting.logged = now
		slog.Warn("app events refused by the database are kept and tried again, it is not known yet which of them are the cause",
			"events", w.waiting.count, "projects", len(w.waiting.bySite), "error", describe(err))
	}
}

// waitedEnough reports whether an event is still refused long after the database
// began to take others, which it still does.
func (w *Writer) waitedEnough(q Queued) bool {
	return !q.othersStoredAt.IsZero() && time.Since(q.othersStoredAt) > w.waitLimit && time.Since(w.storedAt) < w.waitLimit
}

// retryWaiting tries some of the waiting events of every project when it is time.
func (w *Writer) retryWaiting(ctx context.Context) {
	if w.waiting.count == 0 || time.Now().Before(w.waiting.next) || ctx.Err() != nil {
		return
	}
	if w.waiting.pause == 0 {
		w.waiting.pause = firstPause
	}
	// A search that has to stop early begins again with large parts, so only as
	// many are tried as one pass can search. When none is left of them, more follow.
	before, step := w.waiting.count, max(w.waiting.step, smallestStep)
	batch := w.waiting.take(step)
	left, _ := w.store(ctx, w.attemptLimit, batch)
	w.waiting.putFront(left)
	if w.waiting.count == before-len(batch) {
		w.waiting.step = min(step*2, w.batchSize)
	} else {
		w.waiting.step = max(step/4, smallestStep)
	}
	if w.waiting.count < before { // some were stored or given up: go on after the new events
		w.waiting.next, w.waiting.pause = time.Now(), firstPause
		return
	}
	w.waiting.next = time.Now().Add(w.waiting.pause)
	w.waiting.pause = min(w.waiting.pause*2, longestPause)
}

// noteStored starts the clock of events that wait while others are stored.
func (w *Writer) noteStored(now time.Time) {
	for _, events := range w.waiting.bySite {
		for i := range events {
			if events[i].othersStoredAt.IsZero() {
				events[i].othersStoredAt = now
			}
		}
	}
}

// giveUp counts and logs events that will never be stored.
func (w *Writer) giveUp(events []Queued, message string, err error) {
	if len(events) == 0 {
		return
	}
	slog.Error(message, "events", len(events), "projects", len(byProject(events)), "error", describe(err))
	w.in.lose(events, dropstats.AppInvalid)
	w.in.settle(len(events))
}

// due returns a channel that is ready when the waiting events are tried again.
func (l *waiting) due() <-chan time.Time {
	if l.count == 0 {
		return nil
	}
	return time.After(time.Until(l.next))
}

func (l *waiting) putFront(events []Queued) {
	for _, part := range byProject(events) {
		l.bySite[part[0].SiteID] = append(part, l.bySite[part[0].SiteID]...)
		l.count += len(part)
	}
}

// take removes up to n events, an equal share from each project.
func (l *waiting) take(n int) []Queued {
	var out []Queued
	share := max(n/max(len(l.bySite), 1), 1)
	for site, events := range l.bySite {
		k := min(share, len(events), n-len(out))
		out = append(out, events[:k]...)
		l.set(site, slices.Clone(events[k:]))
	}
	l.count -= len(out)
	return out
}

func (l *waiting) takeAll() []Queued {
	var out []Queued
	for _, events := range l.bySite {
		out = append(out, events...)
	}
	*l = waiting{bySite: map[int32][]Queued{}}
	return out
}

// shorten removes the events over the bounds, those tried last first. The bound
// for all takes from the project with the most.
func (l *waiting) shorten(perProject, all int) (over []Queued) {
	cut := func(site int32, keep int) {
		events := l.bySite[site]
		over = append(over, events[keep:]...)
		l.count -= len(events) - keep
		l.set(site, slices.Clone(events[:keep]))
	}
	for site, events := range l.bySite {
		if len(events) > perProject {
			cut(site, perProject)
		}
	}
	for l.count > all {
		var most int32
		for site, events := range l.bySite {
			if len(events) > len(l.bySite[most]) {
				most = site
			}
		}
		keep := max(len(l.bySite[most])/2, len(l.bySite[most])-(l.count-all))
		cut(most, keep)
	}
	return over
}

func (l *waiting) set(site int32, events []Queued) {
	if len(events) == 0 {
		delete(l.bySite, site)
		return
	}
	l.bySite[site] = events
}
