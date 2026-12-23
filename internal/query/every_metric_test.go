package query_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/query"
	"supermetry/internal/sites"
)

const everyDimension = `browser browser_version channel city country device entry event exit goal hostname hour hour_of_day language
	os os_version page path prop prop:plan region screen_size source time utm_campaign utm_content utm_medium utm_source utm_term weekday`

// Every metric can be asked with every dimension: the answer is a result that
// can be encoded, or status 400 with the reason.
func TestEveryMetricWithEveryDimensionAnswers(t *testing.T) {
	pool, _ := setupTiny(t)
	seedRevenueRows(t, pool)
	dictionary := dict.New(pool)
	if err := dictionary.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	site := sites.Site{ID: 1, PublicID: "tiny", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	engine := pinTinyClock(identifiedEngine(pool, dictionary, registry{site: site}, revenueGoalLookup{{ID: 1, SiteID: 1, Kind: "event", Match: "exact", Value: "signup", Name: "Signup"}}))
	metrics := strings.Fields(`visitors visits pageviews views_per_visit bounce_rate visit_duration engagement_time exit_rate time_on_page
		scroll_depth events conversions conversion_rate total_revenue average_revenue`)
	scopes := []struct {
		name    string
		filters []api.Filter
	}{
		{name: "everything"},
		{name: "one event", filters: []api.Filter{filter("event", api.Is, "signup")}},
		{name: "one page", filters: []api.Filter{filter("page", api.Is, "/pricing")}},
	}
	for _, scope := range scopes {
		for _, dimension := range append([]string{""}, strings.Fields(everyDimension)...) {
			for _, metric := range metrics {
				for _, companion := range []string{"", "total_revenue"} {
					request := queryRequestRange("2026-10-06", "2026-10-08", nil, scope.filters) // two completed days and an open one
					if dimension != "" {
						request.Dimensions = &[]string{dimension}
					}
					request.Metrics = []api.Metric{api.Metric(metric)}
					if companion != "" {
						request.Metrics = append(request.Metrics, api.Metric(companion))
					}
					response, err := engine.Query(context.Background(), request)
					if err == nil {
						if _, err := json.Marshal(response); err != nil {
							t.Errorf("%s: %v by %q cannot be encoded: %v", scope.name, request.Metrics, dimension, err)
						}
						continue
					}
					answer := httptest.NewRecorder()
					api.WriteQueryError(answer, httptest.NewRequest(http.MethodPost, "/", nil), err)
					if answer.Code != http.StatusBadRequest {
						t.Errorf("%s: %v by %q answers %d: %v", scope.name, request.Metrics, dimension, answer.Code, err)
					}
				}
			}
		}
	}
}

// Revenue by any dimension is the same for completed and for open days, and its
// rows add up to the total.
func TestRevenueByEveryDimension(t *testing.T) {
	pool, engine := setupTiny(t)
	pinTinyClock(engine)
	seedRevenueRows(t, pool)
	// Some rows of the fixture have no value for these; such rows are left out.
	partly := []string{"utm_campaign", "utm_content", "utm_medium", "utm_source", "utm_term"}
	want := map[string]map[string]float64{
		"page": {"/pricing": 10}, "country": {"US": 10}, "device": {"mobile": 10}, "region": {"California": 10}, "browser": {"Chrome": 10},
		"prop:plan": {"pro": 10}, "prop:missing": {"": 10}, "utm_source": {"newsletter": 7.5}, "time": {"2026-10-06": 2.5, "2026-10-07": 7.5},
	}
	for _, dimension := range append(strings.Fields(everyDimension), "prop:missing") {
		if dimension == "goal" || dimension == "prop" {
			continue // see TestRevenueByGoal; prop needs a key
		}
		t.Run(dimension, func(t *testing.T) {
			routes := map[string]query.Route{"completed": query.RouteClosed, "open": query.RouteHot}
			if dimension == "hour" || dimension == "hour_of_day" || dimension == "weekday" {
				delete(routes, "completed") // stored rows of completed days have no hour
			}
			for name, route := range routes {
				request := queryRequest([]string{dimension}, nil)
				request.Metrics = []api.Metric{api.TotalRevenue, api.AverageRevenue}
				response := mustQuery(t, engine.WithForcedRoute(route), request)
				rows, sum := map[string]float64{}, 0.0
				for _, row := range response.Rows {
					amount := row["total_revenue"].(float64)
					rows[row[dimension].(string)] = amount
					sum += amount
				}
				if response.Totals["total_revenue"] != float64(10) || (sum != 10 && !slices.Contains(partly, dimension)) {
					t.Errorf("%s days: rows %v, totals %v, want 10", name, rows, response.Totals)
				}
				for value, amount := range want[dimension] {
					if rows[value] != amount {
						t.Errorf("%s days: %q = %v, want %v (%v)", name, value, rows[value], amount, rows)
					}
				}
			}
		})
	}
}
