package query

import (
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
)

func TestRevenueOrderFilters(t *testing.T) {
	engine := &Engine{trackingMode: privacy.Identified}
	site := sites.Site{ID: 1, TZ: time.UTC, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	day := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	filters := []api.Filter{
		{Dimension: "source", Operator: api.Is, Values: []string{"Newsletter"}},
		{Dimension: "hostname", Operator: api.StartsWith, Values: []string{"shop"}},
		{Dimension: "prop:product", Operator: api.Contains, Values: []string{"basic"}},
	}
	req, err := engine.revenueSelection(t.Context(), site, day, day, filters, []int16{30})
	if err != nil {
		t.Fatal(err)
	}
	for _, customers := range []bool{false, true} {
		builder := &sqlBuilder{classes: req.classes}
		sql, err := revenueOrderSQL(builder, req, day, day.AddDate(0, 0, 1), customers)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"e.source_id in", "join sessions s", "s.hostname_id in", "e.props ->>", "e.revenue_currency", "s.local_day not in", "coalesce(e.local_day", "d.site_id=$1 and d.detail_removed_at is not null"} {
			if !strings.Contains(sql, want) {
				t.Errorf("missing %q in %s", want, sql)
			}
		}
		if strings.Contains(sql, "Newsletter") || strings.Contains(sql, "basic") || strings.Contains(sql, "shop") {
			t.Errorf("unbound filter in %s", sql)
		}
	}
	for _, invalid := range []api.Filter{
		{Dimension: "unknown", Operator: api.Is, Values: []string{"x"}},
		{Dimension: "goal_id", Operator: api.Contains, Values: []string{"1"}},
		{Dimension: "revenue_currency", Operator: api.Is, Values: []string{"EUR"}},
	} {
		if _, err := engine.revenueSelection(t.Context(), site, day, day, []api.Filter{invalid}, nil); err == nil {
			t.Errorf("accepted filter %+v", invalid)
		}
	}
}
