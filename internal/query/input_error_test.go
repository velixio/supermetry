package query_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/query"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

// A query the caller can correct must be a *api.QueryInputError, because the
// API answers 500 for every error it does not know.
func TestQueriesTheCallerCanCorrectAreInputErrors(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	engineFor := func(site sites.Site) *query.Engine {
		site.ID, site.PublicID, site.TZ, site.Retention, site.ProfilesEnabled = 1, "input", time.UTC, db.Ret30, true
		return identifiedEngine(pool, dict.New(pool), registry{site: site}, revenueGoalLookup{})
	}
	configured := sites.Site{RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	without := sites.Site{RevenueCurrencyState: sites.RevenueCurrencyUnconfigured}
	const missing = "set the project's permanent revenue currency before requesting revenue metrics"
	event := []string{"event"}

	for _, tt := range []struct {
		name       string
		site       sites.Site
		metrics    []api.Metric
		dimensions []string
		filters    []api.Filter
		cursor     string
		want       string
	}{
		{name: "revenue without a currency", site: without, metrics: []api.Metric{api.TotalRevenue}, want: missing},
		{name: "revenue and visitors without a currency", site: without, metrics: []api.Metric{api.Visitors, api.TotalRevenue}, dimensions: event, want: missing},
		{name: "revenue with mixed currencies", site: sites.Site{RevenueCurrencyState: sites.RevenueCurrencyConflict}, metrics: []api.Metric{api.AverageRevenue}, want: "revenue totals are unavailable because this project has mixed historical currencies"},
		{name: "currency of another project", site: configured, metrics: []api.Metric{api.TotalRevenue}, filters: []api.Filter{filter("revenue_currency", api.Is, "EUR")}, want: "revenue currency EUR does not match the project's permanent currency USD"},
		{name: "goal with another dimension", site: without, metrics: []api.Metric{api.Visitors}, dimensions: []string{"goal", "page"}, want: "goal cannot be combined with another dimension"},
		{name: "page metric by country", site: without, metrics: []api.Metric{"time_on_page"}, dimensions: []string{"country"}, want: `metric "time_on_page" is unsupported for the requested dimensions`},
		{name: "cursor", site: without, metrics: []api.Metric{api.Visitors}, cursor: "???", want: "invalid query cursor"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			request := queryRequestRange("2026-10-07", "2026-10-08", tt.dimensions, tt.filters)
			request.Metrics = tt.metrics
			if tt.cursor != "" {
				request.Cursor = &tt.cursor
			}
			_, err := engineFor(tt.site).Query(ctx, request)
			var input *api.QueryInputError
			if !errors.As(err, &input) || input.Detail != tt.want {
				t.Fatalf("error = %#v (%v), want input error %q", err, err, tt.want)
			}
		})
	}
}

// Every dimension the API accepts can also be a filter of every breakdown. A
// combination the stored rows cannot answer must say so; it must not end in a
// database error.
func TestEveryFilterAnswersOrIsAnInputError(t *testing.T) {
	_, engine := setupTiny(t)
	for _, name := range strings.Fields(`browser browser_version channel city country device entry event exit goal hostname hour hour_of_day
		language os os_version page path prop prop:plan region screen_size source utm_campaign utm_content utm_medium utm_source utm_term weekday`) {
		for _, dimension := range []string{"event", "page", "source"} {
			for _, date := range []string{"2026-10-07", "2026-10-08"} { // completed day, today
				request := queryRequestRange(date, date, []string{dimension}, []api.Filter{filter(name, api.Is, "1")})
				request.Metrics = []api.Metric{api.Visitors, api.Events}
				_, err := engine.Query(context.Background(), request)
				var input *api.QueryInputError
				if err != nil && !errors.As(err, &input) {
					t.Errorf("%s filtered by %s on %s: %v", dimension, name, date, err)
				}
			}
		}
	}
}

// Only the step itself can be the caller's mistake, not what goes wrong while it
// is looked up.
func TestFunnelStepErrors(t *testing.T) {
	pool, engine := setupTiny(t)
	ctx := context.Background()
	funnel := func(match api.FunnelStepMatch, value string) error {
		_, err := engine.Funnel(ctx, api.FunnelRequest{SiteId: 1,
			DateRange: api.DateRange{From: openapi_types.Date{Time: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}, To: openapi_types.Date{Time: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)}},
			Steps:     []api.FunnelStep{{Type: api.Page, Match: match, Value: value}, {Type: api.Page, Match: "exact", Value: "/"}}})
		return err
	}
	var input *api.QueryInputError
	if err := funnel("sounds_like", "/"); !errors.As(err, &input) || input.Detail != `funnel step 1: unknown match "sounds_like"` {
		t.Errorf("unknown match: %v", err)
	}
	var refused *pgconn.PgError
	if err := funnel("exact", "/\x00"); !errors.As(err, &refused) || refused.Code != "22021" {
		t.Errorf("NUL byte: %v, want SQLSTATE 22021, which the API answers with 400", err)
	}
	if _, err := pool.Exec(ctx, `alter table dict rename column value to gone`); err != nil {
		t.Fatal(err)
	}
	if err := funnel("exact", "/"); err == nil || errors.As(err, &input) {
		t.Errorf("broken table: %v, want an error that is not the caller's", err)
	}
}
