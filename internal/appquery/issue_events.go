package appquery

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultEventPage = 10
	maxEventPage     = 50
	maxCursorEventID = 64
	maxCursorChars   = 128
)

// IssueEventsQuery asks for one page of an issue's events. Cursor is the
// NextCursor of the page before it, read with the same filter and order.
type IssueEventsQuery struct {
	Filter
	Limit       int
	OldestFirst bool
	Cursor      string
}

// IssueEventPage is one page of events. NextCursor is nil on the last page.
type IssueEventPage struct {
	Events     []EventSample `json:"events"`
	NextCursor *string       `json:"next_cursor"`
}

// eventCursor is the position after an event: its time and, for events of the
// same time, its id.
type eventCursor struct {
	ts time.Time
	id string
}

func (c eventCursor) String() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.ts.UnixMicro(), 10) + "." + c.id))
}

func parseEventCursor(s string) (eventCursor, error) {
	bad := invalid("cursor is not valid")
	if len(s) > maxCursorChars {
		return eventCursor{}, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return eventCursor{}, bad
	}
	micros, id, ok := strings.Cut(string(raw), ".")
	n, err := strconv.ParseInt(micros, 10, 64)
	// PostgreSQL's timestamps end long before the largest int64.
	if !ok || err != nil || n < 0 || n > math.MaxInt64/1000 || len(id) > maxCursorEventID || !utf8.ValidString(id) || strings.ContainsRune(id, 0) {
		return eventCursor{}, bad
	}
	return eventCursor{ts: time.UnixMicro(n).UTC(), id: id}, nil
}

// IssueEvents returns one page of an issue's events in the range, or
// ErrNotFound when the site has no such issue. A page continues from a
// (time, event id) position on app_events_issue_idx, so a late page costs the
// same as the first one.
func (q *Querier) IssueEvents(ctx context.Context, scope Scope, id int64, in IssueEventsQuery) (IssueEventPage, error) {
	out := IssueEventPage{Events: []EventSample{}}
	w, err := q.window(scope, in.Filter)
	if err != nil {
		return out, err
	}
	if in.Limit == 0 {
		in.Limit = defaultEventPage
	}
	if in.Limit < 0 || in.Limit > maxEventPage {
		return out, invalid("limit must be between 1 and %d", maxEventPage)
	}
	var after *eventCursor
	if in.Cursor != "" {
		c, err := parseEventCursor(in.Cursor)
		if err != nil {
			return out, err
		}
		after = &c
	}
	q, done, err := q.begin(ctx)
	if err != nil {
		return out, err
	}
	defer done()
	var found bool
	if err := q.db.QueryRow(ctx, `select exists (select 1 from app_issues where id = $1 and site_id = $2)`, id, scope.SiteID).Scan(&found); err != nil {
		return out, fmt.Errorf("read issue: %w", err)
	}
	if !found {
		return out, ErrNotFound
	}
	// One row more than the page tells whether there is a next one.
	events, err := q.issueEvents(ctx, w, id, in.Limit+1, in.OldestFirst, after)
	if err != nil {
		return out, err
	}
	if len(events) > in.Limit {
		events = events[:in.Limit]
		last := events[in.Limit-1]
		next := eventCursor{ts: last.TS, id: last.EventID}.String()
		out.NextCursor = &next
	}
	out.Events = events
	return out, nil
}

// issueEvents reads up to limit events of the issue, after a position if one
// is given. The caller has checked that the issue belongs to the site.
func (q *Querier) issueEvents(ctx context.Context, w window, id int64, limit int, oldestFirst bool, after *eventCursor) ([]EventSample, error) {
	args := append(w.evArgs(), id, limit)
	order, position := "ts desc, event_id desc", ""
	op := "<"
	if oldestFirst {
		order, op = "ts, event_id", ">"
	}
	if after != nil {
		position = ` and (ts, event_id) ` + op + ` ($9, $10)`
		args = append(args, after.ts, after.id)
	}
	rows, err := q.db.Query(ctx, `
select event_id, ts, release, platform, os_version, arch, device_class, runtime, exit_reason, signal, exit_code, frames, tags, sdk_name
from app_events where `+eventWhere+` and issue_id = $7`+position+` order by `+order+` limit $8`, args...)
	if err != nil {
		return nil, fmt.Errorf("read issue events: %w", err)
	}
	defer rows.Close()
	out := []EventSample{}
	for rows.Next() {
		var e EventSample
		if err := rows.Scan(&e.EventID, &e.TS, &e.Release, &e.Platform, &e.OSVersion, &e.Arch, &e.DeviceClass, &e.Runtime, &e.ExitReason, &e.Signal, &e.ExitCode, &e.Frames, &e.Tags, &e.SDKName); err != nil {
			return nil, err
		}
		if e.Tags == nil {
			e.Tags = map[string]any{}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
