package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/ingest"
)

// refusingQuery answers every raw-data report the way the engine does for a
// range that starts too early.
type refusingQuery struct {
	queryStub
	err error
}

func (q refusingQuery) Query(context.Context, api.QueryRequest) (api.QueryResponse, error) {
	return api.QueryResponse{}, q.err
}

func (q refusingQuery) Retention(context.Context, api.RetentionRequest) (api.RetentionResponse, error) {
	return api.RetentionResponse{}, q.err
}

func (q refusingQuery) Vitals(context.Context, api.VitalsRequest) (api.VitalsResponse, error) {
	return api.VitalsResponse{}, q.err
}

func (q refusingQuery) Events(context.Context, api.EventExploreRequest) (api.EventExploreList, error) {
	return api.EventExploreList{}, q.err
}

func (q refusingQuery) Properties(context.Context, api.PropertyExploreRequest) ([]api.PropertyKeyCount, error) {
	return nil, q.err
}

func (q refusingQuery) PropertyValues(context.Context, api.PropertyValueExploreRequest) ([]api.PropertyValueCount, error) {
	return nil, q.err
}

func (q refusingQuery) Suggestions(context.Context, api.SuggestionExploreRequest) ([]api.Suggestion, error) {
	return nil, q.err
}

// Every report that needs raw data gives the same answer to a range that starts
// too early: a 400 that names the first usable date.
func TestRawReportsNameTheFirstAvailableDate(t *testing.T) {
	refused := fmt.Errorf("load report: %w", &api.RawRangeError{AvailableFrom: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), RetentionDays: 30})
	principal := api.Principal{OrgID: 7, Scopes: []string{"stats:read", "profiles:read", "data:export"}, SiteIDs: []int32{1}}
	router := identifiedRouter(api.Deps{
		Config:      config.Config{},
		Query:       refusingQuery{err: refused},
		Revenue:     &revenueStub{err: refused},
		Cohorts:     &cohortStub{err: refused},
		PublicAuth:  principalAuth{principal: principal},
		PrivateAuth: principalAuth{principal: principal},
		Sites:       orgSites{1: {ID: 1, OrgID: 7, TZ: time.UTC, Retention: 30}},
		RateLimiter: ingest.NewTokenBuckets(0, 30),
	})
	const days = "from=2026-06-01&to=2026-10-05"
	const body = `{"site_id":1,"date_range":{"from":"2026-06-01","to":"2026-10-05"}`
	for _, test := range []struct{ name, method, path, body, accept string }{
		{name: "revenue report", path: "/api/private/sites/1/revenue/report?breakdown=source&" + days},
		{name: "revenue export", path: "/api/private/sites/1/revenue/report?breakdown=source&" + days, accept: "text/csv"},
		{name: "revenue customers", path: "/api/private/sites/1/revenue/customers?" + days},
		{name: "power users", path: "/api/private/sites/1/power-users?" + days},
		{name: "query by hour", method: http.MethodPost, path: "/api/public/v1/query", body: body + `,"metrics":["visitors"],"dimensions":["hour"]}`},
		{name: "breakdown by weekday", path: "/api/public/v1/stats/breakdown?site_id=1&dimension=weekday&period=30d"},
		{name: "retention", method: http.MethodPost, path: "/api/public/v1/retention/query", body: body + `,"interval":"week"}`},
		{name: "web vitals", method: http.MethodPost, path: "/api/public/v1/vitals/query", body: body + `}`},
		{name: "events", path: "/api/public/v1/sites/1/events?" + days},
		{name: "properties", path: "/api/public/v1/sites/1/properties?" + days},
		{name: "property values", path: "/api/public/v1/sites/1/properties/plan/values?" + days},
		{name: "suggestions", path: "/api/public/v1/sites/1/suggestions?dimension=page&q=a&" + days},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.method == "" {
				test.method = http.MethodGet
			}
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			if test.accept != "" {
				request.Header.Set("Accept", test.accept)
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			assertRecorderProblem(t, response, http.StatusBadRequest)
			var problem struct {
				Type          string `json:"type"`
				Detail        string `json:"detail"`
				AvailableFrom string `json:"available_from"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
				t.Fatal(err)
			}
			if problem.AvailableFrom != "2026-10-01" || !strings.HasPrefix(problem.Detail, "date range must start on 2026-10-01 or later") ||
				problem.Type != "https://supermetry.com/problems/bad-request" {
				t.Errorf("problem = %+v", problem)
			}
		})
	}

	t.Run("mcp tool", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_breakdown","arguments":{"site":1,"dimension":"weekday","metrics":["visitors"],"period":"30d"}}}`
		request := httptest.NewRequest(http.MethodPost, "/api/public/v1/mcp", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if !strings.Contains(response.Body.String(), "date range must start on 2026-10-01 or later") {
			t.Errorf("status=%d body=%s", response.Code, response.Body.String())
		}
	})
}

func TestRawRangeErrorKeepsItsCause(t *testing.T) {
	cause := errors.New("session timeline is gone")
	err := &api.RawRangeError{AvailableFrom: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Cause: cause}
	if !errors.Is(err, cause) || err.Error() != "session timeline is gone: raw data is available from 2026-10-01" {
		t.Errorf("error = %v", err)
	}
}
