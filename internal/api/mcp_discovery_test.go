package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/privacy"
	"supermetry/internal/sites"
)

func TestMCPDiscovery(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	h := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Now: func() time.Time {
		return time.Date(2026, 3, 9, 4, 15, 0, 0, time.UTC) // Just after midnight following a 23-hour day.
	}})
	call := func(name, args string) *httptest.ResponseRecorder {
		req := authorizedMCPRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`)
		registry := req.Context().Value(registryContextKey{}).(mcpRegistry)
		registry[1] = sites.Site{ID: 1, OrgID: 7, Kind: sites.KindPixel, TZ: zone, Retention: 30, PublicID: "hidden-site-id"}
		p := Principal{OrgID: 7, Scopes: []string{"stats:read", "mcp:only"}, SiteIDs: []int32{1}, CredentialID: "hidden-key-id"}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(context.WithValue(req.Context(), principalContextKey{}, p)))
		if strings.Contains(rec.Body.String(), "hidden-") {
			t.Fatalf("internal identifier in %s", rec.Body.String())
		}
		return rec
	}
	var envelope struct {
		Result struct {
			Content []mcpTextContent
		}
	}
	read := func(name, args string, dst any) {
		t.Helper()
		rec := call(name, args)
		decodeMCPResponse(t, rec, &envelope)
		if len(envelope.Result.Content) == 0 || json.Unmarshal([]byte(envelope.Result.Content[0].Text), dst) != nil {
			t.Fatalf("bad discovery output: %s", rec.Body.String())
		}
	}
	var info struct {
		Status     string
		Tools      []string
		MCPOnly    bool   `json:"mcp_only"`
		SiteAccess string `json:"site_access"`
	}
	read("get_connection_info", "{}", &info)
	if info.Status != "connected" || !info.MCPOnly || info.SiteAccess != "selected" || slices.Contains(info.Tools, "get_realtime") || !slices.Contains(info.Tools, "get_summary") {
		t.Fatalf("incorrect permissions: %+v", info)
	}
	var site map[string]any
	read("get_site_context", `{"site":1}`, &site)
	if site["today"] != "2026-03-09" || site["last_complete_day"] != "2026-03-08" || site["timezone"] != zone.String() || site["kind"] != "pixel" || site["retention_days"] != float64(30) {
		t.Fatalf("incorrect reporting context: %v", site)
	}
	for _, id := range []string{"2", "3", "999"} {
		if rec := call("get_site_context", `{"site":`+id+`}`); !strings.Contains(rec.Body.String(), "site not found") {
			t.Fatalf("site existence leaked: %s", rec.Body.String())
		}
	}
	for name := range mcpDiscoveryToolNames {
		if rec := call(name, `{"site":1,"unexpected":true}`); !strings.Contains(rec.Body.String(), "-32602") {
			t.Fatalf("unexpected arguments accepted: %s", rec.Body.String())
		}
	}
	var definitions struct {
		Metrics map[string]mcpMetricDefinition
	}
	read("get_metric_definitions", "{}", &definitions)
	if definitions.Metrics["visit_duration"].Unit != "seconds" || definitions.Metrics["conversion_rate"].Unit != "percent" || !strings.Contains(definitions.Metrics["conversion_rate"].Definition, "visitors") {
		t.Fatalf("unexpected metric semantics: %+v", definitions)
	}
	for _, tool := range mcpTools() {
		if tool.Name != "get_timeseries" {
			continue
		}
		metrics := tool.InputSchema["properties"].(map[string]any)["metrics"].(map[string]any)
		for _, name := range metrics["items"].(map[string]any)["enum"].([]string) {
			if definitions.Metrics[name].Definition == "" || mcpMetricUnit(name) == "" {
				t.Errorf("missing definition for %s", name)
			}
		}
	}
}
