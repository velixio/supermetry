package query

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type vitalsRegistry struct{ site sites.Site }

func (r vitalsRegistry) ByPublicID(id string) (sites.Site, bool) {
	return r.site, id == r.site.PublicID
}
func (r vitalsRegistry) Site(id int32) (sites.Site, bool) { return r.site, id == r.site.ID }
func (r vitalsRegistry) All() []sites.Site                { return []sites.Site{r.site} }

func TestEngine_VitalsComputesP75RatingsAndBreakdown(t *testing.T) {
	pool, engine := setupVitals(t, db.Ret30)
	seedVitals(t, pool)
	if err := engine.dict.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	dimension := api.VitalsDimensionPage
	response, err := engine.Vitals(context.Background(), api.VitalsRequest{
		SiteId:    1,
		DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}},
		Dimension: &dimension,
	})
	if err != nil {
		t.Fatal(err)
	}

	assertVitalMetric(t, "lcp", response.Overall.Lcp, 3000, 5, .6, .2, .2)
	assertVitalMetric(t, "cls", response.Overall.Cls, 200, 5, .6, .2, .2)
	assertVitalMetric(t, "inp", response.Overall.Inp, 400, 5, .6, .2, .2)
	assertVitalMetric(t, "fcp", response.Overall.Fcp, 2100, 5, .6, .4, 0)
	assertVitalMetric(t, "ttfb", response.Overall.Ttfb, 1000, 5, .6, .4, 0)
	if len(response.Breakdown) != 2 || response.Breakdown[0].Value != "/" || response.Breakdown[1].Value != "/pricing" {
		t.Fatalf("breakdown = %+v", response.Breakdown)
	}
	assertVitalMetric(t, "page lcp", response.Breakdown[0].Lcp, 1750, 3, 1, 0, 0)
	if len(response.Timeseries) != 2 {
		t.Fatalf("timeseries = %+v", response.Timeseries)
	}
	assertVitalTrendMetric(t, "2026-10-06 lcp", response.Timeseries[0].Lcp, 1500, 1750, 1950, 2)
	assertVitalTrendMetric(t, "2026-10-07 lcp", response.Timeseries[1].Lcp, 3000, 4000, 4800, 3)
	assertVitalTrendMetric(t, "2026-10-07 cls", response.Timeseries[1].Cls, 200, 250, 290, 3)
	assertVitalTrendMetric(t, "2026-10-07 inp", response.Timeseries[1].Inp, 400, 500, 580, 3)
	assertVitalTrendMetric(t, "2026-10-07 fcp", response.Timeseries[1].Fcp, 2100, 2550, 2910, 3)
	assertVitalTrendMetric(t, "2026-10-07 ttfb", response.Timeseries[1].Ttfb, 1000, 1400, 1720, 3)

	filters := []api.Filter{{Dimension: "country", Operator: api.Is, Values: []string{"US"}}}
	filtered, err := engine.Vitals(context.Background(), api.VitalsRequest{
		SiteId:    1,
		DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}},
		Dimension: &dimension,
		Filters:   &filters,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Breakdown) != 1 || filtered.Breakdown[0].Value != "/" {
		t.Fatalf("filtered breakdown = %+v", filtered.Breakdown)
	}
	assertVitalMetric(t, "filtered lcp", filtered.Overall.Lcp, 1750, 3, 1, 0, 0)
	assertVitalTrendMetric(t, "filtered 2026-10-06 lcp", filtered.Timeseries[0].Lcp, 1500, 1750, 1950, 2)
	assertVitalTrendMetric(t, "filtered 2026-10-07 lcp", filtered.Timeseries[1].Lcp, 1500, 1500, 1500, 1)

	sharedFilters := []api.Filter{
		{Dimension: "entry", Operator: api.Is, Values: []string{"/"}},
		{Dimension: "event", Operator: api.Is, Values: []string{"signup"}},
		{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}},
	}
	shared, err := engine.Vitals(context.Background(), api.VitalsRequest{
		SiteId:    1,
		DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}},
		Filters:   &sharedFilters,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertVitalMetric(t, "shared-filter lcp", shared.Overall.Lcp, 1375, 2, 1, 0, 0)
}

// Each filter that a query knows either works or is refused with a reason.
func TestEngine_VitalsAnswersEveryFilter(t *testing.T) {
	pool, engine := setupVitals(t, db.Ret30)
	seedVitals(t, pool)
	names := []string{"goal_id", "cohort", "revenue_currency", "prop:plan"}
	for name := range validDimensions {
		names = append(names, name)
	}
	refused := map[string]bool{"cohort": true, "goal_id": true, "hour": true, "hour_of_day": true, "prop": true, "revenue_currency": true, "weekday": true}
	ask := func(filters ...api.Filter) error {
		dimension := api.VitalsDimensionPage
		_, err := engine.Vitals(context.Background(), api.VitalsRequest{
			SiteId:    1,
			DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}},
			Dimension: &dimension,
			Filters:   &filters,
		})
		return err
	}
	for _, name := range names {
		if !knownFilterDimension(name) {
			t.Fatalf("%s is not a filter", name)
		}
		for _, operator := range []api.FilterOperator{api.Is, api.IsNot, api.Contains, api.StartsWith} {
			filters := []api.Filter{{Dimension: name, Operator: operator, Values: []string{"1"}}}
			if name == "region" || name == "city" {
				filters = append(filters, api.Filter{Dimension: name, Operator: operator, Values: []string{"1", "US"}})
			}
			for _, filter := range filters {
				var input *api.QueryInputError
				if err := ask(filter); refused[name] != errors.As(err, &input) || !refused[name] && err != nil {
					t.Errorf("%s %s %v: error = %v, want refused = %v", name, operator, filter.Values, err, refused[name])
				}
			}
		}
	}
}

func TestEngine_VitalsFiltersByScreenSize(t *testing.T) {
	pool, engine := setupVitals(t, db.Ret30)
	seedVitals(t, pool)
	if _, err := pool.Exec(context.Background(), `update sessions set screen_bucket=case when session_id in (1,2) then 1 else 4 end`); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		operator api.FilterOperator
		value    string
		p75      float64
		samples  int64
	}{
		{api.Is, "mobile", 1750, 2},
		{api.IsNot, "mobile", 4000, 3},
		{api.Is, "desktop", 4000, 3},
	} {
		filters := []api.Filter{{Dimension: "screen_size", Operator: tt.operator, Values: []string{tt.value}}}
		response, err := engine.Vitals(context.Background(), api.VitalsRequest{
			SiteId:    1,
			DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}},
			Filters:   &filters,
		})
		if err != nil {
			t.Fatal(err)
		}
		if lcp := response.Overall.Lcp; lcp.P75 == nil || *lcp.P75 != tt.p75 || lcp.Samples != tt.samples {
			t.Errorf("screen_size %s %s: lcp = %+v, want p75 %v of %d", tt.operator, tt.value, lcp, tt.p75, tt.samples)
		}
	}
}

func TestEngine_VitalsIncludesSparseDays(t *testing.T) {
	pool, engine := setupVitals(t, db.Ret30)
	seedVitals(t, pool)
	response, err := engine.Vitals(context.Background(), api.VitalsRequest{
		SiteId: 1,
		DateRange: api.DateRange{
			From: openapi_types.Date{Time: vitalsDay("2026-10-05")},
			To:   openapi_types.Date{Time: vitalsDay("2026-10-07")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Timeseries) != 3 || response.Timeseries[0].Date.Time.Format(time.DateOnly) != "2026-10-05" {
		t.Fatalf("timeseries = %+v", response.Timeseries)
	}
	empty := response.Timeseries[0]
	if empty.Lcp.Samples != 0 || empty.Lcp.P50 != nil || empty.Lcp.P75 != nil || empty.Lcp.P95 != nil {
		t.Fatalf("empty day LCP = %+v", empty.Lcp)
	}
}

func TestEngine_VitalsDecodesDiagnosticBreakdowns(t *testing.T) {
	pool, engine := setupVitals(t, db.Ret30)
	seedVitals(t, pool)
	if err := engine.dict.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		dimension api.VitalsDimension
		want      []string
	}{
		{name: "country", dimension: api.VitalsDimensionCountry, want: []string{"US", "IN"}},
		{name: "browser", dimension: api.VitalsDimensionBrowser, want: []string{"Chrome", "Firefox"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response, err := engine.Vitals(context.Background(), api.VitalsRequest{
				SiteId:    1,
				DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}},
				Dimension: &tt.dimension,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(response.Breakdown) != len(tt.want) {
				t.Fatalf("breakdown = %+v, want values %v", response.Breakdown, tt.want)
			}
			for i, want := range tt.want {
				if response.Breakdown[i].Value != want {
					t.Fatalf("breakdown[%d].value = %q, want %q", i, response.Breakdown[i].Value, want)
				}
			}
		})
	}
}

func TestEngine_VitalsRejectsRangesOutsideRawRetention(t *testing.T) {
	_, engine := setupVitals(t, db.Ret7)
	_, err := engine.Vitals(context.Background(), api.VitalsRequest{
		SiteId: 1,
		DateRange: api.DateRange{
			From: openapi_types.Date{Time: vitalsDay("2026-09-01")},
			To:   openapi_types.Date{Time: vitalsDay("2026-10-07")},
		},
	})
	if err == nil || err.Error() != "Web Vitals are available only within the site's 7-day raw retention window" {
		t.Fatalf("Vitals() error = %v", err)
	}
}

func TestNormalizeVitalsRejectsInvalidRequests(t *testing.T) {
	site := sites.Site{ID: 1, TZ: time.UTC, Retention: db.Ret30}
	invalidDimension := api.VitalsDimension("source")
	revenueFilters := []api.Filter{{Dimension: "revenue_currency", Operator: api.Is, Values: []string{"USD"}}}
	tests := []struct {
		name string
		req  api.VitalsRequest
		want string
	}{
		{name: "missing date range", req: api.VitalsRequest{SiteId: 1}, want: "date_range.from and date_range.to are required"},
		{name: "unknown dimension", req: api.VitalsRequest{SiteId: 1, DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}}, Dimension: &invalidDimension}, want: `unknown dimension "source"`},
		{name: "revenue filter", req: api.VitalsRequest{SiteId: 1, DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-06")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}}, Filters: &revenueFilters}, want: "filter dimension \"revenue_currency\" is not meaningful for Web Vitals"},
		{name: "future range", req: api.VitalsRequest{SiteId: 1, DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-08")}, To: openapi_types.Date{Time: vitalsDay("2026-10-09")}}}, want: "date_range.to must not be after today in the site's timezone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := normalizeVitals(tt.req, site, vitalsDay("2026-10-08"))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("normalizeVitals() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestNormalizeVitalsCapsForeverRetentionTrendRange(t *testing.T) {
	request := api.VitalsRequest{SiteId: 1, DateRange: api.DateRange{
		From: openapi_types.Date{Time: vitalsDay("2025-10-07")},
		To:   openapi_types.Date{Time: vitalsDay("2026-10-08")},
	}}
	_, err := normalizeVitals(request, sites.Site{ID: 1, TZ: time.UTC, Retention: db.RetForever}, vitalsDay("2026-10-08"))
	if err == nil || err.Error() != "Web Vitals trends support at most 366 days per request" {
		t.Fatalf("normalizeVitals() error = %v", err)
	}
}

func TestNormalizeVitalsUsesSiteTimezoneAcrossDST(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	request := api.VitalsRequest{SiteId: 1, DateRange: api.DateRange{
		From: openapi_types.Date{Time: vitalsDay("2026-10-31")},
		To:   openapi_types.Date{Time: vitalsDay("2026-11-01")},
	}}
	normalized, err := normalizeVitals(request, sites.Site{ID: 1, TZ: location, Retention: db.Ret30}, time.Date(2026, 11, 2, 12, 0, 0, 0, location))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := normalized.fromTimestamp.UTC(), time.Date(2026, 10, 31, 4, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("from timestamp = %s, want %s", got, want)
	}
	if got, want := normalized.toTimestamp.UTC(), time.Date(2026, 11, 2, 5, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("to timestamp = %s, want %s", got, want)
	}
	if normalized.toTimestamp.Sub(normalized.fromTimestamp) != 49*time.Hour {
		t.Fatalf("DST range duration = %s, want 49h", normalized.toTimestamp.Sub(normalized.fromTimestamp))
	}
}

func TestEngine_VitalsBucketsRepeatedDSTHourBySiteDay(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, vitalsDay("2026-10-30"), vitalsDay("2026-11-03")); err != nil {
		t.Fatal(err)
	}
	dictionary := dict.New(pool)
	registry := vitalsRegistry{site: sites.Site{ID: 1, PublicID: "vitals", TZ: location, Retention: db.Ret30}}
	engine := identifiedEngine(pool, dictionary, registry)
	engine.now = func() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, location) }
	_, err = pool.Exec(ctx, `
insert into dict(kind,id,value) values (0,1,'/'),(7,10,'Web Vitals');
insert into events
  (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,props)
values
  (1,30,'2026-10-31','2026-10-31 04:00Z',1,1,1,10,1,'{"lcp":"1000"}'),
  (1,30,'2026-11-01','2026-11-01 05:30Z',2,2,1,10,1,'{"lcp":"2000"}'),
  (1,30,'2026-11-01','2026-11-01 06:30Z',3,3,1,10,1,'{"lcp":"3000"}'),
  (1,30,'2026-11-02','2026-11-02 05:00Z',4,4,1,10,1,'{"lcp":"9000"}')`)
	if err != nil {
		t.Fatal(err)
	}
	response, err := engine.Vitals(ctx, api.VitalsRequest{SiteId: 1, DateRange: api.DateRange{
		From: openapi_types.Date{Time: vitalsDay("2026-10-31")},
		To:   openapi_types.Date{Time: vitalsDay("2026-11-01")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Timeseries) != 2 {
		t.Fatalf("timeseries = %+v", response.Timeseries)
	}
	assertVitalTrendMetric(t, "Oct 31", response.Timeseries[0].Lcp, 1000, 1000, 1000, 1)
	assertVitalTrendMetric(t, "Nov 1 repeated hour", response.Timeseries[1].Lcp, 2500, 2750, 2950, 2)
}

func TestBuildVitalsSQLPrunesHotPartitions(t *testing.T) {
	req := normalizedVitals{
		siteID:         1,
		retentionClass: db.Ret30,
		from:           vitalsDay("2026-10-06"),
		to:             vitalsDay("2026-10-07"),
		fromTimestamp:  time.Date(2026, 10, 5, 18, 30, 0, 0, time.UTC),
		toTimestamp:    time.Date(2026, 10, 7, 18, 30, 0, 0, time.UTC),
	}
	querySQL, args, err := buildVitalsSQL(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"e.retention_class=", "e.ts>=", "e.ts<", "e.local_day between"} {
		if !strings.Contains(querySQL, fragment) {
			t.Errorf("SQL missing %q:\n%s", fragment, querySQL)
		}
	}
	if len(args) != 6 {
		t.Fatalf("args = %#v", args)
	}
}

func TestBuildVitalsSQLUsesSetBasedFilteredEvents(t *testing.T) {
	tests := []struct {
		name   string
		filter api.Filter
	}{
		{name: "property", filter: api.Filter{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}}},
		{name: "event", filter: api.Filter{Dimension: "event", Operator: api.Is, Values: []string{"signup"}}},
		{name: "goal", filter: api.Filter{Dimension: "goal", Operator: api.Is, Values: []string{"signup"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			querySQL, _, err := buildVitalsSQL(normalizedVitals{
				siteID: 1, retentionClass: db.Ret30,
				from: vitalsDay("2026-10-06"), to: vitalsDay("2026-10-07"),
				fromTimestamp: vitalsDay("2026-10-06"), toTimestamp: vitalsDay("2026-10-08"),
				filters: []api.Filter{tt.filter},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			compact := strings.NewReplacer(" ", "", "\n", "", "\t", "").Replace(strings.ToLower(querySQL))
			if strings.Contains(compact, "select1fromeventscewherece.site_id=e.site_id") {
				t.Fatalf("SQL contains per-vital correlated event access:\n%s", querySQL)
			}
			for _, fragment := range []string{"matched_filter_", "ce.retention_class=", "ce.local_daybetween", "ce.ts>=", "ce.ts<"} {
				if !strings.Contains(compact, fragment) {
					t.Errorf("SQL missing %q:\n%s", fragment, querySQL)
				}
			}
		})
	}
}

func TestEngine_VitalsFilteredQueriesMatchLegacyAcrossTiers(t *testing.T) {
	pool, engine := setupVitals(t, db.Ret30)
	seedVitals(t, pool)
	if err := engine.dict.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		day    string
		filter api.Filter
	}{
		{name: "closed property", day: "2026-10-06", filter: api.Filter{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}}},
		{name: "closed event", day: "2026-10-06", filter: api.Filter{Dimension: "event", Operator: api.Is, Values: []string{"signup"}}},
		{name: "closed goal", day: "2026-10-06", filter: api.Filter{Dimension: "goal", Operator: api.Is, Values: []string{"signup"}}},
		{name: "closed page", day: "2026-10-06", filter: api.Filter{Dimension: "page", Operator: api.Is, Values: []string{"/"}}},
		{name: "hot property crossing midnight", day: "2026-10-07", filter: api.Filter{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}}},
		{name: "hot event crossing midnight", day: "2026-10-07", filter: api.Filter{Dimension: "event", Operator: api.Is, Values: []string{"signup"}}},
		{name: "hot goal crossing midnight", day: "2026-10-07", filter: api.Filter{Dimension: "goal", Operator: api.Is, Values: []string{"signup"}}},
		{name: "hot page crossing midnight", day: "2026-10-07", filter: api.Filter{Dimension: "page", Operator: api.Is, Values: []string{"/"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filters := []api.Filter{tt.filter}
			req := api.VitalsRequest{
				SiteId: 1, DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay(tt.day)}, To: openapi_types.Date{Time: vitalsDay(tt.day)}},
				Filters: &filters,
			}
			normalized, err := normalizeVitals(req, engine.registry.(vitalsRegistry).site, engine.now())
			if err != nil {
				t.Fatal(err)
			}
			legacySQL, legacyArgs, err := buildLegacyVitalsSQL(normalized)
			if err != nil {
				t.Fatal(err)
			}
			legacy, err := scanVitalsMetrics(pool.QueryRow(context.Background(), legacySQL, legacyArgs...))
			if err != nil {
				t.Fatal(err)
			}
			got, err := engine.Vitals(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Overall, legacy) {
				t.Fatalf("new metrics differ from legacy: new=%+v legacy=%+v", got.Overall, legacy)
			}
		})
	}
}

func TestEngine_VitalsFilteredQueryTiming(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database timing guard in short mode")
	}
	if os.Getenv("SUPERMETRY_SKIP_PERFORMANCE_GUARDS") == "1" {
		t.Skip("performance guards run separately from parallel database packages")
	}
	pool, engine := setupVitals(t, db.Ret30)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
insert into dict(kind,id,value) values (0,1,'/'),(7,10,'Web Vitals'),(7,11,'signup');
insert into sessions
  (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,engagement_ms,bounce)
select 1,30,n,n,'2026-10-07 10:00Z'::timestamptz + n * interval '1 millisecond',
       '2026-10-07 10:01Z'::timestamptz + n * interval '1 millisecond','2026-10-07',1,1,1,6,0,false
from generate_series(1,3000) n;
insert into events
  (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,props)
select 1,30,'2026-10-07','2026-10-07 10:00Z'::timestamptz + n * interval '1 millisecond',n,n,1,10,1,
       '{"lcp":"2000","cls":"100","inp":"200"}'::jsonb
from generate_series(1,3000) n;
insert into events
  (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,props)
select 1,30,'2026-10-07','2026-10-07 10:00:10Z'::timestamptz + (n * 10 + x) * interval '1 millisecond',n,n,1,11,1,
       jsonb_build_object('plan',case when n <= 1500 then 'pro' else 'starter' end)
from generate_series(1,3000) n cross join generate_series(1,5) x;
insert into events
  (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,props)
select 1,30,'2026-10-07','2026-10-07 10:01Z'::timestamptz + n * interval '1 millisecond',n,n,1,11,1,
       jsonb_build_object('plan',case when n <= 1500 then 'pro' else 'starter' end)
from generate_series(1,2000) n;
analyze events;`)
	if err != nil {
		t.Fatal(err)
	}
	filters := []api.Filter{{Dimension: "prop:plan", Operator: api.Is, Values: []string{"pro"}}}
	dimension := api.VitalsDimensionPage
	req := api.VitalsRequest{
		SiteId: 1, DateRange: api.DateRange{From: openapi_types.Date{Time: vitalsDay("2026-10-07")}, To: openapi_types.Date{Time: vitalsDay("2026-10-07")}}, Filters: &filters, Dimension: &dimension,
	}
	if _, err := engine.Vitals(ctx, req); err != nil { // warm caches and prepared plans
		t.Fatal(err)
	}
	// Use the fastest warmed sample so a scheduler pause on a shared CI host does
	// not weaken or spuriously fail the 300 ms execution-time guard.
	best := time.Duration(1<<63 - 1)
	var got api.VitalsResponse
	for range 3 {
		started := time.Now()
		candidate, err := engine.Vitals(ctx, req)
		elapsed := time.Since(started)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed < best {
			best = elapsed
			got = candidate
		}
	}
	if got.Overall.Lcp.Samples != 1500 {
		t.Fatalf("LCP samples = %d, want 1500", got.Overall.Lcp.Samples)
	}
	if len(got.Breakdown) != 1 || got.Breakdown[0].Lcp.Samples != 1500 || len(got.Timeseries) != 1 || got.Timeseries[0].Lcp.Samples != 1500 {
		t.Fatalf("production-shape response = %+v", got)
	}
	// The production request intentionally returns totals, daily trends, and a
	// diagnostic breakdown in one response, each with the same filtered cohort.
	if best >= 300*time.Millisecond {
		t.Fatalf("filtered production-shape Web Vitals query best of 3 took %s, want under 300ms", best)
	}
}

// buildLegacyVitalsSQL preserves the former correlated-filter query so the
// set-based query can be checked against its observable results.
func buildLegacyVitalsSQL(req normalizedVitals) (string, []any, error) {
	builder := &sqlBuilder{}
	direct, session, special := splitVitalsFilters(req.filters)
	conditions, err := filterConditions(builder, direct, vitalsDimensionResolver("e", builder))
	if err != nil {
		return "", nil, err
	}
	sessionConditions, err := filterConditions(builder, session, vitalsSessionDimensionResolver("s"))
	if err != nil {
		return "", nil, err
	}
	if len(sessionConditions) > 0 {
		conditions = append(conditions, "exists (select 1 from sessions s where s.site_id=e.site_id and s.retention_class=e.retention_class and s.session_id=e.session_id"+andSQL(sessionConditions)+")")
	}
	for _, filter := range special {
		switch {
		case filter.Dimension == "event" || filter.Dimension == "goal":
			filter.Dimension = "event"
			matches, matchErr := filterConditions(builder, []api.Filter{filter}, customResolver("ce", builder))
			if matchErr != nil {
				return "", nil, matchErr
			}
			conditions = append(conditions, "exists (select 1 from events ce where ce.site_id=e.site_id and ce.retention_class=e.retention_class and ce.session_id=e.session_id and ce.kind=1 and "+matches[0]+")")
		case strings.HasPrefix(filter.Dimension, "prop:"):
			key := strings.TrimPrefix(filter.Dimension, "prop:")
			match, matchErr := textMatch(builder, "ce.props ->> "+builder.arg(key), filter)
			if matchErr != nil {
				return "", nil, matchErr
			}
			conditions = append(conditions, "exists (select 1 from events ce where ce.site_id=e.site_id and ce.retention_class=e.retention_class and ce.session_id=e.session_id and ce.kind=1 and ce.props ? "+builder.arg(key)+" and "+match+")")
		}
	}
	siteArg := builder.arg(req.siteID)
	retentionArg := builder.arg(req.retentionClass)
	fromArg := builder.arg(dateParam(req.from))
	toArg := builder.arg(dateParam(req.to))
	fromTimestampArg := builder.arg(req.fromTimestamp)
	toTimestampArg := builder.arg(req.toTimestamp)
	where := "e.site_id=" + siteArg + " and e.retention_class=" + retentionArg +
		" and e.ts>=" + fromTimestampArg + "::timestamptz and e.ts<" + toTimestampArg + "::timestamptz" +
		" and e.local_day between " + fromArg + "::date and " + toArg + "::date" +
		" and e.kind=1 and e.name_id in (select id from dict where kind=" + fmt.Sprint(dict.EventName) + " and value='" + webVitalsEventName + "')" + andSQL(conditions)
	return vitalsAggregateSQL(where), builder.args, nil
}

func vitalsAggregateSQL(where string) string {
	return `with raw_vitals as (
  select e.props->>'lcp' as lcp_raw,e.props->>'cls' as cls_raw,e.props->>'inp' as inp_raw,
         e.props->>'fcp' as fcp_raw,e.props->>'ttfb' as ttfb_raw
  from events e where ` + where + `
), parsed_vitals as (
  select case when length(lcp_raw) between 1 and 5 and lcp_raw ~ '^[0-9]+$' then lcp_raw::int end as lcp,
         case when length(cls_raw) between 1 and 5 and cls_raw ~ '^[0-9]+$' then cls_raw::int end as cls,
         case when length(inp_raw) between 1 and 5 and inp_raw ~ '^[0-9]+$' then inp_raw::int end as inp,
         case when length(fcp_raw) between 1 and 5 and fcp_raw ~ '^[0-9]+$' then fcp_raw::int end as fcp,
         case when length(ttfb_raw) between 1 and 5 and ttfb_raw ~ '^[0-9]+$' then ttfb_raw::int end as ttfb
  from raw_vitals
), vitals as (
  select case when lcp <= 60000 then lcp end as lcp,
         case when cls <= 10000 then cls end as cls,
         case when inp <= 60000 then inp end as inp,
         case when fcp <= 60000 then fcp end as fcp,
         case when ttfb <= 60000 then ttfb end as ttfb
  from parsed_vitals
)
select
  percentile_cont(0.75) within group (order by lcp) filter (where lcp is not null)::float8,
  count(lcp)::int8,
  coalesce(avg((lcp <= 2500)::int) filter (where lcp is not null),0)::float8,
  coalesce(avg((lcp > 2500 and lcp <= 4000)::int) filter (where lcp is not null),0)::float8,
  coalesce(avg((lcp > 4000)::int) filter (where lcp is not null),0)::float8,
  percentile_cont(0.75) within group (order by cls) filter (where cls is not null)::float8,
  count(cls)::int8,
  coalesce(avg((cls <= 100)::int) filter (where cls is not null),0)::float8,
  coalesce(avg((cls > 100 and cls <= 250)::int) filter (where cls is not null),0)::float8,
  coalesce(avg((cls > 250)::int) filter (where cls is not null),0)::float8,
  percentile_cont(0.75) within group (order by inp) filter (where inp is not null)::float8,
  count(inp)::int8,
  coalesce(avg((inp <= 200)::int) filter (where inp is not null),0)::float8,
  coalesce(avg((inp > 200 and inp <= 500)::int) filter (where inp is not null),0)::float8,
  coalesce(avg((inp > 500)::int) filter (where inp is not null),0)::float8,
  percentile_cont(0.75) within group (order by fcp) filter (where fcp is not null)::float8,
  count(fcp)::int8,
  coalesce(avg((fcp <= 1800)::int) filter (where fcp is not null),0)::float8,
  coalesce(avg((fcp > 1800 and fcp <= 3000)::int) filter (where fcp is not null),0)::float8,
  coalesce(avg((fcp > 3000)::int) filter (where fcp is not null),0)::float8,
  percentile_cont(0.75) within group (order by ttfb) filter (where ttfb is not null)::float8,
  count(ttfb)::int8,
  coalesce(avg((ttfb <= 800)::int) filter (where ttfb is not null),0)::float8,
  coalesce(avg((ttfb > 800 and ttfb <= 1800)::int) filter (where ttfb is not null),0)::float8,
  coalesce(avg((ttfb > 1800)::int) filter (where ttfb is not null),0)::float8
from vitals`
}

func setupVitals(t *testing.T, retention db.RetentionClass) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, vitalsDay("2026-10-01"), vitalsDay("2026-10-10")); err != nil {
		t.Fatal(err)
	}
	dictionary := dict.New(pool)
	registry := vitalsRegistry{site: sites.Site{ID: 1, PublicID: "vitals", TZ: time.UTC, Retention: retention}}
	engine := identifiedEngine(pool, dictionary, registry)
	engine.now = func() time.Time { return vitalsDay("2026-10-08") }
	return pool, engine
}

func seedVitals(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
insert into dict(kind,id,value) values
  (0,1,'/'),(0,2,'/pricing'),
  (7,10,'Web Vitals'),(7,11,'signup'),
  (9,20,'Chrome'),(9,21,'Firefox');
insert into day_close(site_id,day,status) values (1,'2026-10-06','done'),(1,'2026-10-07','pending');
insert into sessions
  (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,engagement_ms,bounce)
values
  (1,30,1,1,'2026-10-06 10:00Z','2026-10-06 10:00Z','2026-10-06',1,1,1,1,0,true),
  (1,30,2,2,'2026-10-06 11:00Z','2026-10-06 11:00Z','2026-10-06',2,2,1,1,0,true),
  (1,30,3,3,'2026-10-07 10:00Z','2026-10-07 10:00Z','2026-10-07',2,2,1,0,0,true),
  (1,30,4,4,'2026-10-07 11:00Z','2026-10-07 11:00Z','2026-10-07',2,2,1,0,0,true),
  (1,30,5,5,'2026-10-07 12:00Z','2026-10-07 12:00Z','2026-10-07',2,2,1,0,0,true),
  (1,30,6,6,'2026-10-07 13:00Z','2026-10-07 13:00Z','2026-10-07',2,2,1,0,0,true),
  (1,30,7,7,'2026-10-06 23:59Z','2026-10-07 00:01Z','2026-10-06',1,1,1,1,0,true);
insert into events
  (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,country,browser_id,device,props)
values
	  (1,30,'2026-10-06','2026-10-06 10:00Z',1,1,1,10,1,'US',20,0,'{"lcp":"1000","cls":"50","inp":"100","fcp":"900","ttfb":"300"}'),
	  (1,30,'2026-10-06','2026-10-06 11:00Z',2,2,1,10,1,'US',20,1,'{"lcp":"2000","cls":"100","inp":"200","fcp":"1700","ttfb":"700"}'),
	  (1,30,'2026-10-07','2026-10-07 10:00Z',3,3,1,10,2,'IN',21,0,'{"lcp":"3000","cls":"200","inp":"400","fcp":"2100","ttfb":"1000"}'),
	  (1,30,'2026-10-07','2026-10-07 11:00Z',4,4,1,10,2,'IN',21,1,'{"lcp":"5000","cls":"300","inp":"600","fcp":"3000","ttfb":"1800"}'),
	(1,30,'2026-10-07','2026-10-07 12:00Z',5,5,1,10,2,'IN',21,1,'{"lcp":"invalid"}'),
	(1,30,'2026-10-07','2026-10-07 13:00Z',6,6,1,10,2,'IN',21,1,'{"lcp":"999999999999999999999999999999"}'),
	(1,30,'2026-10-07','2026-10-07 13:01Z',6,6,1,10,2,'IN',21,1,'{"lcp":"NaN","cls":"Infinity","inp":"-1","fcp":"60001","ttfb":"bad"}'),
	(1,30,'2026-10-06','2026-10-06 10:00:01Z',1,1,1,11,1,'US',0,0,'{"plan":"pro"}'),
	(1,30,'2026-10-06','2026-10-06 11:00:01Z',2,2,1,11,2,'US',0,1,'{"plan":"starter"}'),
	(1,30,'2026-10-06','2026-10-06 23:59:30Z',7,7,1,11,1,'US',0,0,'{"plan":"pro"}'),
	(1,30,'2026-10-07','2026-10-07 00:01:00Z',7,7,1,10,1,'US',20,0,'{"lcp":"1500","cls":"75","inp":"150","fcp":"1200","ttfb":"500"}')`)
	if err != nil {
		t.Fatal(err)
	}
}

func assertVitalMetric(t *testing.T, name string, got api.VitalMetric, p75 float64, samples int64, good, needs, poor float64) {
	t.Helper()
	if got.P75 == nil || math.Abs(*got.P75-p75) > 1e-9 || got.Samples != samples || math.Abs(got.Good-good) > 1e-9 || math.Abs(got.NeedsImprovement-needs) > 1e-9 || math.Abs(got.Poor-poor) > 1e-9 {
		t.Fatalf("%s = %+v", name, got)
	}
}

func assertVitalTrendMetric(t *testing.T, name string, got api.VitalTrendMetric, p50, p75, p95 float64, samples int64) {
	t.Helper()
	if got.P50 == nil || got.P75 == nil || got.P95 == nil || math.Abs(*got.P50-p50) > 1e-9 || math.Abs(*got.P75-p75) > 1e-9 || math.Abs(*got.P95-p95) > 1e-9 || got.Samples != samples {
		t.Fatalf("%s = %+v", name, got)
	}
}

func vitalsDay(value string) time.Time {
	parsed, _ := time.Parse(time.DateOnly, value)
	return parsed
}
