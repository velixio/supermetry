package appquery_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/appquery"
	"supermetry/internal/querylimit"
)

// The project is in Kathmandu (+05:45). At 20:00 UTC on 15 November it is 01:45 on the 16th
// there, so two days of retention reach back to 01:45 on the 14th.
func TestDataAvailableFrom(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 15, 20, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 11, 15, 18, 15, 0, 0, time.UTC)
	const old = "2026-01-01 00:00+00"
	for name, c := range map[string]struct {
		now           time.Time
		created, from string
		days          int
		zone          *time.Location
		raw, stored   string
	}{
		"cut":                                   {now, old, "2026-11-10", 2, f.Loc, "2026-11-15", "2026-11-14"},
		"cut, in UTC":                           {now, old, "2026-11-10", 2, time.UTC, "2026-11-14", "2026-11-13"},
		"cut at midnight":                       {midnight, old, "2026-11-10", 2, f.Loc, "2026-11-14", "2026-11-14"},
		"starts on the day of the cut":          {now, old, "2026-11-14", 2, f.Loc, "2026-11-15", ""},
		"starts after the cut":                  {now, old, "2026-11-15", 2, f.Loc, "", ""},
		"kept forever":                          {now, old, "2026-11-10", 0, f.Loc, "", ""},
		"created in the period, before the cut": {now, "2026-11-12 00:00+00", "2026-11-10", 2, f.Loc, "2026-11-15", "2026-11-14"},
		"created on the day of the cut":         {now, "2026-11-14 00:00+00", "2026-11-10", 2, f.Loc, "", ""},
		"new project":                           {now, "2026-11-15 12:00+00", "2026-11-10", 2, f.Loc, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.Pool.Exec(ctx, `update sites set created_at = $2::text::timestamptz where id = $1`, f.SiteID, c.created); err != nil {
				t.Fatal(err)
			}
			q := appquery.New(f.Pool, func() time.Time { return c.now })
			scope := appquery.Scope{SiteID: f.SiteID, OrgID: f.OrgID, TZ: c.zone, RetentionDays: c.days}
			period := appquery.Filter{From: d(c.from), To: d("2026-11-16")}
			if got, err := q.DataAvailableFrom(ctx, scope, period); err != nil || got != c.raw {
				t.Errorf("events = %q, %v, want %q", got, err, c.raw)
			}
			if got, err := q.AdoptionAvailableFrom(ctx, scope, period); err != nil || got != c.stored {
				t.Errorf("stored days = %q, %v, want %q", got, err, c.stored)
			}
		})
	}
}

// Every report says it, and does so within its one place among the reads.
func TestReportsSayFromWhenTheyAreComplete(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	q := appquery.New(f.Pool, func() time.Time { return time.Date(2026, 11, 15, 20, 0, 0, 0, time.UTC) }).WithLimit(querylimit.New(1, 2*time.Second))
	scope := appquery.Scope{SiteID: f.SiteID, OrgID: f.OrgID, TZ: f.Loc, RetentionDays: 2}
	set, err := q.CreateFeatureSet(ctx, scope, "Set", []string{"saved"})
	if err != nil {
		t.Fatal(err)
	}
	reports := map[string]struct {
		read func(appquery.Filter) (string, error)
		want string
	}{
		"overview": {func(p appquery.Filter) (string, error) {
			r, err := q.Overview(ctx, scope, p)
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"issues": {func(p appquery.Filter) (string, error) {
			r, err := q.Issues(ctx, scope, appquery.IssueQuery{Filter: p})
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"issue": {func(p appquery.Filter) (string, error) {
			r, err := q.Issue(ctx, scope, f.Issues["I1"], p)
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"release": {func(p appquery.Filter) (string, error) {
			r, err := q.ReleaseDetail(ctx, scope, p, "1.10.0")
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"comparison": {func(p appquery.Filter) (string, error) {
			r, err := q.CompareReleases(ctx, scope, p, "1.9.0", "1.10.0")
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"active users": {func(p appquery.Filter) (string, error) {
			r, err := q.ActiveUsers(ctx, scope, p)
			return r.DataAvailableFrom, err
		}, "2026-11-14"},
		"engagement": {func(p appquery.Filter) (string, error) {
			r, err := q.Engagement(ctx, scope, p)
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"feature": {func(p appquery.Filter) (string, error) {
			r, err := q.FeatureAdoption(ctx, scope, p, set.ID)
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
		"performance": {func(p appquery.Filter) (string, error) {
			r, err := q.PerformanceOverview(ctx, scope, p)
			return r.DataAvailableFrom, err
		}, "2026-11-15"},
	}
	if _, err := f.Pool.Exec(ctx, `update sites set created_at = '2026-01-01 00:00+00' where id = $1`, f.SiteID); err != nil {
		t.Fatal(err)
	}
	for name, report := range reports {
		if got, err := report.read(appquery.Filter{From: d("2026-11-10"), To: d("2026-11-16")}); err != nil || got != report.want {
			t.Errorf("%s = %q, %v, want %q", name, got, err, report.want)
		}
		if got, err := report.read(appquery.Filter{From: d("2026-11-15"), To: d("2026-11-16")}); err != nil || got != "" {
			t.Errorf("%s for a period that is kept = %q, %v", name, got, err)
		}
	}
}

func TestTransactionSaysFromWhenItIsComplete(t *testing.T) {
	e := perfSetup(t)
	itemsFixture(e, t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `update sites set created_at = '2026-01-01 00:00+00' where id = 7`); err != nil {
		t.Fatal(err)
	}
	period := today()
	for from, want := range map[string]string{"2026-10-01": "2026-10-20", "2026-10-20": ""} {
		period.From = d(from)
		if got, err := e.q.Transaction(ctx, e.scope, period, "GET /items"); err != nil || got.DataAvailableFrom != want {
			t.Errorf("from %s = %q, %v, want %q", from, got.DataAvailableFrom, err, want)
		}
	}
}
