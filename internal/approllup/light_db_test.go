package approllup_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/appingest"
	"supermetry/internal/appquery"
	"supermetry/internal/approllup"
	"supermetry/internal/sites"
)

type lightRegistry struct {
	sites.Registry
	site sites.Site
}

func (r lightRegistry) Site(id int32) (sites.Site, bool) { return r.site, r.site.ID == id }

func lightApp(f *appfixture.Fixture) lightRegistry {
	return lightRegistry{site: sites.Site{ID: f.SiteID, Kind: sites.KindApp, TZ: f.Loc, App: &sites.AppConfig{}}}
}

func TestLightStoredErrorReachesBothCharts(t *testing.T) {
	f := appfixture.New(t)
	registry := lightApp(f)
	today := day("2026-11-16")
	now := func() time.Time { return today.Add(10 * time.Hour) }
	light := approllup.NewLight(f.Pool, registry, now)
	in := appingest.NewIntake(appingest.Config{})
	w := appingest.NewWriter(f.Pool, in, appingest.WriterConfig{Stored: light.Stored})
	event := appingest.Event{ID: "first", TS: now(), Kind: "error", Level: "error", Occurrences: 1, Fingerprint: "new", ErrorType: "RuntimeError", Frames: "a.go:1 f", Platform: "linux", Release: "2.0"}
	if out := in.Accept(registry.site, "app", now(), event); out.Reason != "" {
		t.Fatal(out)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	q := appquery.New(f.Pool, now)
	scope := appquery.Scope{SiteID: f.SiteID, TZ: f.Loc, RetentionDays: 90}
	filter := appquery.Filter{From: today, To: today}
	check := func(want int64) {
		t.Helper()
		ov, err := q.Overview(t.Context(), scope, filter)
		if err != nil {
			t.Fatal(err)
		}
		if len(ov.Series) != 1 || ov.Series[0].Events != want {
			t.Fatalf("overview: %+v, want %d", ov.Series, want)
		}
		list, err := q.Issues(t.Context(), scope, appquery.IssueQuery{Filter: filter})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Issues) != 1 || list.Issues[0].Events != 1 || !slices.Equal(list.Issues[0].Sparkline, []int64{1}) {
			t.Fatalf("issues: %+v, want sparkline [1]", list.Issues)
		}
		var rolled int64
		if err := f.Pool.QueryRow(t.Context(), `select coalesce(sum(events), 0) from app_issue_daily where site_id = $1 and issue_id = $2 and day = $3`, f.SiteID, list.Issues[0].ID, today).Scan(&rolled); err != nil {
			t.Fatal(err)
		}
		if rolled != want {
			t.Fatalf("daily total = %d, want %d", rolled, want)
		}
	}
	check(0)
	light.Refresh(t.Context())
	check(1)
}

func TestLightCrossesKathmanduMidnight(t *testing.T) {
	f := appfixture.New(t)
	now := time.Date(2026, 11, 14, 18, 14, 0, 0, time.UTC)
	light := approllup.NewLight(f.Pool, lightApp(f), func() time.Time { return now })
	light.Stored(f.SiteID)
	light.Refresh(t.Context())
	check := func(want ...string) {
		t.Helper()
		got := dump(t, f, "select to_char(day,'YYYY-MM-DD'), sum(events)::bigint from app_issue_daily group by day")
		if !slices.Equal(got, want) {
			t.Fatalf("daily totals %v, want %v", got, want)
		}
	}
	check("2026-11-14 4")
	f.Insert(t, appfixture.Event{ID: "late", At: now, Kind: "error", Issue: "I1"})
	now = now.Add(2 * time.Minute)
	f.Insert(t, appfixture.Event{ID: "next", At: now, Kind: "error", Issue: "I1"})
	light.Stored(f.SiteID)
	light.Refresh(t.Context())
	check("2026-11-14 4", "2026-11-15 6")
}
