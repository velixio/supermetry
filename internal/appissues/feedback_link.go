package appissues

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"supermetry/internal/dbretry"
)

// Events and reports are written by separate queues, so a report is often
// stored just before the event it is about. The writer remembers such reports
// and looks for the event again after 2 s, then each time the report's age has
// doubled, until a try after an hour fails. Nothing is queried while no report
// is waiting. An event without a stored body (its queue was full) is not found.

const (
	feedbackLinkFor     = time.Hour           // the first failed try at this age is the last
	feedbackLinkBatch   = 500                 // reports looked up per pass
	feedbackLinkRetry   = time.Minute         // after a database error
	feedbackWaitingSite = 200                 // remembered per project, and picked up at start
	feedbackWaitingMax  = 5000                // remembered in all
	feedbackLoadMax     = 1000                // unlinked reports picked up at start
	feedbackLoadAge     = 30 * 24 * time.Hour // event detail is kept no longer
	feedbackDroppedLog  = 10 * time.Minute    // how often reports given up early are logged
	feedbackKept        = time.Minute         // one stored later than this was kept during an outage
)

type waitingFeedback struct {
	site int32
	id   int64
	at   time.Time
	next time.Time // the arrival at first: due at once
}

// newWaiting returns the entry of a report that is stored now. The age of one that was kept
// while the database was away counts from now, because its event was kept as well and can be
// stored later.
func newWaiting(it FeedbackItem, id int64) waitingFeedback {
	at := it.At
	if time.Since(at) > feedbackKept {
		at = time.Now()
	}
	return waitingFeedback{site: it.SiteID, id: id, at: at, next: at}
}

// wait remembers reports. One that finds no room takes the place of the oldest
// of its own project, or of the project with the most, so that a project whose
// events never come leaves room for the others.
func (w *FeedbackWriter) wait(items []waitingFeedback) {
	perSite := map[int32]int{}
	for _, it := range w.waiting {
		perSite[it.site]++
	}
	for _, it := range items {
		from := it.site
		if perSite[from] < feedbackWaitingSite && len(w.waiting) >= feedbackWaitingMax {
			for site, n := range perSite {
				if n > perSite[from] {
					from = site
				}
			}
		}
		if perSite[from] >= feedbackWaitingSite || len(w.waiting) >= feedbackWaitingMax {
			w.dropped++
			i := slices.IndexFunc(w.waiting, func(o waitingFeedback) bool { return o.site == from })
			if i < 0 {
				continue
			}
			w.waiting = slices.Delete(w.waiting, i, i+1)
			perSite[from]--
		}
		w.waiting = append(w.waiting, it)
		perSite[it.site]++
	}
}

// logDropped says now and then how many reports were given up for lack of room.
func (w *FeedbackWriter) logDropped(now time.Time) {
	if w.dropped > 0 && now.Sub(w.droppedLogged) >= feedbackDroppedLog {
		slog.Warn("app feedback: too many reports without a stored event, some stay unlinked", "reports", w.dropped)
		w.dropped, w.droppedLogged = 0, now
	}
}

// loadWaiting picks up the newest unlinked reports of an earlier run, a limited
// number of each project. Those older than feedbackLinkFor get one try. Reports that are
// waiting already are left alone.
func (w *FeedbackWriter) loadWaiting(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, dbretry.FirstAttempt) // new reports wait for this
	defer cancel()
	known := make(map[int64]bool, len(w.waiting))
	for _, it := range w.waiting {
		known[it.id] = true
	}
	rows, err := w.pool.Query(ctx, `select site_id, id, at from (
	select site_id, id, at, row_number() over (partition by site_id order by at desc) as n
	from app_feedback
	where issue_id is null and event_id is not null and at > now() - $1::interval
) f where n <= $2 order by n, at desc limit $3`, feedbackLoadAge, feedbackWaitingSite, feedbackLoadMax)
	if err != nil {
		return err
	}
	defer rows.Close()
	var items []waitingFeedback
	for rows.Next() {
		var it waitingFeedback
		if err := rows.Scan(&it.site, &it.id, &it.at); err != nil {
			return err
		}
		it.next = it.at
		if !known[it.id] {
			items = append(items, it)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	slices.Reverse(items) // oldest first, as when they arrive
	w.wait(items)
	return nil
}

// linkWaiting looks up the events of up to feedbackLinkBatch due reports. The
// event body's primary key finds the event without scanning the project's
// events; the event row then names the issue, always of the report's project, and
// the user if the report does not. The tables are named in the order in which new
// partitions lock them.
func (w *FeedbackWriter) linkWaiting(ctx context.Context, now time.Time) (err error) {
	var ids []int64
	defer func() {
		if err == nil {
			return
		}
		for i := range w.waiting {
			if slices.Contains(ids, w.waiting[i].id) {
				w.waiting[i].next = now.Add(feedbackLinkRetry)
			}
		}
	}()
	var due []*waitingFeedback
	for i := range w.waiting {
		if it := &w.waiting[i]; !it.next.After(now) {
			due = append(due, it)
		}
	}
	// Those due longest go first, so that each gets its turn.
	slices.SortStableFunc(due, func(a, b *waitingFeedback) int { return a.next.Compare(b.next) })
	for _, it := range due[:min(len(due), feedbackLinkBatch)] {
		it.next = now.Add(max(now.Sub(it.at), feedbackFlushEvery))
		ids = append(ids, it.id)
	}
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, dbretry.FirstAttempt) // new reports wait for this
	defer cancel()
	rows, err := w.pool.Query(ctx, `
update app_feedback f set issue_id = i.id, user_hash = coalesce(f.user_hash, e.user_hash)
from app_events e
join app_event_bodies b on b.site_id = e.site_id and b.ts = e.ts and b.event_id = e.event_id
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
