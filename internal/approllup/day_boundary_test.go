package approllup_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/approllup"
	"supermetry/internal/db"
)

// In Santiago the clock goes from 23:59 on 5 September 2026 to 01:00 on the 6th.
func TestDayWithoutMidnight(t *testing.T) {
	f := appfixture.New(t)
	ctx := context.Background()
	if _, err := f.Pool.Exec(ctx, `delete from app_events`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Pool.Exec(ctx, `update sites set timezone='America/Santiago' where id=$1`, f.SiteID); err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) time.Time { return time.Date(2026, 9, 6, h, m, 0, 0, time.UTC) }
	if err := db.EnsureAppEventPartitions(ctx, f.Pool, at(0, 0), at(0, 0).AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	f.Insert(t, appfixture.Event{ID: "last", Kind: "crash", Level: "fatal", Release: "last", Platform: "web", At: at(3, 30), Install: "A", Issue: "I1"})
	f.Insert(t, appfixture.Event{ID: "first", Kind: "crash", Level: "fatal", Release: "first", Platform: "web", At: at(4, 30), Install: "A", Issue: "I1"})
	for _, d := range []string{"2026-09-05", "2026-09-06", "2026-09-07"} {
		if err := approllup.RecomputeDay(ctx, f.Pool, f.SiteID, day(d)); err != nil {
			t.Fatal(err)
		}
	}
	got := dump(t, f, `select to_char(day,'YYYY-MM-DD'), release, events from app_release_daily`)
	if want := []string{"2026-09-05 last 1", "2026-09-06 first 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("stored totals: %q, want %q", got, want)
	}
}

// An older server has stored the last hour of 5 September with the 6th. A new server takes over
// some days later, and runs every day from then on. That hour is counted once all the time: on
// the 6th, or on the 5th. The same holds for days that only new servers have stored.
func TestTheHourThatAnOlderServerStoredWithTheNextDayIsCountedOnce(t *testing.T) {
	p := appfixture.NewProduct(t, "America/Santiago")
	ctx := t.Context()
	if err := db.EnsurePartitions(ctx, p.Pool, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureAppEventPartitions(ctx, p.Pool, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	noon := time.Date(2026, 9, 6, 15, 0, 0, 0, time.UTC)
	for install, at := range map[string]time.Time{"day before": noon.AddDate(0, 0, -1), "last hour": time.Date(2026, 9, 6, 3, 30, 0, 0, time.UTC), "day after": noon} {
		p.Add(t, appfixture.ProductHit{Install: install, At: at, Screen: "/", Release: install, Platform: "ios"})
		if _, err := p.Pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release) values($1,$2,$2,$3,'error',$3)`, p.SiteID, at, install); err != nil {
			t.Fatal(err)
		}
	}
	count := func(day, release string) (installs, events int) {
		t.Helper()
		if err := p.Pool.QueryRow(ctx, `select (select count(*) from app_active_day where day=$1::date and release=$2), (select coalesce(sum(events),0) from app_release_daily where day=$1::date and release=$2)`, day, release).Scan(&installs, &events); err != nil {
			t.Fatal(err)
		}
		return installs, events
	}
	for _, lookback := range []int{1, 2, 7, 10} {
		for _, older := range []bool{true, false} {
			for _, takesOver := range []int{0, 1, 6, 7, 9} { // days after the 6th
				if _, err := p.Pool.Exec(ctx, `truncate app_active_day, app_release_daily`); err != nil {
					t.Fatal(err)
				}
				run := func(day int) {
					t.Helper()
					if _, err := approllup.RecomputeRecent(ctx, p.Pool, []approllup.Target{{SiteID: p.SiteID, LookbackDays: lookback}}, noon.AddDate(0, 0, day)); err != nil {
						t.Fatal(err)
					}
				}
				if older {
					for day, releases := range map[string][]string{"2026-09-05": {"day before"}, "2026-09-06": {"last hour", "day after"}} {
						for _, release := range releases {
							if _, err := p.Pool.Exec(ctx, `insert into app_active_day(site_id,day,visitor_id,release,platform,country,os_id,device,events,screens,sessions,engagement_ms) values($1,$2,$3,$4,'ios','',0,0,0,1,1,0)`, p.SiteID, day, p.Visitor(release), release); err != nil {
								t.Fatal(err)
							}
							if _, err := p.Pool.Exec(ctx, `insert into app_release_daily(site_id,day,release,platform,events,crashes,installs,crashed_installs,sessions,crashed_sessions) values($1,$2,$3,'',1,0,0,0,0,0)`, p.SiteID, day, release); err != nil {
								t.Fatal(err)
							}
						}
					}
				} else {
					run(0)
				}
				for day := takesOver; day <= min(takesOver+2, 11); day++ {
					run(day)
					installs5, events5 := count("2026-09-05", "last hour")
					installs6, events6 := count("2026-09-06", "last hour")
					if installs5+installs6 != 1 || events5+events6 != 1 || !older && installs5+events5 != 2 {
						t.Fatalf("lookback %d, older server %v, new one from day %d, on day %d: installs %d and %d, events %d and %d", lookback, older, takesOver, day, installs5, installs6, events5, events6)
					}
					for day, release := range map[string]string{"2026-09-05": "day before", "2026-09-06": "day after"} {
						if installs, events := count(day, release); installs != 1 || events != 1 {
							t.Fatalf("lookback %d, day %s: %d installs, %d events", lookback, day, installs, events)
						}
					}
				}
			}
		}
	}
	// The command that counts all days again keeps to the same rule.
	if _, err := approllup.RecomputeAll(ctx, p.Pool, noon.AddDate(0, 0, 14)); err != nil {
		t.Fatal(err)
	}
	installs5, events5 := count("2026-09-05", "last hour")
	installs6, events6 := count("2026-09-06", "last hour")
	if installs5+installs6 != 1 || events5+events6 != 1 {
		t.Errorf("after all days again: installs %d and %d, events %d and %d", installs5, installs6, events5, events6)
	}
}

// The day after is over when it is counted for the last time, with the oldest day of the lookback.
// What arrived since its last run must still be counted.
func TestTheDayWithoutMidnightIsCountedAgainAfterItIsOver(t *testing.T) {
	p := appfixture.NewProduct(t, "America/Santiago")
	ctx := t.Context()
	if err := db.EnsurePartitions(ctx, p.Pool, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureAppEventPartitions(ctx, p.Pool, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	add := func(id string, at time.Time) {
		t.Helper()
		p.Add(t, appfixture.ProductHit{Install: id, At: at, Screen: "/", Release: "1", Platform: "ios"})
		if _, err := p.Pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release) values($1,$2,$2,$3,'error','1')`, p.SiteID, at, id); err != nil {
			t.Fatal(err)
		}
	}
	end := time.Date(2026, 9, 7, 3, 0, 0, 0, time.UTC) // of 6 September
	add("last hour of the 5th", time.Date(2026, 9, 6, 3, 30, 0, 0, time.UTC))
	add("noon", end.Add(-12*time.Hour))
	late := false
	for _, lookback := range []int{1, 2, 5, 6, 7} {
		if _, err := p.Pool.Exec(ctx, `truncate app_active_day, app_release_daily`); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Pool.Exec(ctx, `delete from app_events where event_id='five to twelve'`); err != nil {
			t.Fatal(err)
		}
		run := func(now time.Time) {
			t.Helper()
			if _, err := approllup.RecomputeRecent(ctx, p.Pool, []approllup.Target{{SiteID: p.SiteID, LookbackDays: lookback}}, now); err != nil {
				t.Fatal(err)
			}
		}
		run(end.Add(-10 * time.Minute))
		if !late {
			add("five to twelve", end.Add(-5*time.Minute))
			late = true
		} else if _, err := p.Pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release) values($1,$2,$2,'five to twelve','error','1')`, p.SiteID, end.Add(-5*time.Minute)); err != nil {
			t.Fatal(err)
		}
		run(end.Add(5 * time.Minute))
		got := dump(t, &appfixture.Fixture{Pool: p.Pool}, `select to_char(day,'YYYY-MM-DD'), (select count(*) from app_active_day a where a.day=d.day), events from app_release_daily d`)
		if want := []string{"2026-09-05 1 1", "2026-09-06 2 2"}; !reflect.DeepEqual(got, want) {
			t.Errorf("lookback %d: installs and events %q, want %q", lookback, got, want)
		}
	}
}
