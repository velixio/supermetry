package appissues

import "time"

// SetTick replaces the writer's ticker; the sent time is the writer's clock.
func (w *FeedbackWriter) SetTick(tick <-chan time.Time) { w.tick = tick }

// AddWaiting lets the writer remember n reports of a project whose events never
// come. Call it only before Run.
func (w *FeedbackWriter) AddWaiting(site int32, n int, at time.Time) {
	items := make([]waitingFeedback, n)
	for i := range items {
		items[i] = waitingFeedback{id: -int64(site)*10_000 - int64(i), site: site, at: at, next: at}
	}
	w.wait(items)
}

// Waiting is the number of reports still looking for their event. Call it only
// after Run has returned.
func (w *FeedbackWriter) Waiting() int { return len(w.waiting) }

// MergedSQL is the query of Merged, for a check of its plan.
const MergedSQL = mergedSQL
