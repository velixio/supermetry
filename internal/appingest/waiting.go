package appingest

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/lateerase"
)

// longestWait is how long an event with an unclear error may wait after the
// database took a comparable event. Until then the database may be at fault
// itself.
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
//
// The bound does not apply while the database may refuse everything (held).
// Then the queue fills and the front doors refuse new events, as in an outage.
// Projects that few events wait for get some room beyond the full queue: when
// the database takes an error of theirs, it is not the one at fault.
type waiting struct {
	bySite map[int32][]Queued // the next to try first
	count  int
	next   time.Time // when they are tried again
	pause  time.Duration
	step   int  // how many are tried at once
	held   bool // the bound does not apply
	logged time.Time
}

// wait puts refused events among the waiting ones: those that were not tried
// alone yet to the front, the others to the back. doubt means that the database may
// refuse any event at the moment. Before events over the bound are given up, ask
// settles whether it does. wait returns the doubt it ends with.
func (w *Writer) wait(unsearched, tried []Queued, err error, doubt bool, ask func() bool) bool {
	if len(unsearched)+len(tried) == 0 {
		return doubt
	}
	w.waiting.putFront(unsearched)
	for _, q := range tried {
		w.waiting.bySite[q.SiteID] = append(w.waiting.bySite[q.SiteID], q)
	}
	w.waiting.count += len(tried)
	size := int(w.in.size)
	if !doubt && !w.waiting.held && w.waiting.over(size/4, size/2) {
		doubt = ask()
	}
	w.waiting.held = w.waiting.held || doubt
	if !w.waiting.held {
		over := w.waiting.shorten(size/4, size/2)
		w.giveUp(over, "app events dropped, too many wait after the database refused them", err)
	}
	if now := time.Now(); w.waiting.count > 0 && now.Sub(w.waiting.logged) >= retryLogEvery {
		w.waiting.logged = now
		slog.Warn("app events refused by the database are kept and tried again, it is not known yet which of them are the cause",
			"events", w.waiting.count, "projects", len(w.waiting.bySite), "error", describe(err))
	}
	return doubt
}

// reviewHold ends the hold when few of the held events are left, and tells the
// front doors which projects fill the queue. The bound applies again only at half
// of it, so that the last held events are not over it at once.
func (w *Writer) reviewHold() {
	size := int(w.in.size)
	var crowd []int32
	most := 0
	for site, events := range w.waiting.bySite {
		most = max(most, len(events))
		if len(events) > size/4 {
			crowd = append(crowd, site)
		}
	}
	if most <= size/8 && w.waiting.count <= size/4 {
		w.waiting.held = false
	}
	if !w.waiting.held || len(crowd) == 0 {
		w.in.crowd.Store(nil)
		return
	}
	w.in.crowd.Store(&crowd)
}

// waitedEnough reports whether an event is still refused long after the database
// began to take comparable ones, which it still does.
func (w *Writer) waitedEnough(q Queued) bool {
	return !q.othersStoredAt.IsZero() && time.Since(q.othersStoredAt) > w.waitLimit && time.Since(w.storedLike(q)) < w.waitLimit
}

// storedLike returns when the database last took an event that says something
// about this one: a stored session says nothing about an error.
func (w *Writer) storedLike(q Queued) time.Time {
	if hasIssue(q) {
		return w.issueStoredAt
	}
	return w.storedAt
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
	w.waiting.pause = dbretry.LongerPause(w.waiting.pause, w.tries.Stopping)
}

// noteStored starts the clock of the waiting events for which a comparable one was
// stored since began. While the database may refuse everything, no clock runs.
func (w *Writer) noteStored(began time.Time, doubt bool) {
	for _, events := range w.waiting.bySite {
		for i, q := range events {
			switch at := w.storedLike(q); {
			case doubt:
				events[i].othersStoredAt = time.Time{}
			case q.othersStoredAt.IsZero() && at.After(began):
				events[i].othersStoredAt = at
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
	w.deleteDetails(events)
	w.in.settle(len(events))
}

// deleteDetails deletes the bodies and attachments of events that waited and are given
// up now. Without their event, these details are of no use.
func (w *Writer) deleteDetails(events []Queued) {
	ctx, cancel := context.WithTimeout(context.Background(), firstAttempt)
	defer cancel()
	var gone details
	for _, q := range events {
		if lateerase.Late(q.ReceivedAt) {
			gone.add(q)
		}
	}
	if err := gone.delete(ctx, w.pool, "app_event_attachments", "app_event_bodies"); err != nil {
		slog.Error("details of dropped app events were not deleted", "events", len(gone.ids), "error", describe(err))
	}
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

// over reports whether more events wait than the bounds allow.
func (l *waiting) over(perProject, all int) bool {
	for _, events := range l.bySite {
		if len(events) > perProject {
			return true
		}
	}
	return l.count > all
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
