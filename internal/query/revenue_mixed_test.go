package query_test

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/query"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestRevenuePreservesOtherMetrics(t *testing.T) {
	ctx := t.Context()
	pool, _ := testpg.New(t)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-05"), day("2026-10-10")); err != nil {
		t.Fatal(err)
	}
	loadTinyRows(t, pool)
	if _, err := pool.Exec(ctx, `
insert into dict(kind,id,value) values (4,70,'spring'),(4,71,'summer');
update sessions set campaign_id=70, events=1 where session_id in (201,202,301);
update events set revenue_micros=case when session_id=101 then 2500000 else 7500000 end,
  revenue_currency='USD', campaign_id=70 where kind=1;
insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,source_id,campaign_id,revenue_micros,revenue_currency)
values (1,30,'2026-10-07','2026-10-07 11:00Z',2002,202,1,20,3,11,70,4000000,'EUR'),
       (1,30,'2026-10-08','2026-10-08 08:02Z',3001,301,1,20,2,12,71,10500000,'USD')`); err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2026-10-06", "2026-10-07"} {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day(date)); err != nil {
			t.Fatal(err)
		}
	}
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	site := sites.Site{ID: 1, TZ: time.UTC, Retention: db.Ret30, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	goals := revenueGoalLookup{{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "signup"}}
	engine := pinTinyClock(identifiedEngine(pool, dictionary, registry{site: site}, goals))

	traffic := []api.Metric{api.Visitors, api.Visits, api.Pageviews, api.BounceRate, api.Events}
	revenue := []api.Metric{api.TotalRevenue, api.AverageRevenue}
	for _, period := range []struct{ name, from, to string }{
		{"open", "2026-10-08", "2026-10-08"},
		{"closed", "2026-10-07", "2026-10-07"},
		{"both", "2026-10-07", "2026-10-08"},
	} {
		for _, shape := range []struct {
			name    string
			dims    []string
			filters []api.Filter
		}{
			{"overall", nil, nil},
			{"day", []string{"time"}, nil},
			{"hour", []string{"hour"}, []api.Filter{filter("event", api.Is, "signup")}},
			{"source", []string{"source"}, nil},
			{"channel", []string{"channel"}, nil},
			{"campaign", []string{"utm_campaign"}, nil},
			{"event", []string{"event"}, nil},
			{"event filter", nil, []api.Filter{filter("event", api.Is, "signup")}},
			{"goal filter", nil, []api.Filter{filter("goal", api.Is, "signup")}},
			{"goal ID", nil, []api.Filter{filter("goal_id", api.Is, "1")}},
		} {
			t.Run(period.name+"/"+shape.name, func(t *testing.T) {
				req := queryRequestRange(period.from, period.to, shape.dims, shape.filters)
				req.Metrics = traffic
				base := mustQuery(t, engine, req)
				req.Metrics = revenue
				amounts := mustQuery(t, engine, req)
				req.Metrics = slices.Concat(traffic, revenue)
				got := mustQuery(t, engine, req)

				want := make(map[any]map[string]any)
				key := func(row map[string]any) any {
					if len(shape.dims) == 0 {
						return ""
					}
					return row[shape.dims[0]]
				}
				for _, part := range []api.QueryResponse{base, amounts} {
					for metric, value := range part.Totals {
						if got.Totals[metric] != value {
							t.Errorf("%s total = %v, want %v", metric, got.Totals[metric], value)
						}
					}
					for _, row := range part.Rows {
						k := key(row)
						if want[k] == nil {
							want[k] = make(map[string]any)
							for _, metric := range req.Metrics {
								want[k][string(metric)] = float64(0)
							}
						}
						maps.Copy(want[k], row)
					}
				}
				for _, row := range got.Rows {
					k := key(row)
					if !reflect.DeepEqual(row, want[k]) {
						t.Errorf("row %v, want %v", row, want[k])
					}
					delete(want, k)
				}
				if len(want) != 0 {
					t.Errorf("missing rows %v", want)
				}
			})
		}
	}

	req := queryRequestRange("2026-10-07", "2026-10-08", []string{"time"}, nil)
	req.Metrics = []api.Metric{api.Visitors, api.TotalRevenue, api.AverageRevenue}
	req.OrderBy = &[]api.OrderBy{{Column: "total_revenue", Direction: ptr(api.Desc)}}
	req.Limit = ptr(1)
	first := mustQuery(t, engine, req)
	if len(first.Rows) != 1 || first.Rows[0]["time"] != "2026-10-08" || first.NextCursor == nil ||
		first.Totals["total_revenue"] != 18 || first.Totals["average_revenue"] != 9 || first.Totals["visitors"] != 4 {
		t.Fatalf("first page: %+v", first)
	}
	req.Cursor = first.NextCursor
	second := mustQuery(t, engine, req)
	if len(second.Rows) != 1 || second.Rows[0]["time"] != "2026-10-07" || !maps.Equal(first.Totals, second.Totals) {
		t.Fatalf("second page: %+v", second)
	}

	engine.SetCache(query.NewCache(1 << 20))
	req = queryRequestRange("2026-10-07", "2026-10-07", nil, nil)
	req.Metrics = []api.Metric{api.Visitors, api.TotalRevenue}
	req.Compare = ptr(api.PreviousPeriod)
	got := mustQuery(t, engine, req)
	if got.Totals["visitors"] != 2 || got.Comparison == nil || got.Comparison.Totals["visitors"] != 2 || got.Comparison.Totals["total_revenue"] != 2.5 {
		t.Fatalf("mixed comparison: %+v", got)
	}
	req.Filters = &[]api.Filter{filter("revenue_currency", api.Is, "USD")}
	got = mustQuery(t, engine, req)
	if got.Totals["visitors"] != 1 || got.Totals["total_revenue"] != 7.5 {
		t.Fatalf("explicit currency: %+v", got)
	}

	// Imported visits have no revenue, but belong to the visitors.
	insertImportedDay(t, pool, insertImport(t, pool, "completed"), "2026-10-05", 20, 21, 22, 3, 200)
	req = queryRequestRange("2026-10-05", "2026-10-08", nil, nil)
	req.Metrics = []api.Metric{api.Visitors, api.Pageviews}
	base := mustQuery(t, engine, req)
	req.Metrics = append(req.Metrics, api.TotalRevenue)
	got = mustQuery(t, engine, req)
	if base.Totals["visitors"] < 20 || got.Totals["visitors"] != base.Totals["visitors"] || got.Totals["pageviews"] != base.Totals["pageviews"] ||
		got.Totals["total_revenue"] != 20.5 || !got.Meta.ImportedIncluded {
		t.Fatalf("with imported day: %+v, without revenue: %+v", got, base)
	}
}

func TestMixedRevenueNamesGrouped(t *testing.T) {
	pool := detailFixture(t)
	removeDetails(t, pool, detailEngine(t, pool, detailGoals), "2026-10-05")
	detailExec(t, pool, `insert into detail_totals_day(site_id,day,kind,key,grouped,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,exits,engaged_n,scroll_sum,scroll_n,events,converted,revenue_micros,revenue_events)
 values (1,'2026-10-05','shared_names','2',true,0,0,0,0,0,0,0,0,0,0,0,0,0,0)`)
	for _, tc := range []struct {
		name             string
		traffic, revenue bool
	}{
		{"neither", false, false}, {"traffic", true, false}, {"revenue", false, true}, {"both", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detailExec(t, pool, `update detail_totals_day set grouped=case when kind='shared_names' then $1::boolean else currency='USD' and $2 end where day='2026-10-05' and kind in ('shared_names','revenue_by_source')`, tc.traffic, tc.revenue)
			engine := detailEngine(t, pool, detailGoals)
			engine.SetCache(query.NewCache(1 << 20))
			req := queryRequestRange("2026-10-05", "2026-10-05", []string{"source"}, nil)
			req.Metrics = []api.Metric{api.Visitors, api.TotalRevenue}
			req.Limit = ptr(1)
			check := func(want bool) api.QueryResponse {
				t.Helper()
				got := mustQuery(t, engine, req)
				if (got.Meta.NamesGrouped != nil && *got.Meta.NamesGrouped) != want {
					t.Errorf("grouping for %+v: %+v, want %v", req, got.Meta, want)
				}
				return got
			}
			want := tc.traffic || tc.revenue
			first := check(want)
			if first.NextCursor == nil {
				t.Fatal("no second page")
			}
			if !check(want).Meta.Cached {
				t.Error("missing cached page")
			}
			req.Cursor = first.NextCursor
			check(want)
			req = queryRequestRange("2026-10-06", "2026-10-06", []string{"source"}, nil)
			req.Metrics = []api.Metric{api.Visitors, api.TotalRevenue}
			check(false)
			req.Compare = ptr(api.PreviousPeriod)
			check(want)
		})
	}
}
