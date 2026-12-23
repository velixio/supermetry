package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appissues"
	"supermetry/internal/appquery"
	"supermetry/internal/obslogs"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/testpg"
)

func TestMCPAppToolsNeedAPlace(t *testing.T) {
	pool, _ := testpg.New(t)
	now := func() time.Time { return time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC) }
	reads := querylimit.New(1, 30*time.Millisecond) // one place
	q := appquery.New(pool, now).WithLimit(reads)
	handler := NewMCPHandler(MCPDeps{
		TrackingMode: privacy.Identified, Now: now, AppHealth: q, AppProduct: q,
		AppIssues: appissues.New(pool, now).WithLimit(reads), AppLogs: &obslogs.Reader{Pool: pool, Now: now, Limit: reads},
	})
	_, done, err := reads.Begin(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for tool, arguments := range map[string]string{
		"get_app_overview":         `{"site":4,"period":"7d"}`,
		"list_app_issues":          `{"site":4,"period":"7d"}`,
		"get_app_issue":            `{"site":4,"period":"7d","issue_id":1}`,
		"search_app_events":        `{"site":4,"period":"7d","query":"is:unresolved"}`,
		"get_app_compatibility":    `{"site":4,"period":"7d"}`,
		"list_app_releases":        `{"site":4,"period":"7d"}`,
		"get_release_health":       `{"site":4,"period":"7d","release":"1.0.0"}`,
		"compare_releases":         `{"site":4,"period":"7d","a":"1.0.0","b":"1.1.0"}`,
		"find_regression_release":  `{"site":4,"period":"7d"}`,
		"get_performance_overview": `{"site":4,"period":"7d"}`,
		"list_slow_transactions":   `{"site":4,"period":"7d"}`,
		"get_trace":                `{"site":4,"trace_id":"5b8efff798038103d269b633813fc60c"}`,
		"get_issue_impact":         `{"site":4,"issue":1}`,
		"search_logs":              `{"site":4}`,
		"get_trace_logs":           `{"site":4,"trace_id":"5b8efff798038103d269b633813fc60c"}`,
		"get_transaction":          `{"site":4,"period":"7d","name":"x"}`,
		"get_active_users":         `{"site":4,"period":"7d"}`,
		"get_product_overview":     `{"site":4,"period":"7d"}`,
	} {
		body := callMCPApp(handler, tool, arguments).Body.String()
		if !strings.Contains(body, "too many other queries are running") || !strings.Contains(body, `"isError":true`) {
			t.Errorf("%s = %s", tool, body)
		}
	}
}
