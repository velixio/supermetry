package appquery_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"supermetry/internal/appquery"
)

// seedIssueEvents adds 50 events to I3 on 2026-11-13, in pairs that share a
// timestamp, so pages also break between events of the same time.
func seedIssueEvents(t *testing.T, e env) {
	t.Helper()
	if _, err := e.f.Pool.Exec(context.Background(), `
insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,level,release,environment,platform,occurrences,frames,sdk_name)
select 7, timestamptz '2026-11-13 00:00+00' + (g / 2) * interval '1 minute', now(), 'page' || lpad(g::text, 2, '0'), $1,
       'error', 'error', '1.10.0', case when g % 5 = 0 then 'beta' else 'production' end, 'linux', 1, 'a.go:1 f', 'sentry.go'
from generate_series(0, 49) g`, e.f.Issues["I3"]); err != nil {
		t.Fatal(err)
	}
}

// walk reads every page and returns the event ids in the order they came.
func walk(t *testing.T, e env, f appquery.Filter, limit int, oldest bool) []string {
	t.Helper()
	var ids []string
	in := appquery.IssueEventsQuery{Filter: f, Limit: limit, OldestFirst: oldest}
	for range 100 {
		page, err := e.q.IssueEvents(context.Background(), e.scope, e.f.Issues["I3"], in)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) > limit {
			t.Fatalf("page of %d events, limit %d", len(page.Events), limit)
		}
		for _, ev := range page.Events {
			ids = append(ids, ev.EventID)
		}
		if page.NextCursor == nil {
			return ids
		}
		in.Cursor = *page.NextCursor
	}
	t.Fatal("paging never ends")
	return nil
}

func TestIssueEventsPagesThroughEveryEventOnce(t *testing.T) {
	e := setup(t)
	seedIssueEvents(t, e)
	// e7, the fixture's own event of I3, is the newest.
	want := []string{"e7"}
	for g := 49; g >= 0; g-- {
		want = append(want, fmt.Sprintf("page%02d", g))
	}
	for _, limit := range []int{1, 7, 10, 50} {
		if got := walk(t, e, full(), limit, false); !slices.Equal(got, want) {
			t.Fatalf("newest first, limit %d = %v", limit, got)
		}
	}
	slices.Reverse(want)
	if got := walk(t, e, full(), 7, true); !slices.Equal(got, want) {
		t.Fatalf("oldest first = %v", got)
	}
	f := full()
	f.Environment = "beta"
	if got := walk(t, e, f, 3, false); len(got) != 10 || got[0] != "page45" || got[9] != "page00" {
		t.Fatalf("beta only = %v", got)
	}
	// The issue detail's latest events are the start of the first page.
	d, err := e.q.Issue(context.Background(), e.scope, e.f.Issues["I3"], full())
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(want)
	for i, ev := range d.LatestEvents {
		if ev.EventID != want[i] {
			t.Fatalf("latest event %d = %s, want %s", i, ev.EventID, want[i])
		}
	}
}

func TestIssueEventsStayInsideTheSiteAndItsRetention(t *testing.T) {
	e := setup(t)
	seedIssueEvents(t, e)
	ctx := context.Background()
	in := appquery.IssueEventsQuery{Filter: full()}
	other := e.scope
	other.SiteID = 8
	if _, err := e.q.IssueEvents(ctx, other, e.f.Issues["I3"], in); !errors.Is(err, appquery.ErrNotFound) {
		t.Fatalf("other site = %v, want ErrNotFound", err)
	}
	if _, err := e.q.IssueEvents(ctx, e.scope, 999999, in); !errors.Is(err, appquery.ErrNotFound) {
		t.Fatalf("unknown issue = %v, want ErrNotFound", err)
	}
	short := e.scope
	short.RetentionDays = 1 // now is 2026-11-15 10:00 UTC, so only e7 is left
	page, err := e.q.IssueEvents(ctx, short, e.f.Issues["I3"], in)
	if err != nil || len(page.Events) != 1 || page.Events[0].EventID != "e7" || page.NextCursor != nil {
		t.Fatalf("one day of retention = %+v %v", page, err)
	}
}

func TestIssueEventsRejectsBadInput(t *testing.T) {
	e := setup(t)
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, in := range map[string]appquery.IssueEventsQuery{
		"negative limit": {Limit: -1},
		"large limit":    {Limit: 51},
		"not base64":     {Cursor: "***"},
		"no separator":   {Cursor: enc("123")},
		"no time":        {Cursor: enc("x.e1")},
		"huge time":      {Cursor: enc("9223372036854775807.e1")},
		"nul":            {Cursor: enc("1.a\x00b")},
		"bad utf-8":      {Cursor: enc("1.a\xff")},
		"long id":        {Cursor: enc("1." + strings.Repeat("a", 65))},
	} {
		in.Filter = full()
		if _, err := e.q.IssueEvents(context.Background(), e.scope, e.f.Issues["I3"], in); !errors.Is(err, appquery.ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
}

// TestEventPageUsesTheIssueIndex checks that a page in the middle of an issue
// is an index range scan. Run with -v to see the plan.
func TestEventPageUsesTheIssueIndex(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	if _, err := e.f.Pool.Exec(ctx, `
insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,release,platform,occurrences)
select 7, timestamptz '2026-10-02 00:00+00' + g * interval '100 seconds', now(), 'g' || g, 1 + g % 20, 'error', '1.0', 'linux', 1 from generate_series(1, 30000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.f.Pool.Exec(ctx, `analyze app_events`); err != nil {
		t.Fatal(err)
	}
	rows, err := e.f.Pool.Query(ctx, `explain (analyze, costs off, timing off, summary off) select event_id, ts from app_events
where site_id = 7 and ts >= '2026-10-02' and ts < '2026-11-16' and issue_id = 1 and (ts, event_id) < ('2026-10-20 00:00+00', 'g1') order by ts desc, event_id desc limit 11`)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	text := strings.Join(plan, "\n")
	t.Log("\n" + text)
	if !strings.Contains(text, "site_id_issue_id_ts_idx") || strings.Contains(text, "Seq Scan") {
		t.Fatalf("a page does not read the issue index:\n%s", text)
	}
}
