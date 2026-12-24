package query

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/db"
	platformgoals "supermetry/internal/platform/goals"
	"supermetry/internal/rawclass"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/writer"
)

// classReports runs every kind of report on raw rows. The answers are JSON.
func classReports(t *testing.T, engine *Engine, siteID int32, from, to string) map[string]string {
	t.Helper()
	ctx := context.Background()
	answers := map[string]string{}
	add := func(name string, answer any, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		text, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		answers[name] = string(text)
	}
	start, end := dateForTest(from), dateForTest(to)
	is := func(dimension, value string) []api.Filter {
		return []api.Filter{{Dimension: dimension, Operator: api.Is, Values: []string{value}}}
	}
	var cohort int64
	definition := api.CohortDefinition{Match: "all", WindowDays: 90, Conditions: []api.CohortCondition{{Type: "event", Name: ptr("purchase")}}}
	raw, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.pool.QueryRow(ctx, `insert into cohorts(site_id,name,definition)
		values (1,'c'||(select count(*) from cohorts),$1) returning id`, raw).Scan(&cohort); err != nil {
		t.Fatal(err)
	}
	if siteID == 1 {
		filters := map[string][]api.Filter{
			"all": nil, "page": is("page", "/"), "event": is("event", "purchase"), "property": is("prop:plan", "pro"),
			"event goal": is("goal_id", "1"), "page goal": is("goal_id", "2"), "scroll goal": is("goal_id", "3"),
			"cohort": is("cohort", strconv.FormatInt(cohort, 10)), "source": is("source", "google"),
		}
		for name, filter := range filters {
			for _, dimension := range []string{"", "page", "source", "event", "goal", "hour"} {
				if name != "all" && dimension != "" && dimension != "goal" {
					continue
				}
				request := rawQuery(from, to)
				request.Metrics = []api.Metric{api.Visitors, api.Visits, api.Pageviews, api.ScrollDepth, api.EngagementTime}
				if dimension == "event" || dimension == "goal" {
					request.Metrics = []api.Metric{api.Visitors, api.Conversions}
				}
				if dimension != "" {
					request.Dimensions = &[]string{dimension}
				}
				if filter != nil {
					request.Filters = &filter
				}
				answer, err := engine.WithForcedRoute(RouteHot).Query(ctx, request)
				add("query "+name+" by "+dimension, answer, err)
			}
			if name == "all" || name == "event" || name == "page" {
				answer, err := engine.Retention(ctx, api.RetentionRequest{SiteId: 1, DateRange: rawRange(from, to), Interval: api.RetentionDay, Filters: &filter})
				add("retention "+name, answer, err)
			}
			if name != "cohort" && !strings.HasSuffix(name, "goal") { // the visit list has no such filters
				answer, err := engine.Sessions(ctx, 1, api.ListSessionsParams{From: openapi_types.Date{Time: start}, To: openapi_types.Date{Time: end}}, filter)
				add("visits "+name, answer, err)
			}
		}
	}
	steps := []api.FunnelStep{{Type: api.Page, Match: "exact", Value: "/"}, {Type: api.Event, Match: "exact", Value: "purchase"}}
	for _, window := range []api.FunnelRequestWindow{api.FunnelWindowSession, "7d"} {
		answer, err := engine.Funnel(ctx, api.FunnelRequest{SiteId: siteID, DateRange: rawRange(from, to), Steps: steps, Window: &window})
		add("funnel "+string(window), answer, err)
	}
	journey, err := engine.Journey(ctx, api.JourneyRequest{SiteId: siteID, DateRange: rawRange(from, to), Steps: 3, Limit: 10})
	add("journey", journey, err)
	vitals, err := engine.Vitals(ctx, api.VitalsRequest{SiteId: siteID, DateRange: rawRange(from, to)})
	add("vitals", vitals, err)
	events, err := engine.Events(ctx, api.EventExploreRequest{SiteID: siteID, From: start, To: end, Limit: 100})
	add("events", events, err)
	properties, err := engine.Properties(ctx, api.PropertyExploreRequest{SiteID: siteID, From: start, To: end})
	add("properties", properties, err)
	users, err := engine.PowerUsers(ctx, siteID, start, end, "", 1, 0)
	add("power users", users, err)
	evaluation, err := engine.EvaluateCohort(ctx, siteID, 0, &definition, 5, true)
	add("cohort", evaluation, err)
	revenue, err := engine.RevenueReport(ctx, siteID, RevenueReportRequest{From: start, To: end, Dimension: RevenueByCountry})
	add("revenue", revenue, err)
	first, err := engine.firstNativeDay(ctx, siteID, mustClasses(t, engine, siteID))
	add("first day", first, err)
	return answers
}

func ptr[T any](value T) *T { return &value }

func mustClasses(t *testing.T, engine *Engine, siteID int32) []int16 {
	t.Helper()
	site, _ := engine.registry.Site(siteID)
	classes, err := engine.rawClasses(context.Background(), site)
	if err != nil {
		t.Fatal(err)
	}
	return classes
}

// compareClasses checks that the reports answer the same as when they read the
// partitions of all classes.
func compareClasses(t *testing.T, engine *Engine, siteID int32, from, to string, want ...int16) map[string]string {
	t.Helper()
	got := classReports(t, engine, siteID, from, to)
	all := *engine
	all.allClasses = true
	for name, answer := range classReports(t, &all, siteID, from, to) {
		if got[name] != answer {
			t.Errorf("%s differs:\n with the classes %s\n with all        %s", name, got[name], answer)
		}
	}
	classes := mustClasses(t, engine, siteID)
	for _, class := range want { // other tests of this process may have noted more
		if !slices.Contains(classes, class) {
			t.Errorf("read classes %v, want %v", classes, want)
		}
	}
	return got
}

type classGoals map[int32][]platformgoals.Goal

func (g classGoals) Goals(siteID int32) []platformgoals.Goal { return g[siteID] }

type classRegistry struct{ sites []sites.Site }

func (r *classRegistry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (r *classRegistry) All() []sites.Site                    { return r.sites }
func (r *classRegistry) Site(id int32) (sites.Site, bool) {
	for _, site := range r.sites {
		if site.ID == id {
			return site, true
		}
	}
	return sites.Site{}, false
}

func TestReportsAnswerTheSameWithTheirClassesOnly(t *testing.T) {
	const from, to = "2026-10-25", "2026-10-31"
	for name, tt := range map[string]struct {
		classes string
		current db.RetentionClass
		want    []int16
	}{
		"one class":              {"30", 30, []int16{30}},
		"after a longer setting": {"case when ts<'2026-10-28 07:00Z' then 7 else 90 end", 90, []int16{7, 90}},
		"after two changes":      {"case when ts<'2026-10-27' then 365 when ts<'2026-10-31' then 0 else 30 end", 30, []int16{30, 365, 0}},
		"forever":                {"0", -1, []int16{0}},
	} {
		t.Run(name, func(t *testing.T) {
			engine := setupRawSite(t, rawSite{first: from, last: to, classes: tt.classes, current: tt.current, now: at("2026-10-31 12:30"), skipJobs: true})
			site, _ := engine.registry.Site(1)
			empty := site
			empty.ID, empty.Retention = 2, 7
			engine.registry = &classRegistry{sites: []sites.Site{site, empty}}
			engine.SetGoalLookup(classGoals{1: {
				{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "purchase", Name: "a"},
				{ID: 2, SiteID: 1, Kind: "page", Match: "exact", Value: "/", Name: "b"},
				{ID: 3, SiteID: 1, Kind: "scroll", Match: "exact", Value: "/", ScrollThreshold: 1, Name: "c"},
			}})
			if _, err := engine.pool.Exec(context.Background(), `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,scroll_pct,engagement_ms)
				select site_id,retention_class,local_day,ts+interval '1 second',visitor_id,session_id,2,path_id,80,900 from events where kind=0`); err != nil {
				t.Fatal(err)
			}
			answers := compareClasses(t, engine, 1, from, to, tt.want...)
			if len(answers) < 25 {
				t.Errorf("only %d reports ran", len(answers))
			}
			for name, answer := range answers {
				if strings.Contains(name, "query") && !strings.Contains(answer, `"visitors":`) || strings.Contains(answer, `"rows":[],"totals":{}`) {
					t.Errorf("%s has nothing to compare: %s", name, answer)
				}
			}
			if !strings.Contains(answers["query scroll goal by "], `"visits":33`) || !strings.Contains(answers["cohort"], `"size":1`) {
				t.Errorf("the reports do not cover all 33 visits:\n%s\n%s", answers["query scroll goal by "], answers["cohort"])
			}
			compareClasses(t, engine, 2, from, to, 7) // a site without data
		})
	}
}

// The setting changes while the server runs and remembers the classes. Rows of
// both classes arrive afterwards: visits keep the class they began with.
func TestReportsSeeTheRowsOfAChangeOfRetention(t *testing.T) {
	const siteID, from, to = 1, "2026-10-25", "2026-10-31"
	engine := setupRawSite(t, rawSite{first: from, last: to, now: at("2026-10-31 12:30"), skipJobs: true})
	site, _ := engine.registry.Site(siteID)
	registry := &classRegistry{sites: []sites.Site{site}}
	engine.registry = registry
	engine.SetGoalLookup(classGoals{1: {{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "purchase", Name: "a"},
		{ID: 2, SiteID: 1, Kind: "page", Match: "exact", Value: "/", Name: "b"}, {ID: 3, SiteID: 1, Kind: "scroll", Match: "exact", Value: "/", ScrollThreshold: 1, Name: "c"}}})
	compareClasses(t, engine, siteID, from, to, 30)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	sessions := session.NewMemory(1, nil)
	w := writer.New(engine.pool, sessions, 100, 5*time.Millisecond, 5*time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	visit := func(visitor int64, class db.RetentionClass) {
		t.Helper()
		var before, after int
		count := func(n *int) {
			t.Helper()
			if err := engine.pool.QueryRow(ctx, `select (select count(*) from events)+(select count(*) from sessions)`).Scan(n); err != nil {
				t.Fatal(err)
			}
		}
		count(&before)
		hit := session.Hit{SiteID: siteID, Retention: class, TS: at("2026-10-31 12:10"), LocalDay: dateForTest(to), VisitorID: visitor, PathID: 1, Source: 1}
		if !w.Enqueue(writer.Event{Hit: hit, SessionID: sessions.Touch(hit).SessionID, Props: map[string]string{"plan": "new"}}) {
			t.Fatal("the writer refused the event")
		}
		for wait := time.Now().Add(20 * time.Second); after < before+2; count(&after) {
			if time.Now().After(wait) {
				t.Fatal("the rows did not arrive")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	registry.sites[0].Retention = db.Ret90
	compareClasses(t, engine, siteID, from, to, 30, 90) // before any new row
	visit(5001, db.Ret90)
	compareClasses(t, engine, siteID, from, to, 30, 90)
	visit(5002, db.Ret30)
	registry.sites[0].Retention = db.Ret365 // and once more, with rows only of 90
	answers := compareClasses(t, engine, siteID, from, to, 30, 90, 365)
	if got := answers["query all by "]; !strings.Contains(got, `"visits":35`) {
		t.Errorf("the reports do not have all 35 visits: %s", got)
	}
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// Rows of the open day from before a change of the retention stay in the visit
// list, in a visit and in the journeys, in both directions. The visit of 06:00
// began before the change; its events came after it.
func TestVisitsAndJourneysAfterAChangeOfRetention(t *testing.T) {
	const from, to = "2026-10-30", "2026-10-31"
	for name, tt := range map[string]struct{ before, after db.RetentionClass }{
		"longer":  {db.Ret30, db.Ret365},
		"shorter": {db.Ret365, db.Ret30},
		"forever": {db.Ret7, db.RetForever},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			current := tt.after
			if current == db.RetForever {
				current = -1
			}
			engine := setupRawSite(t, rawSite{first: from, last: to, current: current, now: at("2026-10-31 12:45"), skipJobs: true,
				classes: fmt.Sprintf("case when ts<'2026-10-31 07:00Z' then %d else %d end", tt.before, tt.after)})
			var id int64
			if err := engine.pool.QueryRow(ctx, `select session_id from sessions where start='2026-10-31 06:00Z'`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := engine.pool.Exec(ctx, `update events set retention_class=$2, props='{"plan":"pro"}' where session_id=$1`, id, int16(tt.after)); err != nil {
				t.Fatal(err)
			}
			day := openapi_types.Date{Time: dateForTest(to)}
			for name, filters := range map[string][]api.Filter{
				"all":      nil,
				"page":     {{Dimension: "page", Operator: api.Is, Values: []string{"/"}}},
				"event":    {{Dimension: "event", Operator: api.Is, Values: []string{"purchase"}}},
				"property": {{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}}}, // only the visit of 06:00
			} {
				want := 3
				if name == "property" {
					want = 1
				}
				list, err := engine.Sessions(ctx, 1, api.ListSessionsParams{From: day, To: day}, filters)
				if err != nil {
					t.Fatal(err)
				}
				if list.Total != want || len(list.Data) != want {
					t.Errorf("%s: %d visits, total %d, want %d", name, len(list.Data), list.Total, want)
				}
			}
			var ids []int64
			if err := engine.pool.QueryRow(ctx, `select array_agg(session_id) from sessions where local_day=$1`, dateForTest(to)).Scan(&ids); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				visit, err := engine.Session(ctx, 1, id)
				if err != nil {
					t.Fatalf("visit %d: %v", id, err)
				}
				if len(visit.Timeline) != 2 {
					t.Errorf("visit %d has %d events, want 2", id, len(visit.Timeline))
				}
			}
			journey, err := engine.Journey(ctx, api.JourneyRequest{SiteId: 1, DateRange: rawRange(to, to), Steps: 3, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if len(journey.Nodes) != 2 || journey.Nodes[0].Visitors != 3 {
				t.Errorf("journey = %+v, want 3 visitors", journey.Nodes)
			}
		})
	}
}

// What another process writes is seen when the memory of the classes ends.
func TestForgettingTheClasses(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-10-30", last: "2026-10-31", now: at("2026-10-31 12:30"), skipJobs: true})
	if got := mustClasses(t, engine, 1); len(got) == 0 {
		t.Fatal("no classes")
	}
	if _, err := engine.pool.Exec(context.Background(), `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values (1,7,'2026-10-31','2026-10-31 10:00Z',1,1,0)`); err != nil {
		t.Fatal(err)
	}
	rawclass.For(engine.pool).ForgetSite(1)
	if got := mustClasses(t, engine, 1); got[0] != 7 {
		t.Errorf("classes = %v, want 7 among them", got)
	}
}
