package appissues

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Feedback is a stored report as the API returns it. It never carries the
// email hash or the user hash; HasContact only says whether a contact address was given.
// Release and Environment are those of the event the report is about, read from
// the stored event: reports have neither of their own.
type Feedback struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	IssueID     *int64    `json:"issue_id"`
	IssueTitle  *string   `json:"issue_title"`
	EventID     *string   `json:"event_id"`
	Name        *string   `json:"name"`
	HasContact  bool      `json:"has_contact"`
	Message     string    `json:"message"`
	URL         *string   `json:"url"`
	Release     *string   `json:"release"`
	Environment *string   `json:"environment"`
}

// FeedbackQuery asks for one page of a project's reports, newest first.
type FeedbackQuery struct {
	IssueID int64 // 0: all of the project's
	Linked  *bool // nil: with and without an issue
	Limit   int
	// Before continues after the report of this time and BeforeID. Without
	// BeforeID, other reports of exactly that time are skipped.
	Before   time.Time
	BeforeID int64
}

// Feedback lists a project's reports, newest first. An issue's list includes
// the reports of the issues merged into it, and such reports name the issue
// that is left. The page is cut before anything is joined, so only its own rows
// look up their issue and event.
func (s *Service) Feedback(ctx context.Context, siteID int32, q FeedbackQuery) ([]Feedback, error) {
	db, done, err := s.limit.Begin(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	defer done()
	if q.Limit <= 0 {
		q.Limit = defaultTimelineLimit
	}
	q.Limit = min(q.Limit, maxTimelineLimit)
	args := []any{siteID, q.Limit}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where := "site_id = $1"
	if q.IssueID != 0 {
		if err := issueExists(ctx, db, siteID, q.IssueID); err != nil {
			return nil, err
		}
		// The IDs are read first so that the planner knows how few they are.
		rows, err := db.Query(ctx, `select id from app_issues where site_id = $1 and merged_into = $2`, siteID, q.IssueID)
		if err != nil {
			return nil, fmt.Errorf("read merged issues: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return nil, fmt.Errorf("read merged issues: %w", err)
		}
		where += " and issue_id = any(" + arg(append(ids, q.IssueID)) + ")"
	}
	// Written out, not as a parameter, so that the partial indexes are used.
	if q.Linked != nil && *q.Linked {
		where += " and issue_id is not null"
	} else if q.Linked != nil {
		where += " and issue_id is null"
	}
	if !q.Before.IsZero() && q.BeforeID != 0 {
		where += " and (at, id) < (" + arg(q.Before) + ", " + arg(q.BeforeID) + ")"
	} else if !q.Before.IsZero() {
		where += " and at < " + arg(q.Before)
	}
	rows, err := db.Query(ctx, `
with page as materialized (
  select id, at, issue_id, event_id, name, email_hash is not null as has_contact, message, url
  from app_feedback where `+where+` order by at desc, id desc limit $2
)
select p.id, p.at, i.id, i.title, p.event_id, p.name, p.has_contact, p.message, p.url, nullif(e.release, ''), nullif(e.environment, '')
from page p
left join app_issues own on own.id = p.issue_id and own.site_id = $1
left join app_issues i on i.id = coalesce(own.merged_into, own.id) and i.site_id = $1
left join lateral (
  select ev.release, ev.environment
  from app_event_bodies b
  join app_events ev on ev.site_id = b.site_id and ev.issue_id = i.id and ev.ts = b.ts and ev.event_id = b.event_id
  where b.site_id = $1 and b.event_id = p.event_id limit 1
) e on true
order by p.at desc, p.id desc`, args...)
	if err != nil {
		return nil, fmt.Errorf("read feedback: %w", err)
	}
	defer rows.Close()
	out := []Feedback{}
	for rows.Next() {
		var f Feedback
		if err := rows.Scan(&f.ID, &f.At, &f.IssueID, &f.IssueTitle, &f.EventID, &f.Name, &f.HasContact, &f.Message, &f.URL, &f.Release, &f.Environment); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
