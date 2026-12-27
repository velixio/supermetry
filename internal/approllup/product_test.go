package approllup_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/approllup"
	"supermetry/internal/db"
	"supermetry/internal/rawcoverage"
)

const activeDay = `select day, visitor_id, release, platform, country, device, events, screens, sessions, engagement_ms from app_active_day order by 1,2`

func recomputeDays(t *testing.T, p *appfixture.Product, days ...string) {
	t.Helper()
	for _, d := range days {
		if err := approllup.RecomputeDay(context.Background(), p.Pool, p.SiteID, day(d)); err != nil {
			t.Fatal(err)
		}
	}
}

func countByDay(t *testing.T, p *appfixture.Product) map[string]int {
	t.Helper()
	rows, err := p.Pool.Query(context.Background(), `select day::text, count(*) from app_active_day group by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var d string
		var n int
		if err := rows.Scan(&d, &n); err != nil {
			t.Fatal(err)
		}
		out[d] = n
	}
	return out
}

func TestRollupActiveDayHandComputed(t *testing.T) {
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true)
	recomputeDays(t, p, "2026-10-06", "2026-10-07", "2026-10-08", "2026-10-09")

	want := map[string]int{"2026-10-06": 3, "2026-10-07": 2, "2026-10-08": 2, "2026-10-09": 1}
	if got := countByDay(t, p); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows per day = %v, want %v", got, want)
	}
	// A on 10-08 reports release 1.1.0 on ios.
	var release, platform, country string
	var events, screens, sessions int
	if err := p.Pool.QueryRow(context.Background(), `select release, platform, country, events, screens, sessions
from app_active_day where day = '2026-10-08' and visitor_id = $1`, p.Visitor("A")).Scan(&release, &platform, &country, &events, &screens, &sessions); err != nil {
		t.Fatal(err)
	}
	if release != "1.1.0" || platform != "ios" || country != "DE" || events != 0 || screens != 1 || sessions != 1 {
		t.Fatalf("A on 10-08 = %q %q %q ev=%d sc=%d se=%d", release, platform, country, events, screens, sessions)
	}
	// C on 10-07: 2 screens and 1 custom event in one session.
	if err := p.Pool.QueryRow(context.Background(), `select release, platform, events, screens, sessions
from app_active_day where day = '2026-10-07' and visitor_id = $1`, p.Visitor("C")).Scan(&release, &platform, &events, &screens, &sessions); err != nil {
		t.Fatal(err)
	}
	if release != "1.0.0" || platform != "android" || events != 1 || screens != 2 || sessions != 1 {
		t.Fatalf("C on 10-07 = %q %q ev=%d sc=%d se=%d", release, platform, events, screens, sessions)
	}
}

func TestRollupActiveDayTZ(t *testing.T) {
	p := appfixture.NewProduct(t, "Asia/Kathmandu")
	p.Add(t,
		// 18:20Z is 00:05 local on 10-07; 18:10Z is 23:55 local on 10-06.
		appfixture.ProductHit{Install: "A", At: time.Date(2026, 10, 6, 18, 20, 0, 0, time.UTC), Screen: "/home", Platform: "ios"},
		appfixture.ProductHit{Install: "B", At: time.Date(2026, 10, 6, 18, 10, 0, 0, time.UTC), Screen: "/home", Platform: "ios"},
	)
	recomputeDays(t, p, "2026-10-06", "2026-10-07")
	rows, err := p.Pool.Query(context.Background(), `select day::text, visitor_id from app_active_day order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int64{}
	for rows.Next() {
		var d string
		var v int64
		if err := rows.Scan(&d, &v); err != nil {
			t.Fatal(err)
		}
		got[d] = v
	}
	want := map[string]int64{"2026-10-06": p.Visitor("B"), "2026-10-07": p.Visitor("A")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("days = %v, want %v", got, want)
	}
}

func TestRollupActiveDayIdempotent(t *testing.T) {
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true)
	days := []string{"2026-10-06", "2026-10-07", "2026-10-08", "2026-10-09"}
	recomputeDays(t, p, days...)
	first := dumpProduct(t, p)
	recomputeDays(t, p, days...)
	recomputeDays(t, p, days...)
	if second := dumpProduct(t, p); !reflect.DeepEqual(first, second) || len(first) != 8 {
		t.Fatalf("rows changed after recompute\nfirst  %q\nsecond %q", first, second)
	}
}

func dumpProduct(t *testing.T, p *appfixture.Product) []string {
	t.Helper()
	rows, err := p.Pool.Query(context.Background(), activeDay)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(vals...))
	}
	return out
}

// Review Focus 1: a hit that arrives days late reopens its closed day.
func TestRollupLateHitRecomputed(t *testing.T) {
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, false)
	recomputeDays(t, p, "2026-10-06")
	if got := countByDay(t, p)["2026-10-06"]; got != 2 {
		t.Fatalf("before the late hit 10-06 has %d rows, want 2", got)
	}
	p.Add(t, appfixture.ProductHit{Install: "D", At: time.Date(2026, 10, 6, 18, 0, 0, 0, time.UTC), Screen: "/home", Platform: "android", Country: "US"})
	recomputeDays(t, p, "2026-10-06")
	if got := countByDay(t, p)["2026-10-06"]; got != 3 {
		t.Fatalf("after the late hit 10-06 has %d rows, want 3", got)
	}
}

// A day in a month nobody pre-created a partition for still rolls up.
func TestRollupCreatesTheMonthPartition(t *testing.T) {
	p := appfixture.NewProduct(t, "UTC")
	if _, err := p.Pool.Exec(context.Background(), `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id)
values (7,90,'2026-09-26','2026-09-26 10:00+00',5,5,0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(context.Background(), `drop table app_active_day_202609`); err != nil {
		t.Fatal(err)
	}
	recomputeDays(t, p, "2026-09-26")
	if got := countByDay(t, p)["2026-09-26"]; got != 1 {
		t.Fatalf("rows = %d, want 1", got)
	}
}

// A project that sends only product events has nothing in app_events.
func TestRecomputeAllRebuildsProductDays(t *testing.T) {
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true)
	days, err := approllup.RecomputeAll(context.Background(), p.Pool, p.Now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"2026-10-06": 3, "2026-10-07": 2, "2026-10-08": 2, "2026-10-09": 1}
	if got := countByDay(t, p); days != 4 || !reflect.DeepEqual(got, want) {
		t.Fatalf("%d days, rows per day = %v, want 4 days, %v", days, got, want)
	}
}

// Events keep the retention they were stored with. After a project went from 365
// days to 7 and back, the first day can be incomplete and later days be missing.
func TestRecomputeAllKeepsStoredActiveInstallsOfOldDays(t *testing.T) {
	ctx := context.Background()
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true)
	p.Add(t, appfixture.ProductHit{Install: "A", At: time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC), Screen: "/home", Platform: "ios"})
	for d, installs := range map[string]int{
		"2026-10-06": 5,                  // events of 3 installs are left
		"2026-10-10": 2, "2026-10-13": 2, // no events are left
		"2026-10-14": 2, // recent, without events
		"2026-10-15": 4, // recent, with events of one install
	} {
		if _, err := p.Pool.Exec(ctx, `insert into app_active_day (site_id, day, visitor_id, events, screens, sessions, engagement_ms)
select 7, $1::date, 9000 + n, 0, 1, 1, 0 from generate_series(1, $2::int) n`, day(d), installs); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]int{
		"2026-10-06": 8,                  // kept, and the 3 with events added
		"2026-10-10": 2, "2026-10-13": 2, // kept
		"2026-10-07": 2, "2026-10-08": 2, "2026-10-09": 1, // had none
		"2026-10-15": 1, // replaced, and nothing for 10-14
	}
	for run := range 2 {
		days, err := approllup.RecomputeAll(ctx, p.Pool, time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		if got := countByDay(t, p); days != 15 || !reflect.DeepEqual(got, want) {
			t.Fatalf("run %d: %d days, rows per day = %v, want 15 days, %v", run+1, days, got, want)
		}
	}
}

// Product events can reach further back than app events.
func TestRecomputeAllKeepsReleasesBeforeTheFirstAppEvent(t *testing.T) {
	ctx := context.Background()
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true)
	if err := db.EnsureAppEventPartitions(ctx, p.Pool, day("2026-10-01"), day("2026-11-01")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, `insert into app_events (site_id, ts, received_at, event_id, kind, release, platform)
values (7, $1, $1, 'e1', 'error', '1.0.0', 'ios')`, day("2026-10-08").Add(12*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, `insert into app_release_daily (site_id, day, release, platform, events) values (7, '2026-10-07', '1.0.0', 'ios', 1)`); err != nil {
		t.Fatal(err)
	}
	days, err := approllup.RecomputeAll(ctx, p.Pool, p.Now)
	if err != nil {
		t.Fatal(err)
	}
	var releases, installs int
	if err := p.Pool.QueryRow(ctx, `select (select count(*) from app_release_daily where day in ('2026-10-07', '2026-10-08')), (select count(*) from app_active_day)`).Scan(&releases, &installs); err != nil {
		t.Fatal(err)
	}
	if days != 4 || releases != 2 || installs != 8 {
		t.Fatalf("%d days, %d release rows, %d active installs, want 4, 2, 8", days, releases, installs)
	}
}

// The job reaches as far back as reports may be late, which can be further than
// the raw data of a project with a short retention.
func TestRecomputeRecentKeepsStoredActiveInstallsOfOldDays(t *testing.T) {
	ctx := context.Background()
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true) // events of 3, 2, 2 and 1 installs from 10-06 to 10-09
	for _, d := range []string{"2026-10-04", "2026-10-06", "2026-10-07", "2026-10-08"} {
		if _, err := p.Pool.Exec(ctx, `insert into app_active_day (site_id, day, visitor_id, events, screens, sessions, engagement_ms)
select 7, $1::date, 9000 + n, 0, 1, 1, 0 from generate_series(1, 5) n`, day(d)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	if _, err := approllup.RecomputeRecent(ctx, p.Pool, []approllup.Target{{SiteID: p.SiteID, LookbackDays: 10}}, now); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"2026-10-04": 5, "2026-10-06": 8, "2026-10-07": 7, // seven days back and more: kept and added to
		"2026-10-08": 2, "2026-10-09": 1, // recent: replaced
	}
	if got := countByDay(t, p); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows per day = %v, want %v", got, want)
	}
	// An old day without counts gets them.
	if _, err := p.Pool.Exec(ctx, `delete from app_active_day where day = '2026-10-06'`); err != nil {
		t.Fatal(err)
	}
	if _, err := approllup.RecomputeRecent(ctx, p.Pool, []approllup.Target{{SiteID: p.SiteID, LookbackDays: 10}}, now); err != nil {
		t.Fatal(err)
	}
	want["2026-10-06"] = 3
	if got := countByDay(t, p); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows per day = %v, want %v", got, want)
	}
}

// The report age can be up to 30 days: every late report of an old day counts.
func TestRollupsAddLateReportsToOldDays(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	runs := map[string]func(p *appfixture.Product) error{
		"job": func(p *appfixture.Product) error {
			_, err := approllup.RecomputeRecent(ctx, p.Pool, []approllup.Target{{SiteID: p.SiteID, LookbackDays: 30}}, now)
			return err
		},
		"command": func(p *appfixture.Product) error {
			_, err := approllup.RecomputeAll(ctx, p.Pool, now)
			return err
		},
	}
	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			p := appfixture.NewProduct(t, "UTC")
			recompute := func(want int) []string {
				t.Helper()
				if err := run(p); err != nil {
					t.Fatal(err)
				}
				if got := countByDay(t, p)["2026-10-06"]; got != want {
					t.Fatalf("10-06 has %d active installs, want %d", got, want)
				}
				return dumpProduct(t, p)
			}
			at := func(hour int) time.Time { return time.Date(2026, 10, 6, hour, 0, 0, 0, time.UTC) }
			hit := func(install string, hour int) appfixture.ProductHit {
				return appfixture.ProductHit{Install: install, At: at(hour), Screen: "/home", Platform: "ios", Country: "DE", Release: "1.0.0", EngagementMS: 100}
			}
			p.Add(t, hit("A", 8))
			recompute(1)
			p.Add(t, hit("B", 8), hit("B", 14), hit("C", 8), hit("D", 14))
			first := recompute(4)
			if second := recompute(4); !reflect.DeepEqual(first, second) {
				t.Fatalf("a second run changed the rows\nfirst  %q\nsecond %q", first, second)
			}

			// A stored install with more events than before is raised, and its
			// last release follows.
			late := hit("A", 16)
			late.Release, late.Country = "1.1.0", ""
			purchase := late
			purchase.Screen, purchase.Event = "", "purchase"
			p.Add(t, late, purchase)
			raised := recompute(4)
			var release, country string
			var events, screens, sessions, engagement int
			if err := p.Pool.QueryRow(ctx, `select release, country, events, screens, sessions, engagement_ms
from app_active_day where day = '2026-10-06' and visitor_id = $1`, p.Visitor("A")).Scan(&release, &country, &events, &screens, &sessions, &engagement); err != nil {
				t.Fatal(err)
			}
			if release != "1.1.0" || country != "DE" || events != 1 || screens != 2 || sessions != 1 || engagement != 300 {
				t.Fatalf("A = %q %q ev=%d sc=%d se=%d ms=%d, want 1.1.0 DE 1 2 1 300", release, country, events, screens, sessions, engagement)
			}

			// Half of the raw data is gone: all of C, and part of A and B.
			if tag, err := p.Pool.Exec(ctx, `delete from events where site_id = $1 and ts < $2`, p.SiteID, at(12)); err != nil || tag.RowsAffected() != 3 {
				t.Fatalf("deleted %d events, %v; want 3", tag.RowsAffected(), err)
			}
			if got := recompute(4); !reflect.DeepEqual(got, raised) {
				t.Fatalf("expired raw data changed the rows\nbefore %q\nafter  %q", raised, got)
			}
			// Another late report still counts.
			p.Add(t, hit("E", 20))
			recompute(5)
		})
	}
}

func TestRecomputeDayKeepsInstallsAfterPartitionDrop(t *testing.T) {
	p := appfixture.NewProduct(t, "UTC")
	p.AddDataset(t, true)
	recomputeDays(t, p, "2026-10-06")
	if _, err := p.Pool.Exec(t.Context(), "drop table events_r90_20261006"); err != nil {
		t.Fatal(err)
	}
	// A local day just before the oldest UTC day is within the zone margin.
	if err := rawcoverage.Seed(t.Context(), p.Pool); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := p.Pool.QueryRow(t.Context(), "select settings ? 'raw_expired_events' from instance_settings where id").Scan(&marked); err != nil || marked {
		t.Fatalf("unexpected events mark %v: %v", marked, err)
	}
	if _, err := p.Pool.Exec(t.Context(), "drop table events_r90_20261007"); err != nil {
		t.Fatal(err)
	}
	if err := rawcoverage.Seed(t.Context(), p.Pool); err != nil {
		t.Fatal(err)
	}
	var mark int64
	if err := p.Pool.QueryRow(t.Context(), "select (settings->>'raw_expired_events')::bigint from instance_settings where id").Scan(&mark); err != nil || mark != day("2026-10-08").Unix() {
		t.Fatalf("events mark %v, want October 8: %v", time.Unix(mark, 0), err)
	}
	recomputeDays(t, p, "2026-10-06")
	if n := countByDay(t, p)["2026-10-06"]; n != 3 {
		t.Fatalf("got %d active installs, want 3", n)
	}
}
