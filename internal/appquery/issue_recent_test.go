package appquery_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/appquery"
	"supermetry/internal/approllup"
)

func TestIssueSeriesHasEventsSinceTheDailyTotals(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	series := func(f appquery.Filter, scope appquery.Scope) []appquery.IssueDay {
		t.Helper()
		det, err := e.q.Issue(ctx, scope, e.f.Issues["I3"], f)
		if err != nil {
			t.Fatal(err)
		}
		return det.Series
	}
	want := func(name string, got []appquery.IssueDay, want ...appquery.IssueDay) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: series = %+v, want %+v", name, got, want)
		}
	}
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 11, day, hour, minute, 0, 0, time.UTC) }
	add := func(id string, ts time.Time, install string, occ int) {
		e.f.Insert(t, appfixture.Event{ID: id, Kind: "crash", Release: "1.10.0", Platform: "linux", At: ts, Install: install, Issue: "I3", Occ: occ})
	}
	// e7 of the data set is on the local 14 November at 23:55.
	want("daily totals only", series(full(), e.scope), iday("2026-11-12", 0, 0), iday("2026-11-13", 0, 0), iday("2026-11-14", 1, 1), iday("2026-11-15", 0, 0))

	add("n1", at(15, 9, 50), "A", 3)
	add("n2", at(15, 9, 55), "A", 1)
	add("n3", at(14, 18, 16), "B", 1) // one minute after the local midnight
	add("n4", at(12, 7, 0), "B", 1)   // reported late
	now := []appquery.IssueDay{iday("2026-11-12", 1, 1), iday("2026-11-13", 0, 0), iday("2026-11-14", 1, 1), iday("2026-11-15", 5, 2)}
	want("new events", series(full(), e.scope), now...)
	beta := full()
	beta.Environment = "beta"
	want("filters do not apply", series(beta, e.scope), now...)
	want("only the past", series(appquery.Filter{From: d("2026-11-13"), To: d("2026-11-14")}, e.scope), now[1], now[2])

	for _, day := range []string{"2026-11-12", "2026-11-13", "2026-11-14", "2026-11-15"} {
		if err := approllup.RecomputeDay(ctx, e.f.Pool, e.f.SiteID, d(day)); err != nil {
			t.Fatal(err)
		}
	}
	want("after the next totals", series(full(), e.scope), now...)

	// The raw events of the first day are partly out of the retention: its total stays.
	short := e.scope
	short.RetentionDays = 3
	want("retention", series(full(), short), now...)
	if _, err := e.f.Pool.Exec(ctx, `delete from app_events where issue_id = $1`, e.f.Issues["I3"]); err != nil {
		t.Fatal(err)
	}
	want("totals without raw events", series(full(), e.scope), now...)
}
