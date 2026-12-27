package query_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	platformgoals "supermetry/internal/platform/goals"
	"supermetry/internal/query"
	"supermetry/internal/testpg"
)

// namedVisit is a visit in October 2026 with one name for its source, campaign, content and
// term, that sends events. It opens page, or "/", and began on the page entry if it has one, on the
// day before.
type namedVisit struct {
	day          int
	visitor      int64
	profile      any
	name, medium string
	page, entry  string
	events       []namedEvent
}

type namedEvent struct {
	name     string
	micros   int64
	currency any
}

func paid(name string, amount int64, currency string) namedEvent {
	return namedEvent{name, amount * 1_000_000, currency}
}

// namedDays has a project that keeps raw events for 7 days, with these visits, and closes the
// first ten days of October.
func namedDays(t *testing.T, visits ...namedVisit) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-01"), day("2026-10-12")); err != nil {
		t.Fatal(err)
	}
	detailExec(t, pool, `insert into orgs(name,slug) values ('names','names')`)
	detailExec(t, pool, `insert into sites(id,org_id,public_id,name,timezone,retention_class,slug) overriding system value select 1,id,'names0000001','names','UTC',7,'names' from orgs`)
	detailExec(t, pool, `insert into dict(kind,value) values (0,'/')`)
	addVisits(t, pool, visits...)
	if _, err := closer.NewRollupBackfill(pool, query.CurrentRollupLayout(), nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	closeNamedDays(t, pool)
	return pool
}

func closeNamedDays(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for n := range 10 {
		if _, err := closer.CloseDay(t.Context(), pool, []int32{1}, day("2026-10-01").AddDate(0, 0, n)); err != nil {
			t.Fatal(err)
		}
	}
}

func addVisits(t *testing.T, pool *pgxpool.Pool, visits ...namedVisit) {
	t.Helper()
	id := func(kind dict.Kind, name string) (id int32) {
		if name == "" {
			return 0
		}
		if err := pool.QueryRow(t.Context(), `with added as (insert into dict(kind,value) values ($1,$2) on conflict do nothing returning id)
			select id from added union all select id from dict where kind=$1 and value=$2`, kind, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, v := range visits {
		path := id(dict.Path, cmp.Or(v.page, "/"))
		entry := id(dict.Path, cmp.Or(v.entry, v.page, "/"))
		if v.profile != nil {
			detailExec(t, pool, `insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value values ($1::bigint,1,$1::bigint::text,now(),now()) on conflict do nothing`, v.profile)
		}
		at := time.Date(2026, 10, v.day, 9, 0, 0, 0, time.UTC)
		names := []any{id(dict.Source, v.name), id(dict.Medium, v.medium), id(dict.Campaign, v.name), id(dict.UTMContent, v.name), id(dict.UTMTerm, v.name)}
		var session int64
		if err := pool.QueryRow(t.Context(), `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,
			source_id,utm_source_id,medium_id,utm_medium_id,campaign_id,utm_content_id,utm_term_id,pageviews,events,bounce)
			select 1,7,coalesce(max(session_id),0)+1,$1,$2,$2::timestamptz+interval '1 minute',$2::date,$10,$3,$5,$5,$6,$6,$7,$8,$9,1,$4,$4=0 from sessions returning session_id`,
			append(append([]any{v.visitor, at, path, len(v.events)}, names...), entry)...).Scan(&session); err != nil {
			t.Fatal(err)
		}
		event := func(after, kind int, name int32, micros int64, currency any) {
			detailExec(t, pool, `insert into events(site_id,retention_class,local_day,ts,visitor_id,profile_id,session_id,kind,name_id,path_id,revenue_micros,revenue_currency,
				source_id,utm_source_id,medium_id,utm_medium_id,campaign_id,utm_content_id,utm_term_id)
				values (1,7,$1::date,$1::timestamptz+$2*interval '1 second',$3,$4,$5,$6,$7,$8,$9,$10,$11,$11,$12,$12,$13,$14,$15)`,
				append([]any{at, after, v.visitor, v.profile, session, kind, name, path, micros, currency}, names...)...)
		}
		event(0, 0, 0, 0, nil)
		for index, e := range v.events {
			event(index+1, 1, id(dict.EventName, e.name), e.micros, e.currency)
		}
	}
}

// namedRow is a row of detail_totals_day.
type namedRow struct {
	Visitors, Visits, Events, Micros, Orders int64
	Grouped                                  bool
}

func writeNames(t *testing.T, pool *pgxpool.Pool, engine *query.Engine, date string) {
	t.Helper()
	if _, err := engine.WriteDetailTotals(t.Context(), 1, day(date)); err != nil {
		t.Fatal(err)
	}
}

func namedRows(t *testing.T, pool *pgxpool.Pool, kind, currency string) map[string]namedRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select key,visitors,visits,events,revenue_micros/1000000,revenue_events,grouped from detail_totals_day where kind=$1 and currency=$2`, kind, currency)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]namedRow{}
	var key string
	var row namedRow
	if _, err := pgx.ForEachRow(rows, []any{&key, &row.Visitors, &row.Visits, &row.Events, &row.Micros, &row.Orders, &row.Grouped}, func() error {
		if _, twice := result[key]; twice {
			t.Errorf("%s has two rows for %q", kind, key)
		}
		result[key] = row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

func storedTotals(t *testing.T, pool *pgxpool.Pool) (all string) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select string_agg(one::text,E'\n' order by one::text) from detail_totals_day one`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

var signUp = platformgoals.Goal{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "four"}

// Whether 1 October keeps a name depends on its visitors in the 7 days from then on.
func TestTotalsHideRareNames(t *testing.T) {
	var visits []namedVisit
	visitor := int64(0)
	use := func(name string, days ...int) {
		for _, on := range days {
			visitor++
			visits = append(visits, namedVisit{day: on, visitor: visitor, name: name, medium: "cpc", events: []namedEvent{{name: name}}})
		}
	}
	use("five", 1, 1, 1, 1, 1)
	use("four", 1, 1, 1, 1)
	use("rare on the day", 1, 2, 3, 5, 7) // the last day that counts
	use("too late", 1, 2, 3, 5, 8)
	use("not on the day", 2, 2, 2, 2, 2, 2)
	visits = append(visits, visits[5], visits[6]) // two of "four" come twice
	for on := range 7 {                           // one person, who is another visitor each day
		visitor++
		visits = append(visits, namedVisit{day: on + 1, visitor: visitor, profile: int64(7), name: "identified", medium: "a rare medium", events: []namedEvent{{name: "identified"}}})
	}
	pool := namedDays(t, visits...)
	goals := revenueGoalLookup{signUp}
	engine := detailEngine(t, pool, goals)
	writeNames(t, pool, engine, "2026-10-01")

	// four with 6 visits, "too late" and "identified" with one each, of 6 visitors.
	for _, kind := range []string{"utm_source", "utm_campaign", "utm_content", "utm_term"} {
		want := map[string]namedRow{"five": {5, 5, 5, 0, 0, false}, "rare on the day": {1, 1, 1, 0, 0, false}, "Other": {6, 8, 8, 0, 0, true}}
		if got := namedRows(t, pool, kind, ""); !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
	want := map[string]namedRow{"five": {5, 0, 5, 0, 0, false}, "rare on the day": {1, 0, 1, 0, 0, false}, "Other": {6, 0, 8, 0, 0, true}}
	if got := namedRows(t, pool, "event", ""); !maps.Equal(got, want) {
		t.Errorf("event: %v, want %v", got, want)
	}
	if got := namedRows(t, pool, "utm_medium", ""); len(got) != 2 || got["a rare medium"].Visits != 1 {
		t.Errorf("utm_medium: %v; a medium needs no number of visitors", got)
	}
	// A goal of the owner keeps its number, although its event has no name any more.
	if got := namedRows(t, pool, "goal", "")["1"]; got.Visits != 6 || got.Visitors != 4 {
		t.Errorf("goal: %v, want 6 visits of 4 visitors", got)
	}
	if differ, asked, err := engine.CompareReports(t.Context(), 1, day("2026-10-01")); err != nil || asked < 40 || len(differ) > 0 {
		t.Errorf("%v differ of %d reports, %v", differ, asked, err)
	}

	// Again, and after the days were closed again.
	before := storedTotals(t, pool)
	writeNames(t, pool, engine, "2026-10-01")
	if again := storedTotals(t, pool); again != before {
		t.Errorf("written again\n%s\nbefore\n%s", again, before)
	}
	closeNamedDays(t, pool)
	writeNames(t, pool, engine, "2026-10-01")
	if again := storedTotals(t, pool); again != before {
		t.Errorf("closed again\n%s\nbefore\n%s", again, before)
	}

	// The answer says it, and nothing of the numbers of all changes.
	ask := func(engine *query.Engine, by string, filters ...api.Filter) api.QueryResponse {
		request := queryRequestRange("2026-10-01", "2026-10-01", []string{by}, filters)
		request.Metrics = []api.Metric{api.Events}
		return mustQuery(t, engine, request)
	}
	total := ask(engine, "event").Totals["events"]
	removeDetails(t, pool, engine, "2026-10-01")
	after := detailEngine(t, pool, goals)
	if response := ask(after, "event"); response.Meta.NamesGrouped == nil || response.Totals["events"] != total || total != 14.0 {
		t.Errorf("%v of %v, grouped %v", response.Totals, total, response.Meta.NamesGrouped)
	}
	request := queryRequestRange("2026-10-01", "2026-10-01", []string{"goal"}, nil)
	request.Metrics = []api.Metric{api.Conversions}
	if response := mustQuery(t, after, request); len(response.Rows) != 1 || response.Rows[0]["conversions"] != 6.0 || response.Meta.NamesGrouped != nil {
		t.Errorf("the goal after the removal: %v", response.Rows)
	}
}

// Names that lead to a person are hidden however many visitors used them, also as a medium.
func TestTotalsHideNamesOfPersons(t *testing.T) {
	hidden := []string{"jane%2Bshop%40example.com", "иван＠пример.рф", "order १२३४५६७"}
	var visits []namedVisit
	visitor := int64(0)
	for _, name := range append(slices.Clone(hidden), "sale-20261001") {
		for range 6 {
			visitor++
			visits = append(visits, namedVisit{day: 1, visitor: visitor, name: name, medium: name, events: []namedEvent{{name: name}, paid(name, 10, "USD")}})
		}
	}
	pool := namedDays(t, visits...)
	engine := detailEngine(t, pool, nil)
	writeNames(t, pool, engine, "2026-10-01")
	for _, kind := range []string{"utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term", "event", "revenue_by_event", "revenue_by_source", "revenue_by_utm_campaign"} {
		currency := ""
		if strings.HasPrefix(kind, "revenue") {
			currency = "USD"
		}
		got := namedRows(t, pool, kind, currency)
		if len(got) != 2 || got["sale-20261001"].Grouped || !got["Other"].Grouped || got["Other"].Visitors != 18 || got["sale-20261001"].Visitors != 6 {
			t.Errorf("%s: %v", kind, got)
		}
	}
	for _, name := range hidden {
		if strings.Contains(storedTotals(t, pool), name) {
			t.Errorf("%s is still there", name)
		}
	}
}

// A page with a long number stays if enough visitors opened it in the 7 days that count for 1 October,
// counted as for names. One with an email address never stays, and all others always do.
func TestTotalsHideRarePages(t *testing.T) {
	var visits []namedVisit
	visitor := int64(0)
	use := func(page string, days ...int) {
		for _, on := range days {
			visitor++
			visits = append(visits, namedVisit{day: on, visitor: visitor, page: page})
		}
	}
	use("/product/10000005", 1, 1, 1, 1, 1)
	use("/product/10000004", 1, 1, 1, 1)
	visits = append(visits, visits[5], visits[6]) // two of its visitors come twice
	use("/product/10000007", 1, 2, 3, 5, 7)
	use("/product/10000008", 1, 2, 3, 5, 8) // the last one is too late
	use("/product/10000009", 2, 2, 2, 2, 2, 2)
	use("/product/123456", 1)
	use("/news/2026-10-01", 1)
	use("/user/jane%40example.com", 1, 1, 1, 1, 1, 1)
	use("/user/jane%40example.com/orders/10000001", 1, 1, 1, 1, 1, 1)
	for on := range 7 { // one person, who is another visitor each day
		visitor++
		visits = append(visits, namedVisit{day: on + 1, visitor: visitor, profile: int64(7), page: "/account/10000010"})
	}
	for index := range 6 { // only the entry page of visits that go on after midnight
		visitor++
		visits = append(visits, namedVisit{day: 1, visitor: visitor, entry: []string{"/begin/10000001", "/begin/10000002"}[min(index, 1)]})
	}
	pool := namedDays(t, visits...)
	engine := detailEngine(t, pool, nil)
	pages := func(dim int) (pages string) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select string_agg(value||' '||visits,E'\n' order by value collate "C") from rollup_day_dim join dict on id=value_id and kind=0 where day='2026-10-01' and dim=$1`, dim).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		return pages
	}
	before := pages(1) + pages(7) + pages(8)
	markDetails(t, pool, engine, "2026-10-01")
	opened := "/news/2026-10-01 1\n/product/10000005 5\n/product/10000007 1\n/product/123456 1\nOther "
	for dim, want := range map[int]string{
		1: "/ 6\n" + opened + "20",
		7: "/begin/10000002 5\n" + opened + "21",
		8: "/ 6\n" + opened + "20",
	} {
		if got := pages(dim); got != want {
			t.Errorf("dimension %d has\n%s\nwant\n%s", dim, got, want)
		}
	}
	if _, err := closer.UnmarkDetails(t.Context(), pool, 1, day("2026-10-01")); err != nil {
		t.Fatal(err)
	}
	if pages(1)+pages(7)+pages(8) != before {
		t.Error("the pages are not back")
	}
}

// No row of a name, a channel or "nothing" has the amount of a single order.
func TestTotalsHideSingleOrders(t *testing.T) {
	const enough = 5
	for name, tt := range map[string]struct {
		orders map[string][]int64 // by source and campaign
		want   map[string]namedRow
	}{
		"none is single":         {map[string][]int64{"a": {10, 20}, "": {1, 2}}, map[string]namedRow{"a": {2, 0, 2, 30, 2, false}, "": {2, 0, 2, 3, 2, false}}},
		"two single ones":        {map[string][]int64{"a": {10, 20}, "b": {5}, "c": {7}}, map[string]namedRow{"a": {2, 0, 2, 30, 2, false}, "Other": {2, 0, 2, 12, 2, true}}},
		"without a name":         {map[string][]int64{"a": {10, 20}, "b": {5}, "": {7}}, map[string]namedRow{"a": {2, 0, 2, 30, 2, false}, "Other": {2, 0, 2, 12, 2, true}}},
		"the rest would tell it": {map[string][]int64{"a": {10, 20, 30}, "b": {1, 2}, "c": {7}}, map[string]namedRow{"a": {3, 0, 3, 60, 3, false}, "Other": {3, 0, 3, 10, 3, true}}},
		"one order in all":       {map[string][]int64{"a": {10}}, map[string]namedRow{"Other": {1, 0, 1, 10, 1, true}}},
		"one beside free ones":   {map[string][]int64{"a": {10}, "b": {0, 0}}, map[string]namedRow{"b": {2, 0, 2, 0, 0, false}, "Other": {1, 0, 1, 10, 1, true}}},
		"one with free ones":     {map[string][]int64{"a": {10, 0, 0}}, map[string]namedRow{"Other": {3, 0, 3, 10, 1, true}}},
		"an order and a refund":  {map[string][]int64{"a": {10, -4}}, map[string]namedRow{"a": {2, 0, 2, 6, 1, false}}},
		"a refund":               {map[string][]int64{"a": {-4}, "b": {1, 2}}, map[string]namedRow{"Other": {3, 0, 3, -1, 2, true}}},
	} {
		t.Run(name, func(t *testing.T) {
			var visits []namedVisit
			visitor, all := int64(0), int64(0)
			for _, campaign := range slices.Sorted(maps.Keys(tt.orders)) {
				for range enough { // no name is rare
					visitor++
					visits = append(visits, namedVisit{day: 2, visitor: visitor, name: campaign, medium: "cpc", events: []namedEvent{{name: "order"}}})
				}
				for _, amount := range tt.orders[campaign] {
					visitor++
					all += amount
					visits = append(visits, namedVisit{day: 1, visitor: visitor, name: campaign, medium: "cpc", events: []namedEvent{paid("order", amount, "USD")}})
				}
			}
			pool := namedDays(t, visits...)
			engine := detailEngine(t, pool, revenueGoalLookup{{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "order"}})
			writeNames(t, pool, engine, "2026-10-01")
			if got := namedRows(t, pool, "revenue_by_source", "USD"); !maps.Equal(got, tt.want) {
				t.Errorf("by source: %v, want %v", got, tt.want)
			}
			// Events without a campaign are in no row of that report, before and after.
			if got := namedRows(t, pool, "revenue_by_utm_campaign", "USD"); len(tt.orders[""]) == 0 && !maps.Equal(got, tt.want) {
				t.Errorf("by campaign: %v, want %v", got, tt.want)
			}
			for _, kind := range []string{"revenue", "goal_revenue", "revenue_by_event", "revenue_by_channel"} {
				sum := int64(0)
				for key, row := range namedRows(t, pool, kind, "USD") {
					sum += row.Micros
					if strings.HasPrefix(kind, "revenue_by") && row.Orders == 1 && key != "Other" && name != "an order and a refund" && name != "a refund" {
						t.Errorf("%s tells the order of %q", kind, key)
					}
				}
				if sum != all {
					t.Errorf("%s: %d, want %d", kind, sum, all)
				}
			}
			if differ, _, err := engine.CompareReports(t.Context(), 1, day("2026-10-01")); err != nil || len(differ) > 0 {
				t.Errorf("%v differ, %v", differ, err)
			}
			// The export has every event and every amount once.
			marked := func() (events, micros int64) {
				files, _ := exportFiles(t, pool, "2026-10-01", "2026-10-02")
				counts := map[[3]string]exportedEvents{}
				addEvents(t, counts, files["custom_events.csv"])
				if files["custom_event_totals.csv"] != "" {
					addEvents(t, counts, files["custom_event_totals.csv"])
				}
				for _, count := range counts {
					events, micros = events+count.events, micros+count.micros
				}
				return events, micros
			}
			events, micros := marked()
			markDetails(t, pool, engine, "2026-10-01")
			if nowEvents, nowMicros := marked(); events != nowEvents || micros != nowMicros || micros != all*1_000_000 {
				t.Errorf("export: %d events with %d, before %d with %d", nowEvents, nowMicros, events, micros)
			}
		})
	}
}

// With names in one row, a comparison of the reports still sees each fault: of a name that has
// a row, of the shared row, and a name that went away.
func TestCompareReportsWithSharedRows(t *testing.T) {
	var visits []namedVisit
	for n := range int64(12) {
		name := "many"
		if n >= 6 {
			name = fmt.Sprint("few ", n)
		}
		visits = append(visits, namedVisit{day: 1, visitor: n + 1, name: name, medium: name, events: []namedEvent{paid(name, 10+n, "USD")}})
	}
	pool := namedDays(t, visits...)
	engine := detailEngine(t, pool, nil)
	writeNames(t, pool, engine, "2026-10-01")
	compare := func() []string {
		t.Helper()
		differ, _, err := engine.CompareReports(context.Background(), 1, day("2026-10-01"))
		if err != nil {
			t.Fatal(err)
		}
		return differ
	}
	if differ := compare(); len(differ) > 0 {
		t.Fatalf("%v differ without a fault", differ)
	}
	detailExec(t, pool, `create table saved as select * from detail_totals_day`)
	for kind, column := range map[string]string{
		"utm_source": "visits", "utm_campaign": "pageviews", "utm_content": "events", "utm_term": "visitors", "event": "events",
		"revenue_by_event": "revenue_micros", "revenue_by_source": "revenue_micros", "revenue_by_utm_campaign": "revenue_micros",
	} {
		for _, key := range []string{"many", "Other"} {
			for _, change := range []string{`update detail_totals_day set ` + column + `=` + column + `+7`, `update detail_totals_day set ` + column + `=0`, `delete from detail_totals_day`} {
				detailExec(t, pool, change+` where kind='`+kind+`' and key='`+key+`'`)
				if differ := compare(); len(differ) == 0 {
					t.Errorf("no report differs after %s of %s, %s", change, kind, key)
				}
				detailExec(t, pool, `truncate detail_totals_day`)
				detailExec(t, pool, `insert into detail_totals_day select * from saved`)
			}
		}
	}
	if differ := compare(); len(differ) > 0 {
		t.Errorf("%v differ in the end", differ)
	}
}

func TestEventNameKeepsNoOrderAmount(t *testing.T) {
	var visits []namedVisit
	for n := range int64(6) {
		visits = append(visits, namedVisit{day: 1, visitor: n + 1, events: []namedEvent{{name: "purchase"}}})
	}
	visits = append(visits, namedVisit{day: 1, visitor: 7, events: []namedEvent{paid("purchase", 4321, "USD")}})
	pool := namedDays(t, visits...)
	markDetails(t, pool, detailEngine(t, pool, nil), "2026-10-01")
	if row := namedRows(t, pool, "event", "")["purchase"]; row.Events != 7 || row.Grouped {
		t.Errorf("purchase: %+v", row)
	}
	if row := namedRows(t, pool, "revenue_by_event", "USD")["Other"]; !row.Grouped || row.Micros != 4321 || row.Orders != 1 {
		t.Errorf("Other: %+v", row)
	}
	var kinds string
	if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(distinct kind,','),'') from detail_totals_day
		where kind not in ('revenue','revenue_attributed','goal_revenue','revenue_by_event','revenue_by_source','revenue_by_channel','revenue_by_utm_campaign')
		and (revenue_micros<>0 or revenue_events<>0)`).Scan(&kinds); err != nil || kinds != "" {
		t.Errorf("amounts or orders outside revenue: %s, %v", kinds, err)
	}
}

func TestRareNamesCountOnlyTheirSessions(t *testing.T) {
	var visits []namedVisit
	for on := 1; on <= 5; on++ {
		visits = append(visits,
			namedVisit{day: on, visitor: int64(on), profile: int64(1), name: "identified", events: []namedEvent{{name: "identified"}, {name: "both"}}},
			namedVisit{day: on, visitor: int64(on), profile: int64(10 + on), events: []namedEvent{{name: "both"}}})
	}
	pool := namedDays(t, visits...)
	writeNames(t, pool, detailEngine(t, pool, revenueGoalLookup{}), "2026-10-01")
	for kind, events := range map[string]int64{"event": 3, "utm_source": 2} {
		got := namedRows(t, pool, kind, "")
		if _, kept := got["identified"]; kept || !got["Other"].Grouped || got["Other"].Events != events {
			t.Errorf("%s: %v, want the identified visitor under Other", kind, got)
		}
	}
}
