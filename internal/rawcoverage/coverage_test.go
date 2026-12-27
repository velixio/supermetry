package rawcoverage_test

import (
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/approllup"
	"supermetry/internal/db"
	"supermetry/internal/rawcoverage"
)

func TestSeedAfterUnrecordedExpiry(t *testing.T) {
	f := appfixture.New(t)
	ctx := t.Context()
	d := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	event := appfixture.Event{ID: "old", At: d, Issue: "I1", Kind: "crash", Occ: 5}
	f.Insert(t, event)
	roll := func() {
		t.Helper()
		if err := approllup.RecomputeDay(ctx, f.Pool, f.SiteID, d); err != nil {
			t.Fatal(err)
		}
		var events int
		if err := f.Pool.QueryRow(ctx, "select events from app_issue_daily where day = $1", d).Scan(&events); err != nil || events != 5 {
			t.Fatalf("events %d, want 5: %v", events, err)
		}
	}
	roll()
	if _, err := f.Pool.Exec(ctx, "drop table app_events_202610"); err != nil {
		t.Fatal(err)
	}
	check := func(want time.Time) {
		t.Helper()
		if err := rawcoverage.Seed(ctx, f.Pool); err != nil {
			t.Fatal(err)
		}
		var mark int64
		if err := f.Pool.QueryRow(ctx, "select (settings->>'raw_expired_app_events')::bigint from instance_settings where id").Scan(&mark); err != nil || mark != want.Unix() {
			t.Fatalf("mark %v, want %v: %v", time.Unix(mark, 0), want, err)
		}
	}
	if err := db.EnsureAppEventPartitions(ctx, f.Pool, d, d.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	november := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(-25 * time.Hour)
	check(november)
	// An app can have releases and no issue.
	if _, err := f.Pool.Exec(ctx, `create table kept as select * from app_issue_daily;
		delete from app_issue_daily; update instance_settings set settings='{}'`); err != nil {
		t.Fatal(err)
	}
	check(november)
	if _, err := f.Pool.Exec(ctx, "insert into app_issue_daily select * from kept"); err != nil {
		t.Fatal(err)
	}
	event.ID, event.Occ = "late", 1
	f.Insert(t, event)
	roll()
	if _, err := f.Pool.Exec(ctx, "truncate app_events"); err != nil {
		t.Fatal(err)
	}
	check(november)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if _, err := f.Pool.Exec(ctx, "update app_issue_daily set day = $1", today.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	check(today.AddDate(0, 0, -2)) // The totals of the last days can still change.
}

// An SDK can send only summaries of sessions. They are in app_events, so an empty
// app_sessions does not say that something expired.
func TestSeedWithSessionSummariesOnly(t *testing.T) {
	f := appfixture.New(t)
	if _, err := f.Pool.Exec(t.Context(), `insert into app_session_daily (site_id, day, release, environment, platform, sessions) values ($1, current_date, '1.0', 'production', 'ios', 5)`, f.SiteID); err != nil {
		t.Fatal(err)
	}
	if err := rawcoverage.Seed(t.Context(), f.Pool); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := f.Pool.QueryRow(t.Context(), "select settings ? 'raw_expired_app_sessions' from instance_settings where id").Scan(&marked); err != nil || marked {
		t.Fatalf("marked %v, error %v", marked, err)
	}
}
