package appissues

import "time"

// SetTick replaces the writer's ticker; the sent time is the writer's clock.
func (w *FeedbackWriter) SetTick(tick <-chan time.Time) { w.tick = tick }

// Waiting is the number of reports still looking for their event. Call it only
// after Run has returned.
func (w *FeedbackWriter) Waiting() int { return len(w.waiting) }
