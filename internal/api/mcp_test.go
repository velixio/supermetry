package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"supermetry/internal/privacy"
	"testing"
	"time"

	"supermetry/internal/session"
	"supermetry/internal/sites"
)

type mcpQueryStub struct {
	queries []QueryRequest
	funnels []FunnelRequest
}

func (s *mcpQueryStub) Query(_ context.Context, request QueryRequest) (QueryResponse, error) {
	s.queries = append(s.queries, request)
	return QueryResponse{Columns: []string{"visitors"}, Rows: []map[string]any{{"visitors": float64(3)}}, Totals: map[string]float64{"visitors": 3}}, nil
}

func (*mcpQueryStub) Journey(context.Context, JourneyRequest) (JourneyResponse, error) {
	return JourneyResponse{}, nil
}

func (*mcpQueryStub) Retention(context.Context, RetentionRequest) (RetentionResponse, error) {
	return RetentionResponse{}, nil
}

func (s *mcpQueryStub) Funnel(_ context.Context, request FunnelRequest) (FunnelResponse, error) {
	s.funnels = append(s.funnels, request)
	return FunnelResponse{CountBy: FunnelResponseCountBySessions, Steps: []FunnelStepResult{{Step: 1, Count: 3, Conversion: 100}}}, nil
}

type mcpSessionStub struct{}

func (mcpSessionStub) Touch(session.Hit) session.Result            { return session.Result{} }
func (mcpSessionStub) Dirty(int) []session.Snapshot                { return nil }
func (mcpSessionStub) ActiveSince(int32, time.Time) (int, []int32) { return 2, []int32{7} }
func (mcpSessionStub) Restore([]session.Snapshot)                  {}
func (mcpSessionStub) Expire(time.Time) int                        { return 0 }
func (mcpSessionStub) RealtimeSnapshot(_ int32, now time.Time) session.RealtimeSnapshot {
	minutes := make([]session.MinuteVisitors, 30)
	for i := range minutes {
		minutes[i] = session.MinuteVisitors{Minute: now.Add(time.Duration(i-29) * time.Minute), Visitors: i}
	}
	return session.RealtimeSnapshot{
		ActiveVisitors: 2, Pages: []session.ActiveValue{{ID: 7, Visitors: 2}},
		VisitorsPerMinute: minutes, Pageviews: 3,
		RecentActivity: []session.RecentActivity{{Kind: 0, PathID: 7, Timestamp: now}},
	}
}

type mcpRegistry map[int32]sites.Site

func (r mcpRegistry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (r mcpRegistry) Site(id int32) (sites.Site, bool)     { site, ok := r[id]; return site, ok }
func (r mcpRegistry) All() []sites.Site                    { return nil }

func TestMCPHandler_ProtocolMethods(t *testing.T) {
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified})

	t.Run("initialize negotiates current protocol", func(t *testing.T) {
		response := callAuthorizedMCP(t, handler, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("status=%d content-type=%q body=%s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
		}
		var envelope struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
				Capabilities    struct {
					Tools map[string]any `json:"tools"`
				} `json:"capabilities"`
				ServerInfo struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"serverInfo"`
			} `json:"result"`
		}
		decodeMCPResponse(t, response, &envelope)
		if envelope.Result.ProtocolVersion != MCPProtocolVersion || envelope.Result.Capabilities.Tools == nil || envelope.Result.ServerInfo.Name != "supermetry" || envelope.Result.ServerInfo.Version == "" {
			t.Fatalf("unexpected initialize result: %+v", envelope.Result)
		}
	})

	t.Run("ping returns empty result", func(t *testing.T) {
		response := callAuthorizedMCP(t, handler, `{"jsonrpc":"2.0","id":"p","method":"ping"}`)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"result":{}`) {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	})

	t.Run("tools list exposes schemas", func(t *testing.T) {
		response := callAuthorizedMCP(t, handler, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
		var envelope struct {
			Result struct {
				Tools []MCPTool `json:"tools"`
			} `json:"result"`
		}
		decodeMCPResponse(t, response, &envelope)
		want := map[string][]string{
			"get_connection_info": {}, "get_site_context": {"site"}, "get_metric_definitions": {},
			"list_sites": {}, "get_summary": {"site"},
			"get_timeseries": {"site", "period", "interval", "metrics"},
			"get_breakdown":  {"site", "dimension", "metrics", "period"},
			"get_realtime":   {"site"}, "list_goals": {"site"},
			"run_funnel": {"site", "funnel_id", "period"},
		}
		for _, tool := range envelope.Result.Tools {
			required, expected := want[tool.Name]
			if !expected {
				t.Fatalf("unexpected tool %q", tool.Name)
			}
			delete(want, tool.Name)
			if tool.InputSchema["type"] != "object" || tool.InputSchema["properties"] == nil {
				t.Fatalf("tool %s has invalid schema: %#v", tool.Name, tool.InputSchema)
			}
			gotRequired := make([]string, 0)
			if raw, ok := tool.InputSchema["required"].([]any); ok {
				for _, value := range raw {
					gotRequired = append(gotRequired, value.(string))
				}
			}
			if strings.Join(gotRequired, ",") != strings.Join(required, ",") {
				t.Fatalf("tool %s required=%v want=%v", tool.Name, gotRequired, required)
			}
		}
		if len(want) != 0 {
			t.Fatalf("missing tools: %v", want)
		}
		for _, tool := range envelope.Result.Tools {
			if tool.Name == "get_realtime" && !strings.Contains(tool.Description, "30 minutes") {
				t.Fatalf("get_realtime description=%q, want 30 minute window", tool.Description)
			}
		}
	})

	t.Run("notification is accepted without a response body", func(t *testing.T) {
		response := callAuthorizedMCP(t, handler, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		if response.Code != http.StatusAccepted || response.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}
	})
}

func TestMCPHandler_ToolsCall(t *testing.T) {
	query := &mcpQueryStub{}
	resources := http.NewServeMux()
	resources.HandleFunc("GET /api/public/v1/sites", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, map[string]any{"data": []map[string]any{{"id": 1, "name": "Example"}}, "next_cursor": nil})
	})
	resources.HandleFunc("GET /api/public/v1/sites/{site}/goals", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, []map[string]any{{"id": 9, "site_id": 1, "name": "Signup"}})
	})
	resources.HandleFunc("GET /api/public/v1/sites/{site}/funnels", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, []SavedFunnel{{Id: 11, SiteId: 1, Name: "Signup", Steps: []FunnelStep{{Type: Page, Match: "exact", Value: "/"}, {Type: Event, Match: "exact", Value: "signup"}}}})
	})
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: query, Resources: resources, Sessions: mcpSessionStub{}, Now: func() time.Time { return time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC) }})

	tests := []struct{ name, tool, arguments, contains string }{
		{name: "list sites", tool: "list_sites", arguments: `{}`, contains: `Example`},
		{name: "summary", tool: "get_summary", arguments: `{"site":1,"period":"30d","filters":[{"dimension":"country","operator":"is","values":["IN"]}]}`, contains: `visitors`},
		{name: "timeseries", tool: "get_timeseries", arguments: `{"site":1,"period":"7d","interval":"day","metrics":["visitors","pageviews"],"filters":[]}`, contains: `visitors`},
		{name: "breakdown", tool: "get_breakdown", arguments: `{"site":1,"dimension":"page","metrics":["visitors"],"period":"month","filters":[],"limit":5}`, contains: `visitors`},
		{name: "realtime", tool: "get_realtime", arguments: `{"site":1}`, contains: `pageviews_last_30m\":3`},
		{name: "list goals", tool: "list_goals", arguments: `{"site":1}`, contains: `Signup`},
		{name: "run funnel", tool: "run_funnel", arguments: `{"site":1,"funnel_id":11,"period":"7d"}`, contains: `conversion`},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := `{"jsonrpc":"2.0","id":` + string(rune('1'+index)) + `,"method":"tools/call","params":{"name":"` + test.tool + `","arguments":` + test.arguments + `}}`
			response := callAuthorizedMCP(t, handler, body)
			var reply struct{ Result mcpCallResult }
			decodeMCPResponse(t, response, &reply)
			var data map[string]any
			if err := json.Unmarshal(reply.Result.StructuredContent, &data); err != nil {
				t.Fatal(err)
			}
			for _, key := range mcpOutputSchema(test.tool)["required"].([]string) {
				if _, ok := data[key]; !ok {
					t.Fatalf("%s missing %s: %s", test.tool, key, response.Body.String())
				}
			}
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.contains) || !strings.Contains(response.Body.String(), `"type":"text"`) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	if len(query.queries) != 3 || len(query.funnels) != 1 {
		t.Fatalf("query calls=%d funnel calls=%d", len(query.queries), len(query.funnels))
	}
	if got := query.queries[1]; got.Dimensions == nil || len(*got.Dimensions) != 1 || (*got.Dimensions)[0] != "time" {
		t.Fatalf("timeseries request=%+v", got)
	}
}

func TestMCPHandler_Errors(t *testing.T) {
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified})
	tests := []struct {
		name, body string
		code       int
	}{
		{name: "parse error", body: `{`, code: -32700},
		{name: "batch unsupported", body: `[]`, code: -32600},
		{name: "wrong JSON-RPC version", body: `{"jsonrpc":"1.0","id":1,"method":"ping"}`, code: -32600},
		{name: "unknown method", body: `{"jsonrpc":"2.0","id":1,"method":"missing"}`, code: -32601},
		{name: "invalid tool arguments", body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_realtime","arguments":{}}}`, code: -32602},
		{name: "oversized body", body: `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", maxQueryBodyBytes) + `"}}`, code: -32700},
		{name: "null tool arguments", body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites","arguments":null}}`, code: -32602},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := callAuthorizedMCP(t, handler, test.body)
			var envelope struct {
				Error struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			decodeMCPResponse(t, response, &envelope)
			if response.Code != http.StatusOK || envelope.Error.Code != test.code {
				t.Fatalf("status=%d error=%+v body=%s", response.Code, envelope.Error, response.Body.String())
			}
		})

	}

	t.Run("unsupported protocol header is bad request", func(t *testing.T) {
		request := authorizedMCPRequest(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		request.Header.Set("MCP-Protocol-Version", "2099-01-01")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	})

	t.Run("cross-origin request is forbidden", func(t *testing.T) {
		request := authorizedMCPRequest(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		request.Header.Set("Origin", "https://attacker.example")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	})
}

func TestMCPHandler_Authorization(t *testing.T) {
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Sessions: mcpSessionStub{}})

	t.Run("missing principal is unauthorized", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "http://supermetry.test/api/public/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var envelope mcpResponse
		decodeMCPResponse(t, response, &envelope)
		if response.Code != http.StatusOK || envelope.Error == nil || envelope.Error.Code != -32001 || response.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	})

	t.Run("missing stats scope is forbidden", func(t *testing.T) {
		request := authorizedMCPRequest(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
		ctx := context.WithValue(request.Context(), principalContextKey{}, Principal{OrgID: 7, Scopes: []string{"sites:read"}, SiteIDs: []int32{1}})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(ctx))
		var envelope mcpResponse
		decodeMCPResponse(t, response, &envelope)
		if response.Code != http.StatusOK || envelope.Error == nil || envelope.Error.Code != -32003 || !strings.Contains(response.Header().Get("WWW-Authenticate"), `error="insufficient_scope"`) {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	})

	t.Run("missing export scope identifies required scope", func(t *testing.T) {
		request := authorizedMCPRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites","arguments":{}}}`)
		request.Header.Set("Accept", "text/csv")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var envelope mcpResponse
		decodeMCPResponse(t, response, &envelope)
		if response.Code != http.StatusOK || envelope.Error == nil || envelope.Error.Code != -32003 || !strings.Contains(response.Header().Get("WWW-Authenticate"), `scope="data:export"`) {
			t.Fatalf("status=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
		}
	})

	t.Run("foreign and unassigned sites are denied on every site tool", func(t *testing.T) {
		query := &mcpQueryStub{}
		denying := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: query, Resources: http.NewServeMux(), Sessions: mcpSessionStub{}})
		calls := []string{
			`{"name":"get_summary","arguments":{"site":%d,"period":"7d"}}`,
			`{"name":"get_timeseries","arguments":{"site":%d,"period":"7d","interval":"day","metrics":["visitors"]}}`,
			`{"name":"get_breakdown","arguments":{"site":%d,"period":"7d","dimension":"page","metrics":["visitors"]}}`,
			`{"name":"get_realtime","arguments":{"site":%d}}`,
			`{"name":"list_goals","arguments":{"site":%d}}`,
			`{"name":"run_funnel","arguments":{"site":%d,"funnel_id":1,"period":"7d"}}`,
		}
		// Site 2 belongs to another organization; site 3 is in the key's
		// organization but outside its site restriction.
		for _, site := range []int{2, 3} {
			for _, call := range calls {
				body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + fmt.Sprintf(call, site) + `}`
				response := callAuthorizedMCP(t, denying, body)
				var envelope struct {
					Result mcpCallResult `json:"result"`
				}
				decodeMCPResponse(t, response, &envelope)
				if response.Code != http.StatusOK || !envelope.Result.IsError || len(envelope.Result.Content) != 1 || !strings.Contains(envelope.Result.Content[0].Text, "site not found") {
					t.Fatalf("site %d call %s: status=%d body=%s", site, call, response.Code, response.Body.String())
				}
			}
		}
		if len(query.queries) != 0 || len(query.funnels) != 0 {
			t.Fatalf("denied calls reached the query engine: queries=%d funnels=%d", len(query.queries), len(query.funnels))
		}
	})
}

func callAuthorizedMCP(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := authorizedMCPRequest(body)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func authorizedMCPRequest(body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "http://supermetry.test/api/public/v1/mcp", strings.NewReader(body))
	principal := Principal{OrgID: 7, Scopes: []string{"stats:read"}, SiteIDs: []int32{1}}
	registry := mcpRegistry{1: {ID: 1, OrgID: 7, TZ: time.UTC}, 2: {ID: 2, OrgID: 8, TZ: time.UTC}, 3: {ID: 3, OrgID: 7, TZ: time.UTC}}
	ctx := context.WithValue(request.Context(), principalContextKey{}, principal)
	ctx = context.WithValue(ctx, registryContextKey{}, sites.Registry(registry))
	return request.WithContext(ctx)
}

func decodeMCPResponse(t *testing.T, response *httptest.ResponseRecorder, target any) {
	t.Helper()
	if err := json.Unmarshal(response.Body.Bytes(), target); err != nil {
		t.Fatalf("decode %q: %v", response.Body.String(), err)
	}
}

func TestMCPTimeseriesFullYear(t *testing.T) {
	query := &mcpQueryStub{}
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: query})
	response := callAuthorizedMCP(t, handler, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_timeseries","arguments":{"site":1,"period":"12mo","interval":"day","metrics":["pageviews"]}}}`)
	if len(query.queries) != 1 {
		t.Fatal(response.Body.String())
	}
	if limit := query.queries[0].Limit; limit == nil || *limit != 366 {
		t.Fatalf("expected a bounded leap year of daily rows, got limit %v", limit)
	}
}

type pagedMCPQuery struct{ mcpQueryStub }

func (*pagedMCPQuery) Query(context.Context, QueryRequest) (QueryResponse, error) {
	cursor := "more"
	return QueryResponse{NextCursor: &cursor}, nil
}

func TestMCPReportsOmittedRows(t *testing.T) {
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: &pagedMCPQuery{}})
	response := callAuthorizedMCP(t, handler, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_breakdown","arguments":{"site":1,"period":"12mo","dimension":"page","metrics":["pageviews"],"limit":1}}}`)
	if !strings.Contains(response.Body.String(), "rows omitted") || !strings.Contains(response.Body.String(), "next_cursor") {
		t.Fatal(response.Body.String())
	}
}

func TestMCPReportMetadata(t *testing.T) {
	h := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: &pagedMCPQuery{}, Now: func() time.Time { return time.Date(2026, 3, 9, 1, 30, 0, 0, time.UTC) }})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"progressToken":1},"name":"get_breakdown","arguments":{"site":1,"period":"7d","metrics":["bounce_rate","visit_duration"],"dimension":"page"}}}`
	request := authorizedMCPRequest(body)
	tz, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	registry := mcpRegistry{1: {ID: 1, OrgID: 7, TZ: tz}}
	request = request.WithContext(context.WithValue(request.Context(), registryContextKey{}, sites.Registry(registry)))
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	var reply struct{ Result mcpCallResult }
	decodeMCPResponse(t, response, &reply)
	var out mcpQueryResult
	if err := json.Unmarshal(reply.Result.StructuredContent, &out); err != nil {
		t.Fatal(response.Body.String())
	}
	m := out.Report
	if len(reply.Result.Content) != 2 || reply.Result.Content[0].Text != string(reply.Result.StructuredContent) || m.From != "2026-03-02" || m.To != "2026-03-08" || m.Timezone != tz.String() || m.Open == nil || !*m.Open || !m.Truncated || m.Units["bounce_rate"] != "percent" || m.Units["visit_duration"] != "seconds" {
		t.Fatal(response.Body.String())
	}
}

func TestMCPLegacyAndModernDiscovery(t *testing.T) {
	h := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified})
	init := callAuthorizedMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","_meta":{}}}`)
	if !strings.Contains(init.Body.String(), `"protocolVersion":"2025-03-26"`) || !strings.Contains(init.Body.String(), `"instructions"`) {
		t.Fatal(init.Body.String())
	}
	for _, version := range []string{mcpLegacyProtocolVersion, MCPProtocolVersion} {
		for _, step := range []struct{ body, field string }{
			{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, `"outputSchema"`},
			{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_connection_info"}}`, `"structuredContent"`},
		} {
			req := authorizedMCPRequest(step.body)
			req.Header.Set("MCP-Protocol-Version", version)
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			if !strings.Contains(res.Body.String(), `"result"`) || strings.Contains(res.Body.String(), step.field) != (version == MCPProtocolVersion) {
				t.Fatal(res.Body.String())
			}
		}
	}
}

func TestMCPSitesOpaqueCursor(t *testing.T) {
	called := false
	resources := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		q := r.URL.Query()
		if q.Get("cursor") != "a+b&limit=200" || len(q["limit"]) != 1 || q.Get("limit") != "100" {
			t.Fatalf("query=%v", q)
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"data": []any{}})
	})
	h := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Resources: resources})
	res := callAuthorizedMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites","arguments":{"cursor":"a+b&limit=200"}}}`)
	if !called || !strings.Contains(res.Body.String(), `"structuredContent"`) {
		t.Fatal(res.Body.String())
	}
}

func TestMCPGroupIndependence(t *testing.T) {
	for scope, tool := range map[string]string{"mcp:app": "get_app_overview", "mcp:logs": "search_logs", "mcp:realtime": "get_realtime"} {
		p := Principal{Scopes: []string{"stats:read", "mcp:only", scope}}
		req := authorizedMCPRequest("{}")
		req = req.WithContext(context.WithValue(req.Context(), principalContextKey{}, p))
		for _, name := range []string{"get_app_overview", "search_logs", "get_realtime", "future_tool"} {
			if mcpToolAllowed(req, name) != (name == tool) {
				t.Fatalf("unexpected %s access to %s", scope, name)
			}
		}
	}
	dims := []string{"prop:contact"}
	filters := []Filter{{Dimension: "prop:email"}}
	for _, query := range []QueryRequest{{Dimensions: &dims}, {Filters: &filters}, {Metrics: []Metric{"total_revenue"}}} {
		if validateMCPDimensions(query) == nil {
			t.Fatalf("unexpected query grant: %+v", query)
		}
	}
}

func TestMCPReportPinsYesterdayBeforeMidnight(t *testing.T) {
	query := &mcpQueryStub{}
	now := time.Date(2026, 10, 8, 23, 59, 59, 0, time.UTC)
	h := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: query, Now: func() time.Time {
		instant := now
		now = now.Add(time.Minute)
		return instant
	}})
	rec := callAuthorizedMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_summary","arguments":{"site":1,"period":"yesterday"}}}`)
	if len(query.queries) != 1 {
		t.Fatal(rec.Body.String())
	}
	q := query.queries[0]
	if q.Period != nil || q.DateRange == nil || q.DateRange.From.Time.Format(time.DateOnly) != "2026-10-07" || !strings.Contains(rec.Body.String(), `"date_to":"2026-10-07"`) {
		t.Fatal(rec.Body.String())
	}
}

func TestMCPResourceHeaderIsolation(t *testing.T) {
	called := false
	resources := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Fatal("unexpected resource headers")
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"data": []any{}})
	})
	h := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Resources: resources})
	req := authorizedMCPRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sites"}}`)
	req.Header.Set("Authorization", "Bearer test")
	req.Header.Set("Cookie", "session=private")
	req.Header.Set("X-Forwarded-For", "192.0.2.1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !called || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(rec.Body.String())
	}
}

func TestMCPOriginRequiresSingleHTTPOrigin(t *testing.T) {
	for _, origins := range [][]string{{"https://supermetry.test/path"}, {"https://user@supermetry.test"}, {"ftp://supermetry.test"}, {"https://supermetry.test", "https://other.test"}, {""}} {
		r := authorizedMCPRequest("{}")
		r.Header["Origin"] = origins
		if validMCPOrigin(r) {
			t.Errorf("accepted %v", origins)
		}
	}
	for _, origin := range []string{"https://supermetry.test", "http://supermetry.test"} {
		r := authorizedMCPRequest("{}")
		r.Header.Set("Origin", origin)
		if !validMCPOrigin(r) {
			t.Errorf("rejected %s", origin)
		}
	}
}

func TestMCPDedicatedDimensionPolicy(t *testing.T) {
	for _, dim := range []string{"prop", "prop:private", "future_dimension", "goal_id", "cohort", "page"} {
		dimensions := []string{dim}
		filters := []Filter{{Dimension: dim}}
		if (validateMCPDimensions(QueryRequest{Dimensions: &dimensions}) == nil) != (dim == "page") {
			t.Errorf("unexpected breakdown access for %s", dim)
		}
		if (validateMCPDimensions(QueryRequest{Filters: &filters}) == nil) != (dim == "page" || dim == "goal_id" || dim == "cohort") {
			t.Errorf("unexpected filter access for %s", dim)
		}
	}
}
