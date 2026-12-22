package appissues

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// Events and reports are written by separate queues, so a report is often
// stored just before the event it is about. The writer remembers such reports
// and looks for the event again after 2 s, then each time the report's age has
// doubled, for about an hour. Nothing is queried while no report is waiting.

const (
	feedbackLinkFor    = time.Hour           // no further try once a report is older
	feedbackLinkBatch  = 100                 // reports looked up per pass
	feedbackWaitingMax = 5000                // beyond this, reports wait for the next start
	feedbackLoadMax    = 1000                // unlinked reports picked up at start
	feedbackLoadAge    = 30 * 24 * time.Hour // event detail is kept no longer
)

type waitingFeedback struct {
	id   int64
	at   time.Time
	next time.Time // zero: due at once
}

func (w *FeedbackWriter) wait(items []waitingFeedback) {
	if room := feedbackWaitingMax - len(w.waiting); len(items) > room {
		items = items[:max(room, 0)]
	}
	w.waiting = append(w.waiting, items...)
}

// loadWaiting picks up the newest unlinked reports of an earlier run. Those
// older than feedbackLinkFor get one try.
func (w *FeedbackWriter) loadWaiting(ctx context.Context) error {
	rows, err := w.pool.Query(ctx, `select id, at from app_feedback
where issue_id is null and event_id is not null and at > now() - $1::interval
order by at desc limit $2`, feedbackLoadAge, feedbackLoadMax)
	if err != nil {
		return err
	}
	defer rows.Close()
	var items []waitingFeedback
	for rows.Next() {
		var it waitingFeedback
		if err := rows.Scan(&it.id, &it.at); err != nil {
			return err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.wait(items)
	return nil
}

// linkWaiting looks up the events of up to feedbackLinkBatch due reports. The
// event body's primary key finds the event without scanning the project's
// events; the event row then names the issue, always of the report's project.
func (w *FeedbackWriter) linkWaiting(ctx context.Context, now time.Time) error {
	var ids []int64
	for i := range w.waiting {
		it := &w.waiting[i]
		if it.next.After(now) {
			continue
		}
		it.next = now.Add(max(now.Sub(it.at), feedbackFlushEvery))
		if ids = append(ids, it.id); len(ids) == feedbackLinkBatch {
			break
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := w.pool.Query(ctx, `
update app_feedback f set issue_id = i.id
from app_event_bodies b
join app_events e on e.site_id = b.site_id and e.ts = b.ts and e.event_id = b.event_id
join app_issues i on i.id = e.issue_id and i.site_id = e.site_id
where f.id = any($1) and f.issue_id is null and b.site_id = f.site_id and b.event_id = f.event_id
returning f.id`, ids)
	if err != nil {
		return fmt.Errorf("link feedback: %w", err)
	}
	defer rows.Close()
	var linked []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("link feedback: %w", err)
		}
		linked = append(linked, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("link feedback: %w", err)
	}
	w.waiting = slices.DeleteFunc(w.waiting, func(it waitingFeedback) bool {
		return slices.Contains(linked, it.id) || slices.Contains(ids, it.id) && now.Sub(it.at) > feedbackLinkFor
	})
	return nil
}
