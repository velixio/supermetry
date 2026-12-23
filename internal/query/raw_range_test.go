package query

import (
	"context"
	"errors"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type rawRangeOptions struct {
	zone      string
	created   string
	retention db.RetentionClass
	now       time.Time
}

// setupRawRange has a site with one session a day at 12:00Z from 2026-09-25 to
// 2026-10-30, each with one pageview and one 10 USD order by customer 1.
// Rows up to 2026-10-10 were written while the site kept data for 365 days,
// the later ones with 30 days.
func setupRawRange(t *testing.T, options rawRangeOptions) *Engine {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, dateForTest("2026-09-24"), dateForTest("2026-11-02")); err != nil {
		t.Fatal(err)
	}
	if options.zone == "" {
		options.zone = "UTC"
	}
	if options.created == "" {
		options.created = "2026-06-01"
	}
	location := mustLocation(t, options.zone)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`)
	exec(`insert into sites(id,org_id,public_id,name,timezone,retention_class,created_at) overriding system value
		values (1,1,'rawrange0001','Raw',$1,$2,$3::date)`, options.zone, int16(options.retention), options.created)
	exec(`insert into dict(kind,id,value) values (0,1,'/'),(2,1,'google'),($1,1,'purchase')`, int(dict.EventName))
	exec(`insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value
		values (1,1,'cust-a','2026-09-25','2026-10-30')`)
	const days = `from generate_series('2026-09-25 12:00Z'::timestamptz,'2026-10-30 12:00Z','1 day') with ordinality d(ts,n)`
	const class = `case when ts<'2026-10-11' then 365 else 30 end`
	exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,source_id,pageviews,events)
		select 1,`+class+`,n,100+n,ts,ts,(ts at time zone $1)::date,1,1,1 `+days, options.zone)
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id,path_id,props)
		select 1,`+class+`,(ts at time zone $1)::date,ts,100+n,n,0,1,1,'{"plan":"pro"}' `+days, options.zone)
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id,name_id,path_id,revenue_micros,revenue_currency)
		select 1,`+class+`,(ts at time zone $1)::date,ts,100+n,n,1,1,1,1,10000000,'USD' `+days, options.zone)
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	site := sites.Site{ID: 1, PublicID: "rawrange0001", TZ: location, Retention: options.retention, ProfilesEnabled: true, RevenueCurrency: "USD"}
	engine := NewEngine(pool, dictionary, vitalsRegistry{site: site})
	engine.SetTrackingMode(privacy.Identified)
	engine.now = func() time.Time { return options.now }
	return engine
}

func rawRange(from, to string) api.DateRange {
	return api.DateRange{From: openapi_types.Date{Time: dateForTest(from)}, To: openapi_types.Date{Time: dateForTest(to)}}
}

func rawQuery(from, to string, dimensions ...string) api.QueryRequest {
	dateRange := rawRange(from, to)
	return api.QueryRequest{SiteId: 1, DateRange: &dateRange, Metrics: []api.Metric{api.Visitors}, Dimensions: &dimensions}
}

// rawReports runs every report that reads only raw data.
func rawReports(engine *Engine) map[string]func(from, to string) error {
	ctx := context.Background()
	query := func(dimensions ...string) func(string, string) error {
		return func(from, to string) error {
			_, err := engine.Query(ctx, rawQuery(from, to, dimensions...))
			return err
		}
	}
	return map[string]func(from, to string) error{
		"revenue report": func(from, to string) error {
			_, err := engine.RevenueReport(ctx, 1, RevenueReportRequest{From: dateForTest(from), To: dateForTest(to), Dimension: RevenueByCountry})
			return err
		},
		"revenue customers": func(from, to string) error {
			_, err := engine.RevenueCustomers(ctx, 1, dateForTest(from), dateForTest(to), "", 0)
			return err
		},
		"power users": func(from, to string) error {
			_, err := engine.PowerUsers(ctx, 1, dateForTest(from), dateForTest(to), "", 0, 0)
			return err
		},
		"events": func(from, to string) error {
			_, err := engine.Events(ctx, api.EventExploreRequest{SiteID: 1, From: dateForTest(from), To: dateForTest(to), Limit: 10})
			return err
		},
		"properties": func(from, to string) error {
			_, err := engine.Properties(ctx, api.PropertyExploreRequest{SiteID: 1, From: dateForTest(from), To: dateForTest(to)})
			return err
		},
		"property values": func(from, to string) error {
			_, err := engine.PropertyValues(ctx, api.PropertyValueExploreRequest{SiteID: 1, Key: "plan", From: dateForTest(from), To: dateForTest(to)})
			return err
		},
		"suggestions": func(from, to string) error {
			_, err := engine.Suggestions(ctx, api.SuggestionExploreRequest{SiteID: 1, Dimension: "page", From: dateForTest(from), To: dateForTest(to)})
			return err
		},
		"retention": func(from, to string) error {
			_, err := engine.Retention(ctx, api.RetentionRequest{SiteId: 1, DateRange: rawRange(from, to), Interval: api.RetentionDay})
			return err
		},
		"web vitals": func(from, to string) error {
			_, err := engine.Vitals(ctx, api.VitalsRequest{SiteId: 1, DateRange: rawRange(from, to)})
			return err
		},
		"by hour":      query("hour"),
		"weekly hours": query("weekday", "hour_of_day"),
	}
}

func TestRawReportsRefuseRangesBeforeRawDataInTheSiteTimeZone(t *testing.T) {
	// The same instant is 31 October in Auckland and 30 October elsewhere.
	now := time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)
	for _, tt := range []struct{ zone, dayBefore, boundary, today string }{
		{"UTC", "2026-09-30", "2026-10-01", "2026-10-30"},
		{"Pacific/Auckland", "2026-10-01", "2026-10-02", "2026-10-31"},
		{"America/Los_Angeles", "2026-09-30", "2026-10-01", "2026-10-30"},
	} {
		t.Run(tt.zone, func(t *testing.T) {
			engine := setupRawRange(t, rawRangeOptions{zone: tt.zone, retention: db.Ret30, now: now})
			want := "date range must start on " + tt.boundary + " or later: this report reads raw data, which is available only within the site's 30-day raw retention window"
			for name, run := range rawReports(engine) {
				if err := run(tt.boundary, tt.today); err != nil {
					t.Errorf("%s from the boundary day: %v", name, err)
				}
				err := run(tt.dayBefore, tt.today)
				var refused *api.RawRangeError
				if !errors.As(err, &refused) {
					t.Errorf("%s one day before the boundary: error = %v, want a RawRangeError", name, err)
					continue
				}
				if refused.AvailableFrom.Format(time.DateOnly) != tt.boundary || err.Error() != want {
					t.Errorf("%s: available from %s, %q; want %s, %q", name, refused.AvailableFrom.Format(time.DateOnly), err, tt.boundary, want)
				}
			}
		})
	}
}

func TestRawReportsAllowRangesWithNothingMissing(t *testing.T) {
	now := time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)
	for name, options := range map[string]rawRangeOptions{
		"site created on the boundary day": {created: "2026-10-01", retention: db.Ret30, now: now},
		"raw data kept forever":            {retention: db.RetForever, now: now},
	} {
		t.Run(name, func(t *testing.T) {
			for report, run := range rawReports(setupRawRange(t, options)) {
				if err := run("2026-08-15", "2026-10-30"); err != nil {
					t.Errorf("%s: %v", report, err)
				}
			}
		})
	}
	t.Run("site created the day before", func(t *testing.T) {
		for report, run := range rawReports(setupRawRange(t, rawRangeOptions{created: "2026-09-30", retention: db.Ret30, now: now})) {
			var refused *api.RawRangeError
			if err := run("2026-08-15", "2026-10-30"); !errors.As(err, &refused) {
				t.Errorf("%s: error = %v, want a RawRangeError", report, err)
			}
		}
	})
}

func TestRawComparisonBeforeRawDataLeavesTheRangeAnswered(t *testing.T) {
	engine := setupRawRange(t, rawRangeOptions{retention: db.Ret30, now: time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)})
	previous := api.PreviousPeriod
	for name, dimensions := range map[string][]string{"hour": {"hour"}, "weekly hours": {"weekday", "hour_of_day"}} {
		// 20 days: the comparison would start on 2026-09-21.
		request := rawQuery("2026-10-11", "2026-10-30", dimensions...)
		request.Compare = &previous
		response, err := engine.Query(context.Background(), request)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if response.Totals["visitors"] != 20 {
			t.Errorf("%s: visitors = %v, want 20", name, response.Totals["visitors"])
		}
		if response.Comparison != nil || response.Meta.ComparisonAvailableFrom == nil || response.Meta.ComparisonAvailableFrom.Format(time.DateOnly) != "2026-10-01" {
			t.Errorf("%s: comparison = %+v, available from %v; want none, from 2026-10-01", name, response.Comparison, response.Meta.ComparisonAvailableFrom)
		}
		// 15 days: the comparison starts on the boundary day.
		request = rawQuery("2026-10-16", "2026-10-30", dimensions...)
		request.Compare = &previous
		response, err = engine.Query(context.Background(), request)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if response.Comparison == nil || response.Comparison.Totals["visitors"] != 15 || response.Meta.ComparisonAvailableFrom != nil {
			t.Errorf("%s: comparison = %+v, available from %v; want 15 visitors", name, response.Comparison, response.Meta.ComparisonAvailableFrom)
		}
	}
	// Whole days come from the closed tier, so their comparison is not limited.
	request := rawQuery("2026-10-11", "2026-10-30", "time")
	request.Compare = &previous
	response, err := engine.Query(context.Background(), request)
	if err != nil || response.Comparison == nil || response.Meta.ComparisonAvailableFrom != nil {
		t.Errorf("by day: comparison = %+v, error = %v", response.Comparison, err)
	}
}

// After the site's retention went from 365 to 30 days, the days before the
// change are still stored under the old class and belong to the reports.
func TestRawReportsCountRowsWrittenBeforeTheRetentionChanged(t *testing.T) {
	engine := setupRawRange(t, rawRangeOptions{retention: db.Ret30, now: time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)})
	ctx := context.Background()
	from, to := dateForTest("2026-10-01"), dateForTest("2026-10-30")
	report, err := engine.RevenueReport(ctx, 1, RevenueReportRequest{From: from, To: to, Dimension: RevenueBySource, Attribution: RevenueAttributionFirstClick, LookbackDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.Orders != 30 || report.Revenue != 300 || report.Visitors != 30 || len(report.Rows) != 1 || report.Rows[0].Key != "google" || report.Rows[0].Orders != 30 {
		t.Errorf("revenue = %+v, want 30 orders, 300 USD, 30 visitors, all from google", report)
	}
	customers, err := engine.RevenueCustomers(ctx, 1, from, to, "", 0)
	if err != nil || len(customers) != 1 || customers[0].Orders != 30 {
		t.Errorf("customers = %+v, %v; want one with 30 orders", customers, err)
	}
	events, err := engine.Events(ctx, api.EventExploreRequest{SiteID: 1, From: from, To: to, Limit: 10})
	if err != nil || events.Total != 60 {
		t.Errorf("events = %d, %v; want 60", events.Total, err)
	}
	retention, err := engine.Retention(ctx, api.RetentionRequest{SiteId: 1, DateRange: rawRange("2026-10-01", "2026-10-30"), Interval: api.RetentionDay})
	if err != nil || len(retention.Cohorts) != 30 {
		t.Errorf("retention cohorts = %d, %v; want 30", len(retention.Cohorts), err)
	}
}

func TestRevenueReportNamesTheFirstDayWithVisits(t *testing.T) {
	engine := setupRawRange(t, rawRangeOptions{retention: db.Ret30, now: time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)})
	run := func(attribution string, from string, lookback int) string {
		t.Helper()
		report, err := engine.RevenueReport(context.Background(), 1, RevenueReportRequest{
			From: dateForTest(from), To: dateForTest("2026-10-30"), Dimension: RevenueBySource, Attribution: attribution, LookbackDays: lookback,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.VisitsAvailableFrom == nil {
			return ""
		}
		return report.VisitsAvailableFrom.Format(time.DateOnly)
	}
	// The first order is on 2026-10-11 at 12:00.
	if got := run(RevenueAttributionFirstClick, "2026-10-11", 10); got != "" {
		t.Errorf("10 days back to the boundary day: visits from %q, want no note", got)
	}
	if got := run(RevenueAttributionFirstClick, "2026-10-11", 11); got != "2026-10-01" {
		t.Errorf("11 days back: visits from %q, want 2026-10-01", got)
	}
	if got := run(RevenueAttributionEvent, "2026-10-11", 90); got != "" {
		t.Errorf("event attribution: visits from %q, want no note", got)
	}
}

func TestCohortNamesTheFirstDayWithActivity(t *testing.T) {
	engine := setupRawRange(t, rawRangeOptions{retention: db.Ret30, now: time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)})
	for window, want := range map[int]string{30: "", 31: "2026-10-01", 90: "2026-10-01"} {
		cohort := definition("all", window, condActivity("sessions", 1))
		result, err := engine.EvaluateCohort(context.Background(), 1, 0, &cohort, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if result.DataAvailableFrom != nil {
			got = result.DataAvailableFrom.Format(time.DateOnly)
		}
		if got != want {
			t.Errorf("%d-day window: data from %q, want %q", window, got, want)
		}
	}
}

func TestExpiredSessionTimelineNamesTheFirstDay(t *testing.T) {
	engine := setupRawRange(t, rawRangeOptions{retention: db.Ret30, now: time.Date(2026, 10, 30, 22, 0, 0, 0, time.UTC)})
	if _, err := engine.pool.Exec(context.Background(), `insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll)
		values (1,'2026-09-28',9,900,1,0,0,0,1,0,array[4],array[0],array[0]::smallint[])`); err != nil {
		t.Fatal(err)
	}
	_, err := engine.Session(context.Background(), 1, 900)
	var refused *api.RawRangeError
	if !errors.As(err, &refused) || !errors.Is(err, api.ErrSessionRawExpired) || refused.AvailableFrom.Format(time.DateOnly) != "2026-10-01" {
		t.Fatalf("error = %v, want an expired timeline available from 2026-10-01", err)
	}
}
