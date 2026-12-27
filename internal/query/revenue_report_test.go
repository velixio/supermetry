package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/query"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

// Fixture (all UTC, site currency USD, retention 30):
//
//	profile 1 "cust-a": sessions s1 google (Oct 1), s2 newsletter/spring (Oct 3), s3 twitter (Oct 5 10:00)
//	  orders on s3: 30 USD (US, pro, /checkout) at 10:05 and 10 USD (US, basic) at 10:20
//	profile 2 "cust-b": session s4 twitter (Oct 5 11:00), order 20 USD (DE, pro) at 11:10
//	anonymous visitor 31: session s5 with no source (Oct 5 12:00), order 5 USD (DE, basic) at 12:10
//
// Totals: 4 orders, 65 USD, average order 16.25, 2 customers (1 repeat, 50%),
// 5 daily visitors, 13 USD per visitor.
func setupRevenueReportFixture(t *testing.T, mode privacy.Mode, extraEUR bool) *query.Engine {
	t.Helper()
	engine, _ := setupRevenueReport(t, mode, extraEUR)
	return engine
}

func setupRevenueReport(t *testing.T, mode privacy.Mode, extraEUR bool) (*query.Engine, *pgxpool.Pool) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-01"), day("2026-10-10")); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`)
	exec(`insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'revreport001','Rev','UTC',30)`)
	exec(`insert into dict(kind,id,value) values (0,101,'/checkout'),(2,1,'google'),(2,2,'newsletter'),(2,3,'twitter'),(4,5,'spring')`)
	exec(`insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value
		values (1,1,'cust-a','2026-10-01','2026-10-05'),(2,1,'cust-b','2026-10-05','2026-10-05')`)
	exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,source_id,campaign_id) values
		(1,30,1,11,'2026-10-01 10:00+00','2026-10-01 10:10+00','2026-10-01',1,0),
		(1,30,2,12,'2026-10-03 10:00+00','2026-10-03 10:10+00','2026-10-03',2,5),
		(1,30,3,13,'2026-10-05 10:00+00','2026-10-05 10:30+00','2026-10-05',3,0),
		(1,30,4,21,'2026-10-05 11:00+00','2026-10-05 11:30+00','2026-10-05',3,0),
		(1,30,5,31,'2026-10-05 12:00+00','2026-10-05 12:30+00','2026-10-05',0,0)`)
	// Pageviews tie sessions to customers; revenue events are kind 1.
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id) values
		(1,30,'2026-10-01','2026-10-01 10:01+00',11,1,0,1),
		(1,30,'2026-10-03','2026-10-03 10:01+00',12,2,0,1),
		(1,30,'2026-10-05','2026-10-05 10:01+00',13,3,0,1),
		(1,30,'2026-10-05','2026-10-05 11:01+00',21,4,0,2)`)
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id,country,region_id,path_id,source_id,campaign_id,props,revenue_micros,revenue_currency) values
		(1,30,'2026-10-05','2026-10-05 10:05+00',13,3,1,1,'US',0,101,3,0,'{"product":"pro"}',30000000,'USD'),
		(1,30,'2026-10-05','2026-10-05 10:20+00',13,3,1,1,'US',0,0,3,0,'{"product":"basic"}',10000000,'USD'),
		(1,30,'2026-10-05','2026-10-05 11:10+00',21,4,1,2,'DE',0,101,3,0,'{"product":"pro"}',20000000,'USD'),
		(1,30,'2026-10-05','2026-10-05 12:10+00',31,5,1,null,'DE',0,0,0,0,'{"product":"basic"}',5000000,'USD')`)
	if extraEUR {
		exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,country,revenue_micros,revenue_currency)
			values (1,30,'2026-10-05','2026-10-05 12:20+00',31,5,1,'DE',1000000,'EUR')`)
	}
	return revenueEngine(t, pool, mode, time.UTC), pool
}

func revenueEngine(t *testing.T, pool *pgxpool.Pool, mode privacy.Mode, zone *time.Location) *query.Engine {
	t.Helper()
	dictionary := dict.New(pool)
	if err := dictionary.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	site := sites.Site{ID: 1, PublicID: "revreport001", TZ: zone, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	engine := query.NewEngine(pool, dictionary, registry{site: site})
	engine.SetTrackingMode(mode)
	return engine
}

func TestRevenueReportWithAllRows(t *testing.T) {
	engine, pool := setupRevenueReport(t, privacy.Identified, false)
	ctx := context.Background()
	// 600 more products than the fixture has.
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,country,props,revenue_micros,revenue_currency)
		select 1,30,'2026-10-05','2026-10-05 12:20+00',31,5,1,'DE',jsonb_build_object('product','item '||n),1000000,'USD' from generate_series(1,600) n`); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		limit int
		all   bool
		want  int
	}{"default": {0, false, 50}, "largest limit": {500, false, 500}, "all": {0, true, 602}} {
		req := revenueRequest("product", "", 0)
		req.Limit, req.AllRows = tt.limit, tt.all
		report, err := engine.RevenueReport(ctx, 1, req)
		if err != nil || len(report.Rows) != tt.want || report.Orders != 604 {
			t.Errorf("%s: %d rows of %d orders, %v; want %d of 604", name, len(report.Rows), report.Orders, err, tt.want)
		}
	}
}

func revenueRequest(dimension, attribution string, lookbackDays int) query.RevenueReportRequest {
	return query.RevenueReportRequest{From: day("2026-10-01"), To: day("2026-10-05"), Dimension: dimension, Attribution: attribution, LookbackDays: lookbackDays}
}

func revenueRows(report api.RevenueReport) map[string]float64 {
	rows := map[string]float64{}
	for _, row := range report.Rows {
		rows[row.Key] = row.Revenue
	}
	return rows
}

func assertRows(t *testing.T, name string, report api.RevenueReport, want map[string]float64) {
	t.Helper()
	got := revenueRows(report)
	if len(got) != len(want) {
		t.Fatalf("%s rows = %v, want %v", name, got, want)
	}
	for key, revenue := range want {
		if got[key] != revenue {
			t.Fatalf("%s rows = %v, want %v", name, got, want)
		}
	}
}

func TestRevenueReportTotalsAndBreakdowns(t *testing.T) {
	engine := setupRevenueReportFixture(t, privacy.Identified, false)
	ctx := context.Background()
	report, err := engine.RevenueReport(ctx, 1, revenueRequest("country", "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if report.Orders != 4 || report.Revenue != 65 || report.AverageOrderValue != 16.25 || report.Visitors != 5 || report.RevenuePerVisitor != 13 {
		t.Fatalf("totals = %+v", report)
	}
	if report.UniqueCustomers == nil || *report.UniqueCustomers != 2 || *report.RepeatCustomers != 1 || *report.RepeatRate != 50 {
		t.Fatalf("customers = %v %v %v", report.UniqueCustomers, report.RepeatCustomers, report.RepeatRate)
	}
	assertRows(t, "country", report, map[string]float64{"US": 40, "DE": 25})
	product, _ := engine.RevenueReport(ctx, 1, revenueRequest("product", "", 0))
	assertRows(t, "product", product, map[string]float64{"pro": 50, "basic": 15})
	page, _ := engine.RevenueReport(ctx, 1, revenueRequest("page", "", 0))
	assertRows(t, "page", page, map[string]float64{"/checkout": 50, "": 15})
}

func TestRevenueReportAttributionAcrossDaysThroughCustomer(t *testing.T) {
	engine := setupRevenueReportFixture(t, privacy.Identified, false)
	ctx := context.Background()
	for _, tt := range []struct {
		name, dimension, model string
		lookback               int
		want                   map[string]float64
	}{
		{"event source", "source", "event", 30, map[string]float64{"twitter": 60, "": 5}},
		{"last click", "source", "last_click", 30, map[string]float64{"twitter": 60, "": 5}},
		{"first click reaches google five days back", "source", "first_click", 30, map[string]float64{"google": 40, "twitter": 20, "": 5}},
		{"first click two-day lookback stays on the order's session", "source", "first_click", 2, map[string]float64{"twitter": 60, "": 5}},
		{"campaign first click inside three days", "campaign", "first_click", 3, map[string]float64{"spring": 40, "": 25}},
	} {
		report, err := engine.RevenueReport(ctx, 1, revenueRequest(tt.dimension, tt.model, tt.lookback))
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		assertRows(t, tt.name, report, tt.want)
	}
}

func TestRevenueReportAnonymousModeHasNoCustomers(t *testing.T) {
	engine := setupRevenueReportFixture(t, privacy.Anonymous, false)
	report, err := engine.RevenueReport(context.Background(), 1, revenueRequest("country", "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if report.Orders != 4 || report.UniqueCustomers != nil || report.RepeatRate != nil {
		t.Fatalf("anonymous report = %+v", report)
	}
	if _, err := engine.RevenueCustomers(context.Background(), 1, day("2026-10-01"), day("2026-10-05"), "", 10); err == nil {
		t.Fatal("customers must be refused in anonymous mode")
	}
}

func TestRevenueReportRefusesMixedCurrencyAndBadInput(t *testing.T) {
	engine := setupRevenueReportFixture(t, privacy.Identified, true)
	ctx := context.Background()
	if _, err := engine.RevenueReport(ctx, 1, revenueRequest("country", "", 0)); !errors.Is(err, query.ErrMixedRevenueCurrency) {
		t.Fatalf("err = %v", err)
	}
	for name, req := range map[string]query.RevenueReportRequest{
		"unknown breakdown": revenueRequest("browser", "", 0),
		"unknown model":     revenueRequest("source", "linear", 0),
		"lookback too long": revenueRequest("source", "first_click", 91),
		"inverted range":    {From: day("2026-10-05"), To: day("2026-10-01"), Dimension: "country"},
	} {
		if _, err := engine.RevenueReport(ctx, 1, req); !errors.Is(err, query.ErrRevenueInput) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestRevenueCustomersSearchAndEscaping(t *testing.T) {
	engine := setupRevenueReportFixture(t, privacy.Identified, false)
	ctx := context.Background()
	all, err := engine.RevenueCustomers(ctx, 1, day("2026-10-01"), day("2026-10-05"), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].ExternalId != "cust-a" || all[0].Orders != 2 || all[0].Revenue != 40 || all[1].Revenue != 20 {
		t.Fatalf("customers = %+v", all)
	}
	one, _ := engine.RevenueCustomers(ctx, 1, day("2026-10-01"), day("2026-10-05"), "CUST-B", 10)
	if len(one) != 1 || one[0].ExternalId != "cust-b" {
		t.Fatalf("search = %+v", one)
	}
	none, _ := engine.RevenueCustomers(ctx, 1, day("2026-10-01"), day("2026-10-05"), "%", 10)
	if len(none) != 0 {
		t.Fatalf("a literal percent must not act as a wildcard: %+v", none)
	}
}

func TestRevenueFiltersOrdersBeforeAttributionAndCustomerGrouping(t *testing.T) {
	engine, pool := setupRevenueReport(t, privacy.Identified, false)
	ctx := context.Background()
	// The two orders share a session but only the $10 order came from the newsletter.
	if _, err := pool.Exec(ctx, "update events set source_id=2 where revenue_micros=10000000"); err != nil {
		t.Fatal(err)
	}
	req := revenueRequest("source", "event", 30)
	req.Filters = []api.Filter{{Dimension: "source", Operator: api.Is, Values: []string{"newsletter"}}}
	for _, tc := range []struct {
		model, key string
		export     bool
	}{
		{"event", "newsletter", false}, {"event", "newsletter", true}, {"first_click", "google", false},
	} {
		req.Attribution, req.AllRows = tc.model, tc.export
		report, err := engine.RevenueReport(ctx, 1, req)
		if err != nil {
			t.Fatal(err)
		}
		assertRows(t, tc.model, report, map[string]float64{tc.key: 10})
		if report.Orders != 1 || report.Revenue != 10 || report.Visitors != 5 || report.RevenuePerVisitor != 2 || report.RepeatCustomers == nil || *report.RepeatCustomers != 0 {
			t.Fatalf("report = %+v", report)
		}
	}
	customers, err := engine.RevenueCustomers(ctx, 1, req.From, req.To, "cust", 1, req.Filters...)
	if err != nil || len(customers) != 1 || customers[0].ExternalId != "cust-a" || customers[0].Orders != 1 || customers[0].Revenue != 10 || !customers[0].FirstOrderAt.Equal(customers[0].LastOrderAt) {
		t.Fatalf("customers = %+v, err = %v", customers, err)
	}
	req.Filters = append(req.Filters, api.Filter{Dimension: "prop:product", Operator: api.Is, Values: []string{"pro"}})
	report, err := engine.RevenueReport(ctx, 1, req)
	if err != nil || report.Orders != 0 {
		t.Fatalf("report = %+v, err = %v", report, err)
	}
}

func TestRevenueLookbackSkipsMarkedTouches(t *testing.T) {
	engine, pool := setupRevenueReport(t, privacy.Identified, false)
	ctx := t.Context()
	// Only the visit of the first pair and the identifying event of the second are marked.
	if _, err := pool.Exec(ctx, `
update events set local_day='2026-10-02' where session_id=1;
update sessions set local_day='2026-10-02' where session_id=2;
insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,source_id)
 values (1,30,6,31,'2026-10-01 11:00+00','2026-10-01 11:01+00','2026-10-01',1);
insert into day_close(site_id,day,status,version,detail_removed_at) values
 (1,'2026-10-01','done',1,now()),(1,'2026-10-03','done',1,now())`); err != nil {
		t.Fatal(err)
	}
	req := revenueRequest("source", "first_click", 30)
	req.From = req.To
	report, err := engine.RevenueReport(ctx, 1, req)
	if err != nil {
		t.Fatal(err)
	}
	assertRows(t, "unmarked touches", report, map[string]float64{"twitter": 60, "": 5})
	if report.VisitsAvailableFrom == nil || !report.VisitsAvailableFrom.Time.Equal(day("2026-10-04")) {
		t.Fatalf("visits available from %v", report.VisitsAvailableFrom)
	}
}

func TestRevenueAfterTimeZoneChange(t *testing.T) {
	_, pool := setupRevenueReport(t, privacy.Identified, false)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `
insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day)
 values (1,30,6,41,'2026-10-04 23:30+00','2026-10-04 23:31+00','2026-10-04');
insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id,revenue_micros,revenue_currency)
 values (1,30,'2026-10-04','2026-10-04 23:30+00',41,6,1,1,9000000,'USD');
insert into day_close(site_id,day,status,version,detail_removed_at) values (1,'2026-10-04','done',1,now());
update sites set timezone='Europe/Berlin' where id=1`); err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	engine := revenueEngine(t, pool, privacy.Identified, zone)
	req := revenueRequest("source", "event", 30)
	req.From = req.To
	report, err := engine.RevenueReport(ctx, 1, req)
	if err != nil || report.Visitors != 3 || report.Orders != 4 || report.Revenue != 65 {
		t.Fatalf("report %+v, %v", report, err)
	}
	customers, err := engine.RevenueCustomers(ctx, 1, req.From, req.To, "cust-a", 10)
	if err != nil || len(customers) != 1 || customers[0].Orders != 2 || customers[0].Revenue != 40 || customers[0].FirstOrderAt.Before(req.From) {
		t.Fatalf("customers %+v, %v", customers, err)
	}
}
