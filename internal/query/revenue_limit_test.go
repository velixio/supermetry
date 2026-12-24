package query_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

// Sums over what a bigint holds stop there instead of failing the report.
func TestVeryLargeRevenueStillAnswers(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-01"), day("2026-10-10")); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into dict(kind,id,value) values (7,31,'purchase')`,
		`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`,
		`insert into sites(id,org_id,public_id,name,timezone,retention_class,created_at) overriding system value values (1,1,'revlimit0001','Rev','UTC',30,'2026-10-01')`,
		`insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value values (1,1,'cust-a','2026-10-05','2026-10-05')`,
		`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values (1,30,1,11,'2026-10-05 10:00+00','2026-10-05 10:10+00','2026-10-05')`,
		`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,profile_id,revenue_micros,revenue_currency)
			select 1,30,'2026-10-05','2026-10-05 10:05+00',11,1,1,31,1,1000000000000000000,'USD' from generate_series(1,12)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	site := sites.Site{ID: 1, PublicID: "revlimit0001", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	goals := revenueGoalLookup{{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "purchase", Currency: "USD"}}
	engine := identifiedEngine(pool, dictionary, registry{site: site}, goals)

	request := queryRequestRange("2026-10-05", "2026-10-05", []string{"time"}, nil)
	request.Metrics = []api.Metric{api.TotalRevenue, api.AverageRevenue}
	if got := mustQuery(t, engine, request).Totals["total_revenue"]; got < 9e12 {
		t.Errorf("open day: total %v", got)
	}
	report, err := engine.RevenueReport(ctx, 1, revenueRequest("country", "", 0))
	if err != nil || report.Revenue < 9e12 {
		t.Errorf("report %+v, %v", report, err)
	}
	customers, err := engine.RevenueCustomers(ctx, 1, day("2026-10-01"), day("2026-10-05"), "", 10)
	if err != nil || len(customers) != 1 || customers[0].Revenue < 9e12 {
		t.Errorf("customers %+v, %v", customers, err)
	}

	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day("2026-10-05")); err != nil {
		t.Fatal(err)
	}
	engine.InvalidateSite(1)
	if got := mustQuery(t, engine, request).Totals["total_revenue"]; got < 9e12 {
		t.Errorf("closed day: total %v", got)
	}
}
