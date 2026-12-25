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
