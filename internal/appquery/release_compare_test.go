package appquery_test

import (
	"context"
	"testing"

	"supermetry/internal/appfixture"
	"supermetry/internal/appquery"
)

func TestCompareReleases(t *testing.T) {
	f := appfixture.New(t)
	seedDaily(t, f, "2026-11-14", "1.9.0", 1000, 20, 0, 0, 0)
	seedDaily(t, f, "2026-11-14", "1.10.0", 1000, 50, 0, 0, 0)
	q, scope := detailQuerier(f)
	fl := appquery.Filter{From: d("2026-11-14"), To: d("2026-11-14")}
	got, err := q.CompareReleases(context.Background(), scope, fl, "1.9.0", "1.10.0")
	if err != nil {
		t.Fatal(err)
	}
	near(t, "a", got.A.Health.CrashFreeSessions, 0.98)
	near(t, "b", got.B.Health.CrashFreeSessions, 0.95)
	near(t, "delta", got.Delta.CrashFreeSessions, -0.03)
	// I3 (e7) is seen only in 1.10.0; I2 is seen in both.
	if len(got.OnlyInB) != 1 || got.OnlyInB[0].ID != f.Issues["I3"] {
		t.Fatalf("only in b = %+v", got.OnlyInB)
	}
	if _, err := q.CompareReleases(context.Background(), scope, fl, "1.9.0", "7.7.7"); err == nil {
		t.Fatal("unknown release must fail")
	}
}

func TestFindRegressionRelease(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	for _, r := range []struct {
		rel               string
		sessions, crashed int
	}{{"2.0", 1000, 10}, {"2.1", 1000, 15}, {"2.2", 1000, 50}, {"2.3", 99, 50}} {
		seedDaily(t, f, "2026-11-14", r.rel, r.sessions, r.crashed, 0, 0, 0)
		// One ping so the release is listed.
		f.Insert(t, appfixture.Event{ID: "reg" + r.rel, Kind: "session", Release: r.rel, Platform: "linux", Session: "reg" + r.rel, Install: "A", At: f.Now.AddDate(0, 0, -1)})
	}
	q, scope := detailQuerier(f)
	fl := appquery.Filter{From: d("2026-11-14"), To: d("2026-11-14")}
	hit, err := q.FindRegressionRelease(ctx, scope, fl, 0)
	if err != nil {
		t.Fatal(err)
	}
	if hit == nil || hit.Release != "2.2" || hit.Previous != "2.1" {
		t.Fatalf("hit = %+v", hit)
	}
	near(t, "cfs", &hit.CrashFreeSessions, 0.95)
	near(t, "prev", &hit.PreviousCrashFreeSessions, 0.985)
	if hit.NewIssues == nil {
		t.Fatal("new issues must be a list")
	}
	// A bigger threshold ignores the 0.035 drop.
	if hit, err = q.FindRegressionRelease(ctx, scope, fl, 0.05); err != nil || hit != nil {
		t.Fatalf("hit = %+v err %v", hit, err)
	}
}

func TestCompareReleasesFiltersBothSides(t *testing.T) {
	f := appfixture.New(t)
	q, scope := detailQuerier(f)
	for _, tc := range []struct{ env, platform string }{
		{"beta", ""}, {"", "macos"}, {"beta", "linux"},
	} {
		fl := appquery.Filter{From: d("2026-11-14"), To: d("2026-11-15"), Environment: tc.env, Platform: tc.platform}
		got, err := q.CompareReleases(t.Context(), scope, fl, "1.9.0", "1.10.0")
		if err != nil {
			t.Fatal(err)
		}
		// I2 occurs in A on production/linux, and in B on beta/linux and production/macos.
		var events int64
		for _, issue := range got.OnlyInB {
			if issue.ID == f.Issues["I2"] {
				events = issue.Events
			}
		}
		want, newB := int64(3), int64(0)
		if tc.platform == "macos" {
			want, newB = 1, 1
		}
		if events != want || got.A.Health.NewIssues != 0 || len(got.A.NewIssues) != 0 || got.B.Health.NewIssues != newB || int64(len(got.B.NewIssues)) != newB || got.Delta.NewIssues != newB || got.B.Health.RegressedIssues != 0 || len(got.B.RegressedIssues) != 0 {
			t.Errorf("%+v: comparison = %+v", tc, got)
		}
	}
}

func TestCompareReleasesCountsBeforeLimitingFilteredIssues(t *testing.T) {
	f := appfixture.New(t)
	q, scope := detailQuerier(f)
	_, err := f.Pool.Exec(t.Context(), `
with added as (
 insert into app_issues(site_id,fingerprint,kind,title,first_seen,last_seen,first_release,last_release,event_count)
 select $1,'added-'||g,'error','added',$2,$2,'1.10.0','1.10.0',1 from generate_series(1,51) g
 returning id, fingerprint
)
insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,fingerprint,release,environment,platform)
select $1,$2,$2,fingerprint,id,'error',fingerprint,'1.10.0','production','linux' from added`, f.SiteID, f.Now)
	if err != nil {
		t.Fatal(err)
	}
	fl := appquery.Filter{From: d("2026-11-14"), To: d("2026-11-15"), Environment: "production", Platform: "linux"}
	got, err := q.CompareReleases(t.Context(), scope, fl, "1.9.0", "1.10.0")
	if err != nil {
		t.Fatal(err)
	}
	if got.A.Health.NewIssues != 2 || got.B.Health.NewIssues != 51 || len(got.B.NewIssues) != 50 || got.Delta.NewIssues != 49 || len(got.OnlyInB) != 50 {
		t.Errorf("new A=%d B=%d, B list=%d, delta=%d, only B=%d", got.A.Health.NewIssues, got.B.Health.NewIssues, len(got.B.NewIssues), got.Delta.NewIssues, len(got.OnlyInB))
	}
	if got.B.Health.RegressedIssues != 1 || len(got.B.RegressedIssues) != 1 || got.B.RegressedIssues[0].ID != f.Issues["I1"] {
		t.Errorf("regressions = %+v", got.B.RegressedIssues)
	}
}
