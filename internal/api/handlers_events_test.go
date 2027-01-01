package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/ingest"
	"supermetry/internal/sites"
)

type eventsExploreStub struct {
	queryStub
	suggestionModes []api.AutomaticEvents
	eventsRequests  []api.EventExploreRequest
	propertyFilters [][]api.Filter
}

func (s *eventsExploreStub) Events(_ context.Context, request api.EventExploreRequest) (api.EventExploreList, error) {
	s.eventsRequests = append(s.eventsRequests, request)
	return api.EventExploreList{Data: []api.EventExploreItem{{
		Ts: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC), Kind: api.ExploreEvent,
		Name: "signup", Page: "/pricing", Country: "US", Device: "desktop", Browser: "Chrome", Source: "Google",
	}}}, nil
}

func (s *eventsExploreStub) Properties(_ context.Context, req api.PropertyExploreRequest) ([]api.PropertyKeyCount, error) {
	s.propertyFilters = append(s.propertyFilters, req.Filters)
	return []api.PropertyKeyCount{{Key: "plan", Events: 3}}, nil
}

func (s *eventsExploreStub) PropertyValues(_ context.Context, req api.PropertyValueExploreRequest) ([]api.PropertyValueCount, error) {
	s.propertyFilters = append(s.propertyFilters, req.Filters)
	return []api.PropertyValueCount{{Value: "pro", Events: 2}}, nil
}

func (s *eventsExploreStub) Suggestions(_ context.Context, req api.SuggestionExploreRequest) ([]api.Suggestion, error) {
	s.suggestionModes = append(s.suggestionModes, req.Automatic)
	return []api.Suggestion{{Value: "/pricing", Count: 4}}, nil
}

func TestEventsExploreRoutesReturnAllResources(t *testing.T) {
	service := &eventsExploreStub{}
	router := newEventsExploreRouter(service, api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}})
	tests := []struct {
		name, path, contains string
	}{
		{name: "events", path: "/api/public/v1/sites/1/events?from=2026-10-01&to=2026-10-08&name=signup&filter=country:is:US&limit=25", contains: `"name":"signup"`},
		{name: "properties", path: "/api/public/v1/sites/1/properties?from=2026-10-01&to=2026-10-08&event=signup", contains: `"key":"plan"`},
		{name: "property values", path: "/api/public/v1/sites/1/properties/plan/values?from=2026-10-01&to=2026-10-08&event=signup", contains: `"value":"pro"`},
		{name: "suggestions", path: "/api/public/v1/sites/1/suggestions?from=2026-10-01&to=2026-10-08&dimension=page&q=pri", contains: `"value":"/pricing"`},
		{name: "private events", path: "/api/private/sites/1/events?from=2026-10-01&to=2026-10-08", contains: `"name":"signup"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK || !json.Valid(response.Body.Bytes()) || !strings.Contains(response.Body.String(), tt.contains) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	request := service.eventsRequests[0]
	if request.Name != "signup" || request.Limit != 25 || len(request.Filters) != 1 || request.Filters[0].Dimension != "country" {
		t.Fatalf("events request = %+v", request)
	}
}

func TestSuggestionAutomaticEvents(t *testing.T) {
	service := &eventsExploreStub{}
	router := newEventsExploreRouter(service, api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}})
	for _, mode := range []string{"hide", "show", "invalid"} {
		request := httptest.NewRequest(http.MethodGet, "/api/private/sites/1/suggestions?from=2026-10-01&to=2026-10-08&dimension=event&automatic="+mode, nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if mode == "invalid" {
			if response.Code != http.StatusBadRequest {
				t.Fatalf("invalid automatic status = %d", response.Code)
			}
		} else if response.Code != http.StatusOK {
			t.Fatalf("automatic=%s status = %d", mode, response.Code)
		}
	}
	if got := service.suggestionModes; len(got) != 2 || got[0] != api.Hide || got[1] != api.Show {
		t.Fatalf("suggestion modes = %v", got)
	}
}

func TestPropertyRoutesUseEventFilters(t *testing.T) {
	service := &eventsExploreStub{}
	router := newEventsExploreRouter(service, api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}})
	for _, path := range []string{"/api/public/v1/sites/1/properties", "/api/private/sites/1/properties/plan/values"} {
		for query, want := range map[string]int{"country:is:DE&filter=page:is:/pricing": 200, "broken": 400, "visitor_id:is:1": 400} {
			request := httptest.NewRequest(http.MethodGet, path+"?from=2026-10-01&to=2026-10-08&filter="+query, nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != want {
				t.Fatalf("%s %s: status %d, want %d", path, query, response.Code, want)
			}
		}
	}
	if len(service.propertyFilters) != 2 {
		t.Fatalf("requests = %v", service.propertyFilters)
	}
	for _, filters := range service.propertyFilters {
		if len(filters) != 2 || filters[0].Dimension != "country" || filters[0].Values[0] != "DE" || filters[1].Dimension != "page" {
			t.Fatalf("filters = %+v", filters)
		}
	}
}

func TestEventsExploreRoutesValidateAndAuthorize(t *testing.T) {
	tests := []struct {
		name      string
		principal api.Principal
		path      string
		want      int
	}{
		{name: "missing scope", principal: api.Principal{OrgID: 7, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/events?from=2026-10-01&to=2026-10-08", want: http.StatusForbidden},
		{name: "foreign site", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/2/events?from=2026-10-01&to=2026-10-08", want: http.StatusNotFound},
		{name: "properties missing scope", principal: api.Principal{OrgID: 7, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/properties?from=2026-10-01&to=2026-10-08", want: http.StatusForbidden},
		{name: "properties foreign site", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/2/properties?from=2026-10-01&to=2026-10-08", want: http.StatusNotFound},
		{name: "property values missing scope", principal: api.Principal{OrgID: 7, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/properties/plan/values?from=2026-10-01&to=2026-10-08", want: http.StatusForbidden},
		{name: "property values foreign site", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/2/properties/plan/values?from=2026-10-01&to=2026-10-08", want: http.StatusNotFound},
		{name: "suggestions missing scope", principal: api.Principal{OrgID: 7, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/suggestions?from=2026-10-01&to=2026-10-08&dimension=page", want: http.StatusForbidden},
		{name: "suggestions foreign site", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/2/suggestions?from=2026-10-01&to=2026-10-08&dimension=page", want: http.StatusNotFound},
		{name: "invalid date", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/events?from=bad&to=2026-10-08", want: http.StatusBadRequest},
		{name: "reverse range", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/properties?from=2026-10-09&to=2026-10-08", want: http.StatusBadRequest},
		{name: "invalid filter", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/events?from=2026-10-01&to=2026-10-08&filter=broken", want: http.StatusBadRequest},
		{name: "event name too long", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/events?from=2026-10-01&to=2026-10-08&name=" + strings.Repeat("x", 2001), want: http.StatusBadRequest},
		{name: "property event too long", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/properties?from=2026-10-01&to=2026-10-08&event=" + strings.Repeat("x", 2001), want: http.StatusBadRequest},
		{name: "property key too long", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/properties/" + strings.Repeat("x", 2001) + "/values?from=2026-10-01&to=2026-10-08", want: http.StatusBadRequest},
		{name: "missing dimension", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/suggestions?from=2026-10-01&to=2026-10-08", want: http.StatusBadRequest},
		{name: "foreign site before validation", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/2/suggestions?from=bad", want: http.StatusNotFound},
		{name: "empty property suggestion key", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/suggestions?from=2026-10-01&to=2026-10-08&dimension=prop:", want: http.StatusBadRequest},
		{name: "empty property filter key", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/events?from=2026-10-01&to=2026-10-08&filter=prop::is:x", want: http.StatusBadRequest},
		{name: "unknown suggestion dimension", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/suggestions?from=2026-10-01&to=2026-10-08&dimension=visitor_id", want: http.StatusBadRequest},
		{name: "suggestion query too long", principal: api.Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}, path: "/api/public/v1/sites/1/suggestions?from=2026-10-01&to=2026-10-08&dimension=page&q=" + strings.Repeat("x", 2001), want: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			router := newEventsExploreRouter(&eventsExploreStub{}, tt.principal)
			request := httptest.NewRequest(http.MethodGet, tt.path, nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != tt.want || response.Header().Get("Content-Type") != "application/problem+json" {
				t.Fatalf("status=%d content-type=%q body=%s, want %d", response.Code, response.Header().Get("Content-Type"), response.Body.String(), tt.want)
			}
		})
	}
}

func newEventsExploreRouter(service *eventsExploreStub, principal api.Principal) http.Handler {
	registry := orgSites{
		1: sites.Site{ID: 1, OrgID: 7, TZ: time.UTC, Retention: db.Ret30},
		2: sites.Site{ID: 2, OrgID: 8, TZ: time.UTC, Retention: db.Ret30},
	}
	return identifiedRouter(api.Deps{
		Config: config.Config{}, Query: service,
		PublicAuth: principalAuth{principal: principal}, PrivateAuth: principalAuth{principal: principal},
		Sites: registry, RateLimiter: ingest.NewTokenBuckets(0, 30),
	})
}
