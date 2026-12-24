package alerts

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/approllup"
)

func fixtureDay(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAppStoreReadsCandidatesFromTheFixture(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	for _, day := range []string{"2026-11-14", "2026-11-15"} {
		if err := approllup.RecomputeDay(ctx, f.Pool, f.SiteID, fixtureDay(t, day)); err != nil {
			t.Fatal(err)
		}
	}
	store := NewAppStore(f.Pool)
	at := func(day, clock string) time.Time {
		v, err := time.Parse(time.RFC3339, day+"T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	site, err := store.Site(ctx, f.SiteID)
	if err != nil || site.Name != "App" || site.OrgSlug != "org" || site.SiteSlug == "" {
		t.Fatalf("Site() = %+v, %v", site, err)
	}

	issues, err := store.NewIssues(ctx, f.SiteID, 0, at("2026-11-14", "00:00:00"), Filters{}, 10)
	if err != nil || len(issues) != 2 {
		t.Fatalf("NewIssues() = %+v, %v", issues, err)
	}
	crashes, err := store.NewIssues(ctx, f.SiteID, 0, at("2026-11-14", "00:00:00"), Filters{Kinds: []string{"crash"}}, 10)
	if err != nil || len(crashes) != 1 || crashes[0].ID != f.Issues["I3"] || crashes[0].Release != "1.10.0" || crashes[0].Events != 1 {
		t.Fatalf("NewIssues(crash) = %+v, %v", crashes, err)
	}

	// An issue whose first event arrived days later is new when it arrives.
	old := func() bool {
		t.Helper()
		issues, err := store.NewIssues(ctx, f.SiteID, 0, at("2026-11-20", "00:00:00"), Filters{}, 10)
		if err != nil || len(issues) > 1 || len(issues) == 1 && issues[0].ID != f.Issues["I3"] {
			t.Fatalf("NewIssues(late) = %+v, %v", issues, err)
		}
		return len(issues) == 1
	}
	for day, want := range map[string]bool{"2026-11-19": false, "2026-11-20": true} {
		if _, err := f.Pool.Exec(ctx, `delete from app_issue_activity where kind='first_seen'`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Pool.Exec(ctx, `insert into app_issue_activity(site_id,issue_id,at,kind) values ($1,$2,$3,'first_seen'),($1,$4,$3,'assigned')`,
			f.SiteID, f.Issues["I3"], at(day, "10:00:00"), f.Issues["I1"]); err != nil {
			t.Fatal(err)
		}
		if got := old(); got != want {
			t.Errorf("an issue created on %s is new: %t, want %t", day, got, want)
		}
	}

	if _, err := f.Pool.Exec(ctx, `update app_issues set regressed_at=$2 where id=$1`, f.Issues["I1"], at("2026-11-15", "09:30:00")); err != nil {
		t.Fatal(err)
	}
	regressed, err := store.RegressedIssues(ctx, f.SiteID, at("2026-11-15", "00:00:00"), 10)
	if err != nil || len(regressed) != 1 || regressed[0].ID != f.Issues["I1"] || !regressed[0].RegressedAt.Equal(at("2026-11-15", "09:30:00")) {
		t.Fatalf("RegressedIssues() = %+v, %v", regressed, err)
	}

	// Last 24 h before 11-15 10:00 UTC: release 1.10.0 only, installs A B C, crashed A and C;
	// sessions c2 and b2 (their pings are inside), the crash sessions have no ping inside.
	release, err := store.LatestRelease(ctx, f.SiteID, at("2026-11-14", "10:00:00"), 3)
	if err != nil || release == nil || release.Release != "1.10.0" || release.Installs != 3 {
		t.Fatalf("LatestRelease() = %+v, %v", release, err)
	}
	if release.CrashFreeUsers == nil || math.Abs(*release.CrashFreeUsers-1.0/3) > 1e-9 || release.CrashFreeSessions == nil || *release.CrashFreeSessions != 1 {
		t.Fatalf("crash-free = %v %v", release.CrashFreeUsers, release.CrashFreeSessions)
	}
	if none, err := store.LatestRelease(ctx, f.SiteID, at("2026-11-14", "10:00:00"), 4); err != nil || none != nil {
		t.Fatalf("LatestRelease(min 4) = %+v, %v", none, err)
	}
	// The wider window sees 1.9.0 as well, and 1.10.0 is still the newest.
	wide, err := store.LatestRelease(ctx, f.SiteID, at("2026-11-13", "00:00:00"), 2)
	if err != nil || wide == nil || wide.Release != "1.10.0" {
		t.Fatalf("LatestRelease(wide) = %+v, %v", wide, err)
	}

	// I2 had 3+1 events in the 08:00 hour on 11-15; add history: 2 yesterday, 3 four days ago, 100 eight days ago (outside).
	for hour, events := range map[string]int{"2026-11-14T08:00:00Z": 2, "2026-11-11T08:00:00Z": 3, "2026-11-07T08:00:00Z": 100} {
		h, _ := time.Parse(time.RFC3339, hour)
		if _, err := f.Pool.Exec(ctx, `insert into app_issue_hourly(site_id,issue_id,hour,events) values ($1,$2,$3,$4)`, f.SiteID, f.Issues["I2"], h, events); err != nil {
			t.Fatal(err)
		}
	}
	hours, err := store.IssueHours(ctx, f.SiteID, at("2026-11-15", "08:00:00"), 4, 7)
	if err != nil || len(hours) != 1 {
		t.Fatalf("IssueHours() = %+v, %v", hours, err)
	}
	if h := hours[0]; h.ID != f.Issues["I2"] || h.Events != 4 || h.BaselineSum != 5 || h.Title == "" || h.Kind != "error" {
		t.Fatalf("IssueHours()[0] = %+v", h)
	}
}

func TestAppStoreDedupKeys(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	store := NewAppStore(f.Pool)
	var alertID int64
	var channelID int64
	if err := f.Pool.QueryRow(ctx, `insert into notification_channels(org_id,kind,name,config) values (1,'webhook','c','{}') returning id`).Scan(&channelID); err != nil {
		t.Fatal(err)
	}
	if err := f.Pool.QueryRow(ctx, `insert into alerts(site_id,kind,threshold,channel_ids) values ($1,'app_new_issue',1,$2) returning id`, f.SiteID, []int64{channelID}).Scan(&alertID); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	if err := store.RecordAppFired(ctx, alertID, "issue:1", now); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordAppFired(ctx, alertID, "issue:1", now.Add(time.Hour)); err != nil {
		t.Fatalf("recording twice must be idempotent: %v", err)
	}
	got, err := store.AppFired(ctx, alertID, []string{"issue:1", "issue:2"})
	if err != nil || len(got) != 1 || !got["issue:1"].Equal(now.Add(time.Hour)) {
		t.Fatalf("AppFired() = %v, %v", got, err)
	}
	if err := store.ForgetAppFired(ctx, alertID, "issue:1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.AppFired(ctx, alertID, []string{"issue:1"}); len(got) != 0 {
		t.Fatalf("after forget = %v", got)
	}
}

// Older versions stored long names cut to 64 bytes, so after the update the full
// name of an old build is new. It must not count as the latest release.
func TestLatestReleaseWithLongNamesAfterTheUpdate(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	name := func(n int) string {
		return fmt.Sprintf("com.example.a-rather-long-application-name-for-the-shop@build-%d-of-the-main-branch-7f3a", n)
	}
	if _, err := f.Pool.Exec(ctx, `delete from app_events`); err != nil {
		t.Fatal(err)
	}
	for i, e := range []struct{ release, at string }{
		{name(1)[:64], "2026-11-01T10:00:00Z"}, {name(2)[:64], "2026-11-05T10:00:00Z"},
		{name(2), "2026-11-15T08:00:00Z"}, {name(1), "2026-11-15T09:00:00Z"},
	} {
		if _, err := f.Pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release,install_hash) values ($1,$2,$2,$3,'session',$4,$5)`,
			f.SiteID, e.at, fmt.Sprint("long", i), e.release, []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	release, err := NewAppStore(f.Pool).LatestRelease(ctx, f.SiteID, time.Date(2026, 11, 15, 7, 59, 0, 0, time.UTC), 1)
	if err != nil || release == nil {
		t.Fatalf("LatestRelease = %+v, %v", release, err)
	}
	if release.Release != name(2) {
		t.Fatalf("latest release = %q", release.Release)
	}
}

// Several builds can have one cut name. An alert must watch the newest one, also
// when its name comes first in the alphabet.
func TestLatestReleaseOfBuildsWithOneCutName(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	if _, err := f.Pool.Exec(ctx, `delete from app_events`); err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("a", 64)
	n := 0
	add := func(release, at string, installs int) {
		t.Helper()
		for i := range installs {
			n++
			if _, err := f.Pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release,install_hash) values ($1,$2,$2,$3,'session',$4,$5)`,
				f.SiteID, at, fmt.Sprint("cut", n), release, []byte{byte(n), byte(i)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	add(name, "2026-11-01T10:00:00Z", 1)
	add(name+"-build-9", "2026-11-12T10:00:00Z", 5)
	add(name+"-build-10", "2026-11-14T10:00:00Z", 5)
	release, err := NewAppStore(f.Pool).LatestRelease(ctx, f.SiteID, time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), 5)
	if err != nil || release == nil || release.Release != name+"-build-10" {
		t.Fatalf("LatestRelease = %+v, %v", release, err)
	}
}
