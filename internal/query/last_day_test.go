package query

import (
	"context"
	"errors"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/db"
)

func TestLastDayVisitors(t *testing.T) {
	for _, test := range []struct{ name, zone, now, weekAgo string }{
		{"west", "America/New_York", "2026-10-15T09:30:00-04:00", "2026-10-08T09:30:00-04:00"},
		{"east, right after midnight", "Asia/Kathmandu", "2026-10-15T00:05:00+05:45", "2026-10-08T00:05:00+05:45"},
		// The clocks go back on 1 November: a week ago is the same time of day.
		{"clocks changed", "America/New_York", "2026-11-04T09:30:00-05:00", "2026-10-28T09:30:00-04:00"},
	} {
		t.Run(test.name, func(t *testing.T) {
			now, weekAgo := mustInstant(t, test.now), mustInstant(t, test.weekAgo)
			site := setupCutSite(t, test.zone, now.AddDate(0, 0, -10).Format(time.DateOnly), now.AddDate(0, 0, 1).Format(time.DateOnly), now)
			registered, _ := site.engine.registry.Site(1)
			last, before, err := site.engine.LastDayVisitors(context.Background(), registered, now)
			if err != nil {
				t.Fatal(err)
			}
			count := func(to time.Time) float64 {
				visitors := make(map[[2]int64]bool)
				for _, visit := range site.visits {
					if start := visit.events[0].ts; !start.Before(to.Add(-24*time.Hour)) && start.Before(to) {
						visitors[[2]int64{visit.day(site.location).Unix(), visit.visitor}] = true
					}
				}
				return float64(len(visitors))
			}
			if want := count(now); want < 20 || last != want {
				t.Errorf("last 24 hours = %v, want %v", last, want)
			}
			if want := count(weekAgo); want < 20 || before != want {
				t.Errorf("a week earlier = %v, want %v", before, want)
			}
		})
	}
}

func TestLastDayVisitorsNeedsTheVisitsOfAWeekAgo(t *testing.T) {
	refused := func(t *testing.T, engine *Engine, now time.Time) bool {
		t.Helper()
		site, _ := engine.registry.Site(1)
		_, _, err := engine.LastDayVisitors(context.Background(), site, now)
		var missing *api.RawRangeError
		if err != nil && !errors.As(err, &missing) {
			t.Fatal(err)
		}
		return err != nil
	}
	t.Run("expired", func(t *testing.T) {
		// The local day 23 October began on the 22nd in UTC, which is gone.
		now := at("2026-10-31 12:00")
		engine := setupRawSite(t, rawSite{zone: "Asia/Kathmandu", first: "2026-10-10", last: "2026-10-31", now: now, classes: "7", current: db.Ret7})
		if !refused(t, engine, now) {
			t.Error("counts a day whose visits are gone")
		}
	})
	t.Run("only totals", func(t *testing.T) {
		now := at("2026-10-31 12:00")
		engine := setupRawSite(t, rawSite{first: "2026-09-20", last: "2026-10-31", now: now, current: -1, classes: "0"})
		site, _ := engine.registry.Site(1)
		// The visits of a marked day may be there still, or be deleted in part.
		mark := func(day string) {
			t.Helper()
			if _, err := engine.pool.Exec(t.Context(), `update day_close set detail_removed_at=now(), version=version+1 where site_id=1 and day=$1::text::date`, day); err != nil {
				t.Fatal(err)
			}
			engine.InvalidateSite(1)
		}
		earlier := func(weeks int) bool {
			t.Helper()
			_, err := engine.EarlierDayVisitors(t.Context(), site, now, weeks)
			var missing *api.RawRangeError
			if err != nil && !errors.As(err, &missing) {
				t.Fatal(err)
			}
			return err != nil
		}
		// The 24 hours of two weeks ago are parts of the 16th and the 17th.
		mark("2026-10-15")
		if refused(t, engine, now) || earlier(2) {
			t.Error("refuses although every visit of the windows is there")
		}
		if !earlier(3) {
			t.Error("counts three weeks ago, before a day without visits")
		}
		mark("2026-10-16")
		if !earlier(2) {
			t.Error("counts two weeks ago without the visits of its first day")
		}
		if refused(t, engine, now) {
			t.Error("last week does not need the marked day")
		}
		mark("2026-10-23")
		if !refused(t, engine, now) {
			t.Error("counts a week ago without the visits of its first day")
		}
	})
	t.Run("imported", func(t *testing.T) {
		now := at("2026-10-31 12:00")
		engine := setupRawSite(t, rawSite{first: "2026-10-10", last: "2026-10-31", now: now})
		if refused(t, engine, now) {
			t.Error("refuses although every visit is there")
		}
		if _, err := engine.pool.Exec(context.Background(), `with i as (insert into imports(site_id,source,status,file_name) values (1,'plausible','completed','a.zip') returning id)
			insert into imported_day(site_id,import_id,day,visitors,visits,pageviews,bounces,visit_duration_s) select 1,id,'2026-10-24',500,500,500,0,0 from i`); err != nil {
			t.Fatal(err)
		}
		if !refused(t, engine, now) {
			t.Error("leaves out the imported visitors")
		}
	})
}

func mustInstant(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestEarlierDayVisitors(t *testing.T) {
	// 00:15 in Newfoundland. Before the clocks changed the window ended at 02:45 UTC.
	now := mustInstant(t, "2026-11-04T03:45:00Z")
	engine := setupRawSite(t, rawSite{zone: "America/St_Johns", first: "2026-10-05", last: "2026-11-04", now: now, current: -1, classes: "0"})
	site, _ := engine.registry.Site(1)
	ctx := t.Context()
	if _, err := engine.pool.Exec(ctx, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews,events,engagement_ms,bounce)
		values (1,0,900,900,'2026-10-07 02:45Z','2026-10-07 02:45Z','2026-10-07',1,0,0,true),
		       (1,0,901,901,'2026-10-07 02:44Z','2026-10-07 02:44Z','2026-10-07',1,0,0,true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.pool.Exec(ctx, `with i as (insert into imports(site_id,source,status,file_name) values (1,'plausible','completed','a.zip') returning id)
		insert into imported_day(site_id,import_id,day,visitors,visits,pageviews,bounces,visit_duration_s) select 1,id,'2026-10-21',500,500,500,0,0 from i`); err != nil {
		t.Fatal(err)
	}
	_, err := engine.EarlierDayVisitors(ctx, site, now, 2)
	var missing *api.RawRangeError
	if !errors.As(err, &missing) {
		t.Fatalf("imported day: got %v, want RawRangeError", err)
	}
	// Five regular visits and the one just before the end.
	if got, err := engine.EarlierDayVisitors(ctx, site, now, 4); err != nil || got != 6 {
		t.Fatalf("four weeks earlier = %v, %v, want 6, nil", got, err)
	}
}

func TestWeeksEarlierKeepsLocalTime(t *testing.T) {
	local := mustInstant(t, "2026-11-04T03:45:00Z").In(mustLocation(t, "America/St_Johns"))
	for i, want := range []string{"2026-10-21T02:45:00Z", "2026-10-14T02:45:00Z", "2026-10-07T02:45:00Z"} {
		if got := weeksEarlier(local, i+2); !got.Equal(mustInstant(t, want)) {
			t.Errorf("%d weeks earlier = %v, want %s", i+2, got, want)
		}
	}
}
