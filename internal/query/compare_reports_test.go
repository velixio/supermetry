package query_test

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/sites"
)

// The reports of a day are the same from its visits and from its totals. A fault in any
// number of any kind of stored totals, and a missing row of any kind, is seen by a report.
func TestCompareReports(t *testing.T) {
	pool := detailFixture(t)
	engine := detailEngine(t, pool, detailGoals)
	ctx := context.Background()
	text := func(sql string) string {
		t.Helper()
		var value string
		if err := pool.QueryRow(ctx, sql).Scan(&value); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return value
	}
	compare := func(date string) []string {
		t.Helper()
		differ, asked, err := engine.CompareReports(ctx, 1, day(date))
		if err != nil || asked < 40 {
			t.Fatalf("%d reports asked, %v", asked, err)
		}
		return differ
	}
	for _, date := range []string{"2026-10-04", "2026-10-05", "2026-10-06"} {
		if _, err := engine.WriteDetailTotals(ctx, 1, day(date)); err != nil {
			t.Fatal(err)
		}
		if differ := compare(date); len(differ) > 0 {
			t.Errorf("%s: %v differ", date, differ)
		}
	}

	const of = ` from detail_totals_day where site_id=1 and day='2026-10-05'`
	// What a report shows of a kind. The other numbers are compared row by row, see closer.DifferingTotals.
	visits := []string{"visitors", "visits", "pageviews", "bounces", "duration_ms", "engagement_ms", "scroll_sum", "scroll_n"}
	columns := map[string][]string{"total": append(slices.Clone(visits), "events"), "event": {"visitors", "visits", "pageviews", "events"}, "goal": append(slices.Clone(visits), "converted"), "goals": {"converted"}}
	for _, dimension := range []string{"channel", "utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term"} {
		columns[dimension] = columns["total"]
	}
	for _, by := range []string{"revenue", "revenue_attributed", "goal_revenue", "revenue_by_event", "revenue_by_source", "revenue_by_channel", "revenue_by_utm_campaign"} {
		columns[by] = []string{"revenue_micros", "revenue_events"}
	}
	kinds := strings.Split(text(`select string_agg(distinct kind,',' order by kind)`+of), ",")
	if known := slices.Sorted(maps.Keys(columns)); !slices.Equal(kinds, known) {
		t.Fatalf("kinds %v, want %v", kinds, known)
	}
	faults := 0
	for _, kind := range kinds {
		// A row in the currency of the project, no other is shown.
		one := ` where ctid=(select ctid` + of + ` and kind='` + kind + `' and currency in ('','USD') and greatest(visits,converted,revenue_events)>0 order by visits desc, key limit 1)`
		sql := map[string]string{"a missing row": `delete from detail_totals_day` + one}
		for _, column := range columns[kind] {
			// A report rounds, so one more of the smallest unit would not be seen.
			more := map[string]string{"revenue_micros": "1000000", "duration_ms": "36000", "engagement_ms": "36000", "scroll_sum": "36"}[column]
			sql[column] = `update detail_totals_day set ` + column + `=` + column + `+` + cmp.Or(more, "1") + one
		}
		for fault, change := range sql {
			detailExec(t, pool, `create table saved as select *`+of)
			detailExec(t, pool, change)
			// Without the row for all visits, the totals are not there and there is no answer.
			if differ, _, err := engine.CompareReports(ctx, 1, day("2026-10-05")); len(differ) == 0 && err == nil {
				t.Errorf("kind %s, %s: no report differs", kind, fault)
			}
			detailExec(t, pool, `delete`+of)
			detailExec(t, pool, `insert into detail_totals_day select * from saved`)
			detailExec(t, pool, `drop table saved`)
			faults++
		}
	}
	t.Logf("%d faults in the kinds %v", faults, kinds)
	if differ := compare("2026-10-05"); len(differ) > 0 {
		t.Errorf("%v differ in the end", differ)
	}
}

// With accepted tables, only the reports that read them are left out.
func TestCompareReportsLeavesOutWhatIsAccepted(t *testing.T) {
	pool := detailFixture(t)
	engine := detailEngine(t, pool, detailGoals)
	if _, err := engine.WriteDetailTotals(t.Context(), 1, day("2026-10-05")); err != nil {
		t.Fatal(err)
	}
	differ := func(accepted ...string) []string {
		t.Helper()
		differ, asked, err := engine.CompareReports(t.Context(), 1, day("2026-10-05"), accepted...)
		if err != nil || asked == 0 {
			t.Fatalf("%d reports asked, %v", asked, err)
		}
		return differ
	}
	detailExec(t, pool, `update rollup_day set visits=visits+1 where day='2026-10-05'`)
	if got := differ(); !slices.Contains(got, "summary") || !slices.Contains(got, "source") {
		t.Errorf("%v differ with a wrong rollup_day", got)
	}
	if got := differ("rollup_day"); len(got) > 0 {
		t.Errorf("%v differ beside the accepted rollup_day", got)
	}
	detailExec(t, pool, `update rollup_day_dim set visits=visits+1 where day='2026-10-05' and dim=1`)
	if got := differ("rollup_day"); !slices.Contains(got, "page") || slices.Contains(got, "summary") {
		t.Errorf("%v differ with a wrong breakdown", got)
	}
	if got := differ("rollup_day", "rollup_day_dim"); len(got) > 0 {
		t.Errorf("%v differ beside the accepted tables", got)
	}
	detailExec(t, pool, `update detail_totals_day set events=events+1 where day='2026-10-05' and kind='total'`)
	if got := differ("rollup_day", "rollup_day_dim", "cube_day", "visitor_day", "events"); !slices.Contains(got, "summary of events") {
		t.Errorf("%v differ with a wrong number of events", got)
	}
}

// A comparison in which every report was refused has compared nothing.
func TestCompareReportsNeedsTheSummary(t *testing.T) {
	pool := detailFixture(t)
	if _, err := detailEngine(t, pool, detailGoals).WriteDetailTotals(t.Context(), 1, day("2026-10-05")); err != nil {
		t.Fatal(err)
	}
	engine := identifiedEngine(pool, dict.New(pool), registry{site: sites.Site{ID: 2, PublicID: "other", TZ: time.UTC, Retention: db.Ret30}})
	differ, asked, err := engine.CompareReports(t.Context(), 1, day("2026-10-05"))
	if err != nil || asked != 0 || !slices.Equal(differ, []string{"summary"}) {
		t.Errorf("%v differ of %d reports, %v; want the summary", differ, asked, err)
	}
}

// A server that has only some of the names in memory compares the same names.
func TestCompareReportsWithNamesThatAreNotInMemory(t *testing.T) {
	pool := detailFixture(t)
	full := detailEngine(t, pool, detailGoals)
	if _, err := full.WriteDetailTotals(t.Context(), 1, day("2026-10-05")); err != nil {
		t.Fatal(err)
	}
	few := dict.New(pool, dict.WithMaxEntriesPerKind(2))
	if err := few.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine := identifiedEngine(pool, few, registry{site: sites.Site{ID: 1, PublicID: "detail", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}}, detailGoals)
	engine.SetClock(func() time.Time { return day("2026-10-08").Add(9 * time.Hour) })
	if differ, asked, err := engine.CompareReports(t.Context(), 1, day("2026-10-05")); err != nil || asked < 40 || len(differ) > 0 {
		t.Errorf("%v differ of %d reports, %v", differ, asked, err)
	}
	// An id without a name differs from no name. Only a report from the names of the totals sees it.
	detailExec(t, pool, `delete from dict where kind=5 and id=51`)
	differ, _, err := engine.CompareReports(t.Context(), 1, day("2026-10-05"))
	if err != nil || !slices.Contains(differ, "utm_content with events") {
		t.Errorf("%v differ without a name, %v", differ, err)
	}
}

func TestVisitWithoutPageView(t *testing.T) {
	pool := detailFixture(t)
	const date = "2026-10-07"
	detailExec(t, pool, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,bounce)
		values (1,30,799,799,'2026-10-07 12:00Z','2026-10-07 12:00Z','2026-10-07',0,0,0,1,false)`)
	detailExec(t, pool, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id)
		values (1,30,'2026-10-07','2026-10-07 12:00Z',799,799,1,204,0)`)
	check := func(when string) {
		t.Helper()
		engine := detailEngine(t, pool, detailGoals)
		for _, by := range []string{"entry", "exit"} {
			request := queryRequestRange(date, date, []string{by}, nil)
			request.Metrics = []api.Metric{api.Visits}
			response := mustQuery(t, engine, request)
			visits := map[string]float64{}
			for _, row := range response.Rows {
				visits[row[by].(string)] = row["visits"].(float64)
			}
			want := map[string]float64{"/": 36}
			if by == "exit" {
				want = map[string]float64{"/": 24, "/pricing": 12}
			}
			if !maps.Equal(visits, want) {
				t.Errorf("%s %s: %v, want %v", when, by, visits, want)
			}
		}
		if got := mustQuery(t, engine, queryRequestRange(date, date, nil, nil)).Totals["visits"]; got != 37.0 {
			t.Errorf("%s: %v visits, want 37", when, got)
		}
	}
	check("open")
	closeDayOf(t, pool, day(date))
	check("closed")
	engine := detailEngine(t, pool, detailGoals)
	writeNames(t, pool, engine, date)
	if differ, asked, err := engine.CompareReports(t.Context(), 1, day(date)); err != nil || asked == 0 || len(differ) > 0 {
		t.Fatalf("%d reports, %v differ, %v", asked, differ, err)
	}
	markDetails(t, pool, engine, date)
	check("marked")
}
