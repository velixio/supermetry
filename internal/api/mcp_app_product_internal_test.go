package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appquery"
	"supermetry/internal/privacy"
)

type productReaderStub struct{}

func (productReaderStub) ActiveUsers(context.Context, appquery.Scope, appquery.Filter) (appquery.ActiveUsers, error) {
	return appquery.ActiveUsers{Series: []appquery.ActivePoint{{DAU: 2, WAU: 3, MAU: 4}}, Distinct: 4}, nil
}

func (s productReaderStub) ActiveUsersAndEngagement(ctx context.Context, scope appquery.Scope, f appquery.Filter) (appquery.ActiveUsers, appquery.Engagement, error) {
	active, err := s.ActiveUsers(ctx, scope, f)
	return active, appquery.Engagement{Sessions: 5}, err
}

func mcpProductHandler(mode privacy.Mode) (*mcpQueryStub, func(tool, arguments string) *httptest.ResponseRecorder) {
	queries := &mcpQueryStub{}
	handler := NewMCPHandler(MCPDeps{
		TrackingMode: mode, AppProduct: productReaderStub{}, Query: queries, Sessions: mcpSessionStub{},
		Now: func() time.Time { return time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC) },
	})
	return queries, func(tool, arguments string) *httptest.ResponseRecorder { return callMCPApp(handler, tool, arguments) }
}

func TestMCPProductToolsListed(t *testing.T) {
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, AppProduct: productReaderStub{}})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, mcpAppRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "stats:read"))
	for name := range mcpAppProductToolNames {
		if !strings.Contains(response.Body.String(), `"name":"`+name+`"`) {
			t.Errorf("tool %s is not listed", name)
		}
	}
	bare := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified})
	response = httptest.NewRecorder()
	bare.ServeHTTP(response, mcpAppRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "stats:read"))
	if strings.Contains(response.Body.String(), "get_active_users") {
		t.Error("product tools listed without a product reader")
	}
}

// Review Focus 5: an anonymous instance answers active users and engagement
// but refuses the identity-bearing reads exactly as web projects do.
func TestMCPProductToolsInAnonymousMode(t *testing.T) {
	queries, call := mcpProductHandler(privacy.Anonymous)
	base := `"site":4,"period":"7d"`
	for _, tool := range []string{"get_active_users", "get_product_overview"} {
		if body := call(tool, `{`+base+`}`).Body.String(); strings.Contains(body, `"error"`) || strings.Contains(body, `"isError":true`) {
			t.Errorf("%s refused in anonymous mode: %s", tool, body)
		}
	}
	for tool, extra := range map[string]string{
		"get_retention":    ``,
		"get_funnel":       `,"steps":[{"type":"screen","value":"/a"},{"type":"event","value":"b"}]`,
		"get_user_journey": `,"from_screen":"/a"`,
	} {
		body := call(tool, `{`+base+extra+`}`).Body.String()
		if !strings.Contains(body, ErrAnonymousHistory.Error()) {
			t.Errorf("%s in anonymous mode = %s", tool, body)
		}
	}
	if len(queries.funnels) != 0 {
		t.Errorf("an anonymous funnel reached the engine")
	}
}

// A range that starts before the raw data still kept is the caller's to correct.
func TestMCPProductToolsNameTheFirstAvailableDate(t *testing.T) {
	refused := &RawRangeError{AvailableFrom: time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)}
	handler := NewMCPHandler(MCPDeps{
		TrackingMode: privacy.Identified, AppProduct: productReaderStub{}, Query: &failingQueries{err: refused}, Sessions: mcpSessionStub{},
		Now: func() time.Time { return time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC) },
	})
	for tool, extra := range map[string]string{"get_retention": ``, "get_user_journey": `,"from_screen":"/a"`} {
		if body := callMCPApp(handler, tool, `{"site":4,"period":"7d"`+extra+`}`).Body.String(); !strings.Contains(body, "date range must start on 2026-10-05 or later") {
			t.Errorf("%s = %s", tool, body)
		}
	}
}

func TestMCPProductToolsRejectWebSiteAndForeignSite(t *testing.T) {
	_, call := mcpProductHandler(privacy.Identified)
	if body := call("get_active_users", `{"site":1,"period":"7d"}`).Body.String(); !strings.Contains(body, "not an app") {
		t.Errorf("web site = %s", body)
	}
	if body := call("get_active_users", `{"site":5,"period":"7d"}`).Body.String(); !strings.Contains(body, "site not found") && !strings.Contains(body, "not found") {
		t.Errorf("other org site = %s", body)
	}
}

type groupedProductQuery struct {
	mcpQueryStub
	grouped string
}

func (q *groupedProductQuery) Query(ctx context.Context, request QueryRequest) (QueryResponse, error) {
	resp, err := q.mcpQueryStub.Query(ctx, request)
	if q.grouped != "" {
		resp.Meta.NamesGrouped = ptr((*request.Dimensions)[0] == q.grouped)
	}
	return resp, err
}

func TestMCPProductNamesGrouped(t *testing.T) {
	for _, tc := range []struct {
		tool, grouped string
	}{
		{"get_event_breakdown", ""},
		{"get_event_breakdown", "event"},
		{"get_product_overview", ""},
		{"get_product_overview", "page"},
		{"get_product_overview", "event"},
	} {
		t.Run(tc.tool+"/"+tc.grouped, func(t *testing.T) {
			handler := NewMCPHandler(MCPDeps{
				TrackingMode: privacy.Identified, AppProduct: productReaderStub{},
				Query: &groupedProductQuery{grouped: tc.grouped}, Sessions: mcpSessionStub{},
			})
			response := callMCPApp(handler, tc.tool, `{"site":4,"period":"7d"}`)
			var envelope struct{ Result mcpCallResult }
			decodeMCPResponse(t, response, &envelope)
			var out map[string]any
			if envelope.Result.IsError || len(envelope.Result.Content) != 1 || json.Unmarshal([]byte(envelope.Result.Content[0].Text), &out) != nil {
				t.Fatal(response.Body.String())
			}
			if flag, ok := out["names_grouped"]; ok != (tc.grouped != "") || ok && flag != true {
				t.Errorf("names_grouped = %v for grouped dimension %q", flag, tc.grouped)
			}
		})
	}
}
