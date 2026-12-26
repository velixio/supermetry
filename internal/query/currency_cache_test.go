package query

import (
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/sites"
)

func TestNormalizedCacheQueryIncludesProjectCurrency(t *testing.T) {
	usd := normalizedCacheQuery(Normalized{RevenueCurrency: "USD"})
	eur := normalizedCacheQuery(Normalized{RevenueCurrency: "EUR"})
	if usd == eur {
		t.Fatal("cache serialization ignored project currency")
	}
}

func TestMixedRevenueCacheDistinguishesExplicitCurrency(t *testing.T) {
	site := sites.Site{ID: 1, TZ: time.UTC, RevenueCurrency: "EUR", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	period := api.N7d
	req := api.QueryRequest{SiteId: 1, Period: &period, Dimensions: &[]string{"source"}, Metrics: []api.Metric{api.Visitors, api.TotalRevenue}}
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	implicit, problem := Normalize(req, site, now)
	if problem != nil {
		t.Fatal(problem)
	}
	req.Filters = &[]api.Filter{{Dimension: "revenue_currency", Operator: api.Is, Values: []string{"EUR"}}}
	explicit, problem := Normalize(req, site, now)
	if problem != nil {
		t.Fatal(problem)
	}
	if normalizedCacheQuery(implicit) == normalizedCacheQuery(explicit) {
		t.Fatal("explicit currency reused the unfiltered traffic cache key")
	}
	traffic, revenue, split := splitRevenue(implicit)
	if !split || closedRoute(traffic) != RouteRollup || traffic.EventAttribution || closedRoute(revenue) != RouteClosed || !revenue.EventAttribution {
		t.Fatalf("unexpected plans: traffic=%+v revenue=%+v", traffic, revenue)
	}
	if _, _, split := splitRevenue(explicit); split {
		t.Fatal("explicit currency must scope all metrics")
	}
}
