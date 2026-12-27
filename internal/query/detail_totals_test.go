package query_test

import (
	"context"
	"encoding/json"
	"errors"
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
	panelimports "supermetry/internal/imports"
	platformgoals "supermetry/internal/platform/goals"
	"supermetry/internal/problemcode"
	"supermetry/internal/query"
	"supermetry/internal/retention"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

var detailGoals = revenueGoalLookup{
	{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "purchase", Name: "Purchase"},
	{ID: 2, SiteID: 1, Kind: "event", Match: "exact", Value: "purchase", PropKey: "plan", PropValue: "pro", Currency: "USD"},
	{ID: 3, SiteID: 1, Kind: "page", Match: "exact", Value: "/pricing"},
	{ID: 4, SiteID: 1, Kind: "scroll", Match: "exact", Value: "/", ScrollThreshold: 60},
	{ID: 5, SiteID: 1, Kind: "event", Match: "exact", Value: "never"},
	{ID: 6, SiteID: 1, Kind: "event", Match: "exact", Value: "purchase", Currency: "EUR"},
}

// detailFixture has 36 visits of 18 visitors a day: October 4 to 6 are closed, the 7th is
// open. Some names are used on the 4th and 5th only. One event is called "201", which is
// also the id of another. On the 4th, some orders have no source of their own.
func detailFixture(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-01"), day("2026-10-10")); err != nil {
		t.Fatal(err)
	}
	detailExec(t, pool, `insert into dict(kind,id,value,created_at) overriding system value
select kind, id, value, now()-interval '9 days' from (values (0,1,'/'),(0,2,'/pricing'),(0,3,'/checkout'),
 (2,10,'Google'),(2,17,'newsletter'),(2,20,'Foo'),(3,30,'organic'),(3,32,'paid'),(3,33,'email'),
 (4,41,'spring'),(4,42,'old campaign'),(5,51,'banner'),(5,52,'old content'),(6,61,'shoes'),(6,62,'old term'),
 (7,201,'purchase'),(7,202,'201'),(7,203,'old event'),(7,204,'signup')) names(kind,id,value)`)
	detailExec(t, pool, `
insert into sessions (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,source_id,utm_source_id,medium_id,utm_medium_id,
  campaign_id,utm_content_id,utm_term_id,country,browser_id,os_id,device,pageviews,events,engagement_ms,bounce)
select 1,30,d*100+n,d*100+n/2,at,at+n*interval '10 seconds',at::date,1,case when n%3=0 then 2 else 1 end,
  (array[0,10,17,20])[1+n%4],(array[0,10,17,20])[1+n%4],(array[0,30,33,32])[1+n%4],(array[0,30,33,32])[1+n%4],
  case when n%4=0 then 0 when n%5=0 and d<6 then 42 else 41 end, case when n%4=0 then 0 when n%5=1 and d<6 then 52 else 51 end, case when n%4=0 then 0 when n%5=2 and d<6 then 62 else 61 end,
  case when n/2%2=0 then 'IN' else 'US' end,0,0,(n/2%3)::smallint,1+(n%3=0)::int,(select count(*) from detail_events(d,n)),n*100,false
from generate_series(4,7) d, generate_series(1,36) n, lateral (select make_timestamptz(2026,10,d,8,0,0,'UTC')+n*interval '1 minute' as at) time`)
	detailExec(t, pool, `
insert into events (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,source_id,utm_source_id,medium_id,utm_medium_id,campaign_id,utm_content_id,utm_term_id,
  country,browser_id,os_id,device,engagement_ms,scroll_pct,props,revenue_micros,revenue_currency)
select s.site_id,30,s.local_day,s.start+e.after*interval '1 second',s.visitor_id,s.session_id,e.kind,e.name,e.path,s.source_id,s.utm_source_id,s.medium_id,s.utm_medium_id,s.campaign_id,s.utm_content_id,s.utm_term_id,
  s.country,0,0,s.device,e.engagement,e.scroll,e.props,e.micros,e.currency
from sessions s, lateral (select extract(day from s.local_day)::int as d, (s.session_id%100)::int as n) x, lateral (
  select 0 as after,0 as kind,0 as name,1 as path,0 as engagement,0 as scroll,null::jsonb as props,0::bigint as micros,null::text as currency
  union all select 1,2,0,1,n*100,n*2,null,0,null
  union all select 2,0,0,2,0,0,null,0,null where n%3=0
  union all select 3+f.position::int,1,f.name,1,0,0,f.props,f.micros,f.currency from detail_events(d,n) with ordinality f(name,props,micros,currency,position)
) e`)
	if _, err := closer.NewRollupBackfill(pool, query.CurrentRollupLayout(), nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, closed := range []string{"2026-10-04", "2026-10-05", "2026-10-06"} {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day(closed)); err != nil {
			t.Fatal(err)
		}
	}
	detailExec(t, pool, `update custom_closed set event_source_id=null where day='2026-10-04' and session_id%5=0`)
	return pool
}

func detailExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	// The custom events of visit n on day d.
	const events = `create or replace function detail_events(d int, n int) returns table(name int, props jsonb, micros bigint, currency text) language sql as $$
select 201,jsonb_build_object('plan',case when n%4<2 then 'pro' else 'basic' end),n*1000000::bigint,case when n%7=0 then 'EUR' else 'USD' end where n%2=1
union all select 201,jsonb_build_object('plan','pro'),5000000,'USD' where n%6=1
union all select 202,null,0,null where n%5=0
union all select 203,null,0,null where n%5=1 and d<6
union all select 204,null,0,null where n%9=0 $$`
	if _, err := pool.Exec(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func detailEngine(t *testing.T, pool *pgxpool.Pool, goals query.GoalLookup) *query.Engine {
	t.Helper()
	dictionary := dict.New(pool)
	if err := dictionary.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	engine := identifiedEngine(pool, dictionary, registry{site: sites.Site{ID: 1, PublicID: "detail", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}}, goals)
	engine.SetClock(func() time.Time { return day("2026-10-08").Add(9 * time.Hour) })
	return engine
}

// markDetails stores the totals of days and marks them.
func markDetails(t *testing.T, pool *pgxpool.Pool, engine *query.Engine, days ...string) {
	t.Helper()
	for _, removed := range days {
		var version int
		for range 2 { // the second time replaces the first
			var err error
			if version, err = engine.WriteDetailTotals(context.Background(), 1, day(removed)); err != nil {
				t.Fatal(err)
			}
		}
		if err := closer.MarkDetailsRemoved(context.Background(), pool, query.CurrentRollupLayout(), 1, day(removed), version, closer.Marker{By: "test"}); err != nil {
			t.Fatalf("mark %s in version %d: %v", removed, version, err)
		}
	}
}

// removeDetails does that and deletes their single visits.
func removeDetails(t *testing.T, pool *pgxpool.Pool, engine *query.Engine, days ...string) {
	t.Helper()
	markDetails(t, pool, engine, days...)
	for _, removed := range days {
		for table, column := range map[string]string{"events": "local_day", "sessions": "local_day", "sessions_closed": "day", "custom_closed": "day"} {
			detailExec(t, pool, `delete from `+table+` where `+column+`=$1`, day(removed))
		}
	}
}

// answerOf is an answer without what says how it was found.
func answerOf(t *testing.T, response api.QueryResponse) string {
	t.Helper()
	response.Meta.SourcesUsed, response.Meta.Cached = nil, false
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// Whatever a report asks, removing the single visits leaves the answer as it was or gives
// none, with the date from which there is one. It never changes the numbers.
func TestRemovedDetailsChangeNoAnswer(t *testing.T) {
	pool := detailFixture(t)
	ctx := context.Background()
	before := detailEngine(t, pool, detailGoals)

	metrics := map[string][]api.Metric{
		"visits":      {api.Visitors, api.Visits, api.Pageviews, api.BounceRate, api.VisitDuration, api.EngagementTime},
		"scroll":      {api.ScrollDepth},
		"events":      {api.Events},
		"conversions": {api.Visitors, api.Conversions, api.ConversionRate},
		"revenue":     {api.TotalRevenue, api.AverageRevenue},
		"both":        {api.TotalRevenue, api.Events, api.Visitors},
		"earners":     {api.TotalRevenue, api.Visitors},
	}
	scopes := map[string][]api.Filter{
		"all": nil, "source": {filter("source", api.Is, "Google")}, "country": {filter("country", api.Is, "IN")}, "event": {filter("event", api.Is, "purchase")},
		"term": {filter("utm_term", api.Is, "old term")}, "goal and country": {filter("goal_id", api.Is, "1"), filter("country", api.Is, "IN")},
	}
	for _, goal := range detailGoals {
		scopes[fmt.Sprintf("goal %d", goal.ID)] = []api.Filter{filter("goal_id", api.Is, fmt.Sprint(goal.ID))}
	}
	dimensions := [][]string{nil, {"event", "channel"}, {"source", "country"}, {"page", "country"}, {"time", "event", "source"}}
	for _, dimension := range strings.Fields(everyDimension) {
		if slices.Contains([]string{"hour", "hour_of_day", "weekday"}, dimension) {
			continue // these read raw rows only
		}
		dimensions = append(dimensions, []string{dimension})
		if dimension != "time" && dimension != "goal" {
			dimensions = append(dimensions, []string{"time", dimension})
		}
	}
	type asked struct {
		name    string
		request api.QueryRequest
		answer  string
	}
	var all []asked
	for scope, filters := range scopes {
		for _, by := range dimensions {
			// What a goal answers does not depend on which one it is.
			if strings.HasPrefix(scope, "goal ") && len(by) > 0 && !slices.Contains([]string{"time", "event", "source"}, strings.Join(by, "+")) || scope != "all" && len(by) > 1 {
				continue
			}
			for metric, wanted := range metrics {
				request := queryRequestRange("2026-10-04", "2026-10-07", by, filters)
				request.Metrics, request.Limit = wanted, ptr(1000)
				response, err := before.Query(ctx, request)
				if err != nil {
					continue // not a request that can be asked
				}
				all = append(all, asked{metric + " by " + strings.Join(by, "+") + " of " + scope, request, answerOf(t, response)})
			}
		}
	}
	if len(all) < 500 {
		t.Fatalf("only %d requests have an answer", len(all))
	}

	removeDetails(t, pool, before, "2026-10-04", "2026-10-05")
	// The daily cleanup of names runs, and runs again after the day that it waits.
	collector := dict.New(pool)
	for range 2 {
		if _, err := collector.GarbageCollect(ctx, 100); err != nil {
			t.Fatal(err)
		}
		detailExec(t, pool, `update dict set gc_marked_at=gc_marked_at-interval '2 days'`)
	}
	var names int
	if err := pool.QueryRow(ctx, `select count(*) from dict where value in ('old event','old content','old term')`).Scan(&names); err != nil || names != 0 {
		t.Fatalf("%d names of the removed days are still there, %v; the cleanup did not run", names, err)
	}

	after := detailEngine(t, pool, detailGoals)
	kept, refused := map[string]bool{}, map[string]bool{}
	for _, asked := range all {
		response, err := after.Query(ctx, asked.request)
		var unavailable *api.RawRangeError
		switch {
		case errors.As(err, &unavailable):
			refused[asked.name] = true
			if want := day("2026-10-06"); !unavailable.AvailableFrom.Equal(want) {
				t.Errorf("%s: available from %s, want %s", asked.name, unavailable.AvailableFrom, want)
			}
		case err != nil:
			t.Errorf("%s: %v", asked.name, err)
		default:
			if slices.Contains(response.Meta.SourcesUsed, "detail_totals") {
				kept[asked.name] = true
			}
			if got := answerOf(t, response); got != asked.answer {
				t.Errorf("%s\n before %s\n after  %s", asked.name, asked.answer, got)
			}
		}
	}
	t.Logf("%d requests: %d answered from the stored totals, %d refused", len(all), len(kept), len(refused))

	want := map[string]bool{}
	add := func(metrics, by, scopes string) {
		for _, metric := range strings.Split(metrics, ",") {
			for _, dimension := range strings.Split(by, ",") {
				for _, scope := range strings.Split(scopes, ",") {
					want[metric+" by "+dimension+" of "+scope] = true
				}
			}
		}
	}
	add("events,conversions", ",time", "all")
	add("visits,scroll,events,conversions", "channel,utm_content,utm_term,event,time+channel,time+utm_content,time+utm_term,time+event", "all")
	add("events,conversions", "utm_source,utm_medium,utm_campaign,time+utm_source,time+utm_medium,time+utm_campaign", "all")
	add("visits,scroll", "time+utm_source,time+utm_medium,time+utm_campaign", "all")
	add("revenue", ",time,source,channel,utm_campaign,event,time+source,time+channel,time+utm_campaign,time+event", "all")
	// Events by the source of a visit are not stored, so "both" by source has no answer.
	add("both", ",time,channel,utm_campaign,event,time+channel,time+utm_campaign,time+event", "all")
	add("earners", ",time,source,channel,utm_campaign,event,time+source,time+channel,time+utm_campaign,time+event", "all")
	add("visits,scroll,events,conversions,revenue", "goal", "all")
	add("visits,scroll,events,conversions", ",time", "goal 1,goal 2,goal 3,goal 4,goal 5,goal 6")
	add("revenue,both,earners", ",time", "goal 1,goal 2,goal 5")
	for name := range want {
		if !kept[name] {
			t.Errorf("%s is not answered from the stored totals", name)
		}
	}
	for name := range kept {
		if !want[name] {
			t.Errorf("%s is answered from the stored totals, but not listed here", name)
		}
	}
	for _, name := range []string{"visits by  of event", "visits by event of goal 1", "events by prop:plan of all", "revenue by page of all", "visits by page+country of all", "conversions by goal of country", "both by page of event", "events by source of all", "both by source of all", "both by time+source of all"} {
		if !refused[name] {
			t.Errorf("%s is not refused", name)
		}
	}
}

// The numbers of one removed day, counted by hand from detailFixture.
func TestDetailTotalsOfOneDay(t *testing.T) {
	pool := detailFixture(t)
	removeDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-05")
	engine := detailEngine(t, pool, detailGoals)
	for _, tt := range []struct {
		by      string
		metrics []api.Metric
		want    map[string][]float64
	}{
		// Every second visit buys, visits 1, 7, 13, 19, 25 and 31 twice. Visits 5 to 35 in
		// steps of 5 send "201", visits 1 to 36 in steps of 5 "old event".
		{"event", []api.Metric{api.Events}, map[string][]float64{"purchase": {24}, "201": {7}, "old event": {8}, "signup": {4}}},
		// Visits 1 to 35 pay their number: 324. 7, 21 and 35 are in EUR. Six more pay 5.
		{"event", []api.Metric{api.TotalRevenue}, map[string][]float64{"purchase": {324 - 63 + 30}}},
		// n%4 = 1 comes from Google, 3 from Foo.
		{"source", []api.Metric{api.TotalRevenue}, map[string][]float64{"Google": {153 - 21 + 15}, "Foo": {171 - 7 - 35 + 15}}},
		{"utm_term", []api.Metric{api.Visits}, map[string][]float64{"old term": {5}, "shoes": {22}}},
		// The visits of goal 1 and 6 are the 18 with an order; the pages /pricing every third;
		// "/" is scrolled to 60 % from visit 30 on.
		{"goal", []api.Metric{api.Conversions}, map[string][]float64{"1": {18}, "2": {9 + 3}, "3": {12}, "4": {7}, "5": {0}, "6": {18}}},
	} {
		request := queryRequestRange("2026-10-05", "2026-10-05", []string{tt.by}, nil)
		request.Metrics = tt.metrics
		response := mustQuery(t, engine, request)
		if !slices.Equal(response.Meta.SourcesUsed, []string{"detail_totals"}) {
			t.Errorf("%s: sources %v", tt.by, response.Meta.SourcesUsed)
		}
		got := map[string][]float64{}
		for _, row := range response.Rows {
			for _, metric := range tt.metrics {
				got[row[tt.by].(string)] = append(got[row[tt.by].(string)], row[string(metric)].(float64))
			}
		}
		if !maps.EqualFunc(got, tt.want, slices.Equal) {
			t.Errorf("%v by %s: %v, want %v", tt.metrics, tt.by, got, tt.want)
		}
		// 18 with an order, 6 of the others see /pricing, and of 30 to 36 only 32 and 34 are new.
		if tt.by == "goal" && response.Totals["conversions"] != 18+6+2 {
			t.Errorf("visits that reach any goal: %v, want 26", response.Totals["conversions"])
		}
	}
}

// A goal has numbers only for the days on which it counted the same as today.
func TestDetailTotalsOfAChangedGoal(t *testing.T) {
	pool := detailFixture(t)
	removeDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-04", "2026-10-05")
	changed := func(change func(revenueGoalLookup) revenueGoalLookup) *query.Engine {
		return detailEngine(t, pool, change(slices.Clone(detailGoals)))
	}
	reason := map[bool]string{false: "goal_changed", true: "goals_changed"}
	refused := func(engine *query.Engine, request api.QueryRequest) bool {
		t.Helper()
		_, err := engine.Query(context.Background(), request)
		var unavailable *api.RawRangeError
		if err != nil && !errors.As(err, &unavailable) {
			t.Fatal(err)
		}
		if err != nil {
			code, params := problemcode.Of(unavailable.Error())
			if code != reason[request.Dimensions != nil && len(*request.Dimensions) > 0] || params["date"] == "" {
				t.Errorf("the refusal does not say why: %v, code %q", err, code)
			}
		}
		return err != nil
	}
	goal := func(id int64, from string) api.QueryRequest {
		request := queryRequestRange(from, "2026-10-07", nil, []api.Filter{filter("goal_id", api.Is, fmt.Sprint(id))})
		request.Metrics = []api.Metric{api.Conversions}
		return request
	}
	all := queryRequestRange("2026-10-04", "2026-10-07", []string{"goal"}, nil)
	all.Metrics = []api.Metric{api.Conversions}
	for name, tt := range map[string]struct {
		engine                      *query.Engine
		firstRefused, secondRefused bool
		allRefused                  bool
	}{
		"renamed": {changed(func(goals revenueGoalLookup) revenueGoalLookup { goals[0].Name = "Order"; return goals }), false, false, false},
		"edited":  {changed(func(goals revenueGoalLookup) revenueGoalLookup { goals[0].Value = "signup"; return goals }), true, false, true},
		"added": {changed(func(goals revenueGoalLookup) revenueGoalLookup {
			return append(goals, platformgoals.Goal{ID: 9, SiteID: 1, Kind: "event", Match: "exact", Value: "signup"})
		}), false, false, true},
		"deleted": {changed(func(goals revenueGoalLookup) revenueGoalLookup { return goals[:5] }), false, false, true},
	} {
		if got := refused(tt.engine, goal(1, "2026-10-04")); got != tt.firstRefused {
			t.Errorf("%s: goal 1 refused: %v", name, got)
		}
		if got := refused(tt.engine, goal(2, "2026-10-04")); got != tt.secondRefused {
			t.Errorf("%s: goal 2 refused: %v", name, got)
		}
		if got := refused(tt.engine, all); got != tt.allRefused {
			t.Errorf("%s: all goals refused: %v", name, got)
		}
		if refused(tt.engine, goal(1, "2026-10-06")) {
			t.Errorf("%s: refused where the visits are there", name)
		}
	}
}

func TestDetailTotalsOfTheComparison(t *testing.T) {
	pool := detailFixture(t)
	removeDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-04", "2026-10-05")
	engine := detailEngine(t, pool, detailGoals)
	for by, available := range map[string]bool{"channel": true, "prop:plan": false} {
		request := queryRequestRange("2026-10-06", "2026-10-07", []string{by}, nil)
		request.Metrics, request.Compare = []api.Metric{api.Visitors}, ptr(api.PreviousPeriod)
		response := mustQuery(t, engine, request)
		if (response.Comparison != nil) != available || (response.Meta.ComparisonAvailableFrom == nil) != available {
			t.Errorf("%s: comparison %v, available from %v", by, response.Comparison, response.Meta.ComparisonAvailableFrom)
		}
	}
}

func TestWriteDetailTotalsNeedsTheVisits(t *testing.T) {
	pool := detailFixture(t)
	engine := detailEngine(t, pool, detailGoals)
	removeDetails(t, pool, engine, "2026-10-05")
	write := func(written string) error {
		_, err := engine.WriteDetailTotals(context.Background(), 1, day(written))
		return err
	}
	if err := write("2026-10-05"); !errors.Is(err, query.ErrFinalTotals) {
		t.Errorf("a day whose visits are removed: %v", err)
	}
	if err := write("2026-10-07"); err == nil || !strings.Contains(err.Error(), "is not closed") {
		t.Errorf("an open day: %v", err)
	}
	// Totals that are missing are an error, never a zero.
	detailExec(t, pool, `delete from detail_totals_day`)
	request := queryRequestRange("2026-10-05", "2026-10-06", []string{"event"}, nil)
	request.Metrics = []api.Metric{api.Events}
	if response, err := detailEngine(t, pool, detailGoals).Query(context.Background(), request); err == nil {
		t.Errorf("without totals: %v", response.Rows)
	}
}

// Writing takes seconds on a big day. Meanwhile days are closed and late events are stored,
// which both need the lock of the job that closes days, and a second writer waits.
func TestWriteDetailTotalsDoesNotStopClosing(t *testing.T) {
	pool := detailFixture(t)
	engine := detailEngine(t, pool, detailGoals)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	closing, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(context.Background())
	if err := closer.LockRollupRefresh(ctx, closing); err != nil {
		t.Fatal(err)
	}
	version, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-05"))
	if err != nil {
		t.Fatalf("while a day is closed: %v", err)
	}
	if err := closing.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Closing the day again makes the rows out of date, and the version says so.
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day("2026-10-05")); err != nil {
		t.Fatal(err)
	}
	var now int
	if err := pool.QueryRow(ctx, `select version from day_close where day='2026-10-05'`).Scan(&now); err != nil || now == version {
		t.Errorf("version %d after closing again, %v, want another than %d", now, err, version)
	}

	// Two at once leave each row once.
	detailExec(t, pool, `truncate detail_totals_day`)
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-05"))
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	var rows, different int
	if err := pool.QueryRow(ctx, `select count(*), count(distinct (kind,currency,key)) from detail_totals_day`).Scan(&rows, &different); err != nil || rows == 0 || rows != different {
		t.Errorf("%d rows, %d different, %v", rows, different, err)
	}
}

// Every reason not to mark a day, one at a time, and that the day is marked without it.
func TestMarkDetailsRemovedNeedsFinalTotals(t *testing.T) {
	pool := detailFixture(t)
	ctx := context.Background()
	detailExec(t, pool, `insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`)
	detailExec(t, pool, `insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'detail000001','Detail','UTC',30),(2,1,'detail000002','Other','UTC',30)`)
	engine := detailEngine(t, pool, detailGoals)
	version, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-05"))
	if err != nil {
		t.Fatal(err)
	}
	mark := func(version int) error {
		return closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, day("2026-10-05"), version, closer.Marker{By: "test"})
	}
	const purge = `insert into data_purge_requests(id,site_id,from_day,to_day,source,country,requested_by,status) overriding system value values (1,%d,'2026-10-01','2026-10-01','x','','user:1','%s')`
	const purged = `insert into data_purge_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts) values (1,1,'2026-10-05',1,now(),now())`
	const erasure = `insert into profile_erasure_requests(id,site_id,profile_id,external_hash,requested_by,status) overriding system value values (1,1,1,sha256('x'),'user:1','%s')`
	const erased = `insert into profile_erasure_sessions(request_id,session_id,local_day,visitor_id,first_ts,last_ts) values (1,1,'2026-10-05',1,now(),now())`
	const forget = `delete from data_purge_requests; delete from profile_erasure_requests`
	type change struct{ do, undo string }
	current, older := query.CurrentRollupLayout().Version(), "older"
	state := func(layout, pending, day string, site int) change {
		return change{fmt.Sprintf(`update rollup_state set layout_version='%[1]s', pending_layout_version=nullif('%[2]s',''), backfill_mode=case when '%[2]s'<>'' then 'full' end,
			last_processed_day=nullif('%[3]s','')::date, last_processed_site_id=nullif(%[4]d,-1)`, layout, pending, day, site),
			`update rollup_state set layout_version='` + current + `', pending_layout_version=null, backfill_mode=null, last_processed_day=null, last_processed_site_id=null`}
	}
	refused := map[string]change{
		"backfill has not begun":     state(older, "", "", -1),
		"backfill at the start":      state(older, current, "", -1),
		"backfill a day before":      state(older, current, "2026-10-04", 9),
		"backfill a site before":     state(older, current, "2026-10-05", 0),
		"backfill of a newer server": state(current, "newer", "2026-10-06", 1),
		"no backfill ever":           {`update rollup_state set layout_version=null`, `update rollup_state set layout_version='` + current + `'`},
		"waits to be closed again":   {`insert into dirty_day(site_id,day,reason) values (1,'2026-10-05','late_event')`, `delete from dirty_day`},
		"failed purge":               {fmt.Sprintf(purge, 1, "failed") + ";" + purged, forget},
		"failed erasure":             {fmt.Sprintf(erasure, "failed") + ";" + erased, forget},
		"no rollup":                  {`update rollup_day set site_id=9 where day='2026-10-05'`, `update rollup_day set site_id=1 where site_id=9`},
		"rollup":                     {`update rollup_day set visits=visits+1`, `update rollup_day set visits=visits-1`},
		"stored totals":              {`update detail_totals_day set pageviews=pageviews+1`, `update detail_totals_day set pageviews=pageviews-1`},
		"no stored totals":           {`update detail_totals_day set site_id=9`, `update detail_totals_day set site_id=1`},
		"a visit less":               {`update sessions_closed set site_id=9 where day='2026-10-05' and session_id=501`, `update sessions_closed set site_id=1 where site_id=9`},
		"a raw visit not counted":    {`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values (1,30,'2026-10-05','2026-10-05 10:00Z',7,77777,0)`, `delete from events where session_id=77777`},
		"a raw event not counted":    {`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values (1,30,null,'2026-10-05 10:00Z',7,77777,1)`, `delete from events where session_id=77777`},
		"not closed":                 {`update day_close set status='open' where day='2026-10-05'`, `update day_close set status='done'`},
	}
	for _, status := range []string{"pending", "running", "settling"} {
		refused[status+" purge"] = change{fmt.Sprintf(purge, 1, status), forget}
		refused[status+" erasure"] = change{fmt.Sprintf(erasure, status), forget}
	}
	for name, change := range refused {
		for _, sql := range strings.Split(change.do, ";") {
			detailExec(t, pool, sql)
		}
		if err := mark(version); !errors.Is(err, closer.ErrTotalsNotFinal) {
			t.Errorf("%s: %v", name, err)
		}
		for _, sql := range strings.Split(change.undo, ";") {
			detailExec(t, pool, sql)
		}
	}
	if err := mark(version - 1); !errors.Is(err, closer.ErrTotalsNotFinal) {
		t.Errorf("an earlier version: %v", err)
	}
	// What does not touch the visits of this day is no reason: a purge or an erasure that failed
	// with visits of other days, and one of another project.
	detailExec(t, pool, state(older, current, "2026-10-05", 1).do) // the backfill is past this day
	detailExec(t, pool, fmt.Sprintf(purge, 1, "failed"))
	detailExec(t, pool, fmt.Sprintf(erasure, "failed"))
	detailExec(t, pool, strings.Replace(purged, "2026-10-05", "2026-10-03", 1))
	detailExec(t, pool, strings.Replace(erased, "2026-10-05", "2026-10-07", 1))
	detailExec(t, pool, strings.Replace(fmt.Sprintf(purge, 2, "running"), "(1,2,", "(2,2,", 1))
	if err := mark(version); err != nil {
		t.Errorf("nothing speaks against it: %v", err)
	}
	if err := mark(version + 1); !errors.Is(err, closer.ErrTotalsNotFinal) {
		t.Errorf("a marked day: %v", err)
	}
}

// A mark changes no answer of a project with an import. Which numbers show on a day, imported
// or own ones, is the same before the mark, after it and without the single visits. A late raw
// row changes nothing on a marked day.
func TestMarkedDaysAndImportedNumbers(t *testing.T) {
	const raw = `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values (1,30,%s,$1::date+interval '10 hours',1,1,2)`
	for _, test := range []struct {
		name, insert string // insert has the day as $1
		visits       float64
	}{
		{"the end of a visit from the day before", `insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values (1,$1,1,1,1,'p',1,1)`, 500},
		{"an old raw row without a local day", fmt.Sprintf(raw, "null"), 500},
		{"a raw row", fmt.Sprintf(raw, "$1::date"), 0},
		{"a raw session", `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values (1,30,1,1,$1::date+interval '10 hours',$1::date+interval '10 hours',$1)`, 0},
		{"a custom event", `insert into custom_closed(site_id,day,session_id,visitor_id,name_id,path_id) values (1,$1,1,1,201,1)`, 0},
		{"a rollup without visits", `insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n) values (1,$1,0,0,0,0,0,0,0,0)`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := detailFixture(t)
			ctx := context.Background()
			engine := detailEngine(t, pool, detailGoals)
			ensureSiteRowForImport(t, pool)
			detailExec(t, pool, `insert into day_close(site_id,day,status,version) values (1,'2026-10-02','done',1),(1,'2026-10-03','done',1)`)
			detailExec(t, pool, `insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values (1,'2026-10-03',2,1,1,'p',1,1)`) // so that it can be marked
			detailExec(t, pool, test.insert, "2026-10-03")
			importID := insertImport(t, pool, "completed")
			for _, imported := range []string{"2026-10-02", "2026-10-03", "2026-10-05"} {
				insertImportedDay(t, pool, importID, imported, 500, 500, 500, 0, 0)
				insertImportedDimension(t, pool, importID, imported, panelimports.DimSource, "Google", 400, 400, 400, 0, 0, 0)
			}
			answers := func() string {
				t.Helper()
				engine.InvalidateSite(1)
				all := ""
				for _, dimensions := range [][]string{nil, {"time"}, {"source"}} {
					all += answerOf(t, mustQuery(t, engine, queryRequestRange("2026-10-02", "2026-10-05", dimensions, nil))) + "\n"
				}
				return all
			}
			engine.InvalidateSite(1)
			if got := mustQuery(t, engine, queryRequestRange("2026-10-03", "2026-10-03", nil, nil)).Totals["visits"]; got != test.visits {
				t.Fatalf("%v visits, want %v", got, test.visits)
			}
			if got := mustQuery(t, engine, queryRequestRange("2026-10-02", "2026-10-02", nil, nil)).Totals["visits"]; got != 500 {
				t.Fatalf("%v visits on the day without anything, want 500", got)
			}
			before := answers()
			for _, date := range []string{"2026-10-03", "2026-10-05"} {
				if _, err := engine.WriteDetailTotals(ctx, 1, day(date)); err != nil {
					t.Fatal(err)
				}
				if differ, _, err := engine.CompareReports(ctx, 1, day(date)); err != nil || len(differ) > 0 {
					t.Errorf("%s: %v differ, %v", date, differ, err)
				}
			}
			markDetails(t, pool, engine, "2026-10-03", "2026-10-05")
			if after := answers(); after != before {
				t.Errorf("after the mark:\n%s\nbefore:\n%s", after, before)
			}
			detailExec(t, pool, fmt.Sprintf(raw, "$1::date"), "2026-10-03")
			if after := answers(); after != before {
				t.Errorf("after a late raw row:\n%s\nbefore:\n%s", after, before)
			}
			for _, table := range []string{"sessions_closed", "custom_closed", "verified_page_sessions", "events", "sessions"} {
				column := map[bool]string{true: "coalesce(local_day,(ts at time zone 'UTC')::date)", false: "day"}[table == "events"]
				if table == "sessions" {
					column = "local_day"
				}
				detailExec(t, pool, `delete from `+table+` where `+column+` in ('2026-10-03','2026-10-05')`)
			}
			if after := answers(); after != before {
				t.Errorf("after the deletion:\n%s\nbefore:\n%s", after, before)
			}
			// A day with nothing cannot be marked: it has nothing to delete.
			version, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-02"))
			if err != nil {
				t.Fatal(err)
			}
			if err := closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, day("2026-10-02"), version, closer.Marker{By: "test"}); !errors.Is(err, closer.DayEmpty) {
				t.Errorf("mark a day without anything: %v", err)
			}
		})
	}
}

// The stored totals of a day without visits have to say so.
func TestStoredTotalsOfADayWithoutVisits(t *testing.T) {
	pool := detailFixture(t)
	ctx := context.Background()
	engine := detailEngine(t, pool, detailGoals)
	detailExec(t, pool, `insert into day_close(site_id,day,status,version) values (1,'2026-10-03','done',1)`)
	detailExec(t, pool, `insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values (1,'2026-10-03',1,1,1,'p',1,1)`)
	version, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-03"))
	if err != nil {
		t.Fatal(err)
	}
	mark := func() error {
		return closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, day("2026-10-03"), version, closer.Marker{By: "test"})
	}
	detailExec(t, pool, `update detail_totals_day set visits=1 where day='2026-10-03'`)
	if err := mark(); !errors.Is(err, closer.StoredDiffer) {
		t.Errorf("with other stored totals: %v", err)
	}
	detailExec(t, pool, `update detail_totals_day set visits=0 where day='2026-10-03'`)
	if err := mark(); err != nil {
		t.Error(err)
	}
}

// Names beyond the limit share one row, in which each visitor and visit counts once.
func TestDetailTotalsLimitTheNames(t *testing.T) {
	pool := detailFixture(t)
	t.Cleanup(query.SetTotalsNames(3))
	// The visits with "201" or "signup" on the 5th, which are not the two names with the most.
	var events, visitors, visits, terms float64
	if err := pool.QueryRow(context.Background(), `select
		(select count(*) from custom_closed where day='2026-10-05' and name_id in (202,204)),
		(select count(distinct visitor_id) from custom_closed where day='2026-10-05' and name_id in (202,204)),
		(select count(*) from sessions_closed where day='2026-10-05'),
		(select count(*) from sessions_closed where day='2026-10-05' and utm_term_id<>0)`).Scan(&events, &visitors, &visits, &terms); err != nil {
		t.Fatal(err)
	}
	removeDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-05")
	engine := detailEngine(t, pool, detailGoals)
	ask := func(by string, metrics ...api.Metric) (map[string]map[string]any, api.QueryResponse) {
		request := queryRequestRange("2026-10-05", "2026-10-05", []string{by}, nil)
		request.Metrics = metrics
		response := mustQuery(t, engine, request)
		rows := map[string]map[string]any{}
		for _, row := range response.Rows {
			rows[row[by].(string)] = row
		}
		return rows, response
	}
	rows, response := ask("event", api.Events, api.Visitors)
	if len(rows) != 3 || rows["purchase"]["events"] != 24.0 || rows["old event"]["events"] != 8.0 || rows["Other"]["events"] != events || rows["Other"]["visitors"] != visitors {
		t.Errorf("%v; want purchase, old event and Other with %v events of %v visitors", response.Rows, events, visitors)
	}
	if response.Meta.NamesGrouped == nil || !*response.Meta.NamesGrouped {
		t.Error("the answer does not say that names share a row")
	}
	if _, manifest := exportFiles(t, pool, "2026-10-04", "2026-10-06"); !manifest.NamesGrouped {
		t.Error("the export does not say it")
	}
	if _, manifest := exportFiles(t, pool, "2026-10-06", "2026-10-06"); manifest.NamesGrouped {
		t.Error("the export says it for a day with its visits")
	}
	before := queryRequestRange("2026-10-06", "2026-10-06", []string{"event"}, nil)
	before.Metrics, before.Compare = []api.Metric{api.Events}, ptr(api.PreviousPeriod)
	if response := mustQuery(t, engine, before); response.Meta.NamesGrouped == nil {
		t.Error("nothing says it of the comparison")
	}
	before.Compare = nil
	if response := mustQuery(t, engine, before); response.Meta.NamesGrouped != nil {
		t.Error("a day with its visits has no names that share a row")
	}
	if rows, response = ask("utm_term", api.Visits); response.Meta.NamesGrouped != nil || len(rows) != 2 || rows["shoes"]["visits"].(float64)+rows["old term"]["visits"].(float64) != terms {
		t.Errorf("two names have no need to share a row: %v", response.Rows)
	}
	if _, response = ask("channel", api.Visits); response.Meta.NamesGrouped != nil || len(response.Rows) < 4 || response.Totals["visits"] != visits {
		t.Errorf("channels are not names: %v, %v", response.Rows, response.Totals)
	}
}

// One project waits neither for the totals of another nor for its erase.
func TestWriteDetailTotalsLocksOneProject(t *testing.T) {
	pool := detailFixture(t)
	engine := detailEngine(t, pool, detailGoals)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	if _, err := other.Exec(ctx, `select pg_advisory_xact_lock($1,2)`, retention.TotalsLockClass); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, `insert into detail_totals_day select (jsonb_populate_record(null::detail_totals_day, to_jsonb(rollup) || '{"site_id":2,"kind":"total","currency":"","key":"","grouped":false,"exits":0,"engaged_n":0,"events":0,"converted":0,"revenue_micros":0,"revenue_events":0}')).* from rollup_day rollup where day='2026-10-05'`); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-05")); err != nil {
		t.Errorf("while another project is written: %v", err)
	}

	// The erase of project 2 waits for its writer, and then finds what that has written.
	erased := make(chan error, 1)
	go func() { erased <- retention.Erase(ctx, pool, 2, 100, 0) }()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_locks where locktype='advisory' and not granted and classid=$1 and objid=2
			and database=(select oid from pg_database where datname=current_database()))`, retention.TotalsLockClass).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-erased; err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from detail_totals_day where site_id=2`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows of the erased project are left, %v", left, err)
	}
	// Tests of other packages take such locks in this database too, but not for long.
	for held := 1; held > 0; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `select count(*) from pg_locks where locktype='advisory' and classid=$1 and objid in (1,2)
			and database=(select oid from pg_database where datname=current_database())`, retention.TotalsLockClass).Scan(&held); err != nil {
			t.Fatalf("a lock is left: %v", err)
		}
	}
}

func TestDeleteUnmarkedTotals(t *testing.T) {
	pool := detailFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	engine := detailEngine(t, pool, detailGoals)
	markDetails(t, pool, engine, "2026-10-04")
	version, err := engine.WriteDetailTotals(ctx, 1, day("2026-10-05"))
	if err != nil {
		t.Fatal(err)
	}
	detailExec(t, pool, `insert into detail_totals_day select (jsonb_populate_record(t, '{"site_id":2}')).* from detail_totals_day t where day='2026-10-05' and kind='total'`)
	days := func() (list string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select string_agg(distinct site_id||' '||day, ', ') from detail_totals_day`).Scan(&list); err != nil {
			t.Fatal(err)
		}
		return list
	}

	// Both the marking and the delete wait for whoever has the lock of the project. The
	// marking does not make those wait who close days.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1,1)`, retention.TotalsLockClass); err != nil {
		t.Fatal(err)
	}
	for name, wait := range map[string]func(context.Context) error{
		"delete": func(ctx context.Context) error { return closer.DeleteUnmarkedTotals(ctx, pool, 1) },
		"mark": func(ctx context.Context) error {
			return closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, day("2026-10-05"), version, closer.Marker{By: "test"})
		},
	} {
		short, stop := context.WithTimeout(ctx, time.Second)
		done := make(chan error, 1)
		go func() { done <- wait(short) }()
		time.Sleep(200 * time.Millisecond)
		if err := pgx.BeginFunc(short, pool, func(tx pgx.Tx) error { return closer.LockRollupRefresh(short, tx) }); err != nil {
			t.Errorf("%s holds up the closing of days: %v", name, err)
		}
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s did not wait: %v", name, err)
		}
		stop()
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := days(); got != "1 2026-10-04, 1 2026-10-05, 2 2026-10-05" {
		t.Fatalf("stored totals of %s", got)
	}
	if err := closer.DeleteUnmarkedTotals(ctx, pool, 1); err != nil {
		t.Fatal(err)
	}
	if got := days(); got != "1 2026-10-04, 2 2026-10-05" {
		t.Errorf("stored totals of %s; want the marked day and the other project", got)
	}
	if err := closer.MarkDetailsRemoved(ctx, pool, query.CurrentRollupLayout(), 1, day("2026-10-05"), version, closer.Marker{By: "test"}); !errors.Is(err, closer.ErrTotalsNotFinal) {
		t.Errorf("mark a day without stored totals: %v", err)
	}
}
