package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/store"
	"supermetry/internal/testapi"
)

// Exercise setup through the production router, including the nested platform
// request for list_sites, direct discovery, analytics and credential revocation.
func TestMCPConnectionLifecycle(t *testing.T) {
	env := testapi.New(t)
	org := env.Org(t)
	web := env.SiteInTimezone(t, org, "America/New_York")
	other := env.Site(t, org)
	manager := keys.New(&store.Store{Pool: env.Pool})
	defer manager.Close()
	owner := authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}
	expiry := time.Now().Add(24 * time.Hour)
	key, info, err := manager.Create(context.Background(), owner, "MCP setup", []string{"stats:read", "mcp:only"}, []int32{web.ID}, &expiry)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ name, args, want string }{
		{"get_connection_info", "{}", "connected"},
		{"list_sites", "{}", web.PublicID},
		{"get_site_context", `{"site":` + web.String() + `}`, "America/New_York"},
		{"get_summary", `{"site":` + web.String() + `,"period":"yesterday"}`, "visitors"},
	} {
		r := mcpCall(t, env, key, step.name, step.args)
		var reply struct {
			Result struct {
				Structured json.RawMessage `json:"structuredContent"`
				IsError    bool            `json:"isError"`
			}
		}
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &reply) != nil || reply.Result.IsError ||
			step.name == "get_connection_info" && !strings.Contains(string(reply.Result.Structured), expiry.UTC().Format("2006-01-02T15:04")) ||
			strings.Contains(string(r.Body), "exclude_ips") || !strings.Contains(string(reply.Result.Structured), step.want) || strings.Contains(string(r.Body), other.PublicID) {
			t.Fatalf("%s: HTTP %d %s", step.name, r.Status, r.Body)
		}
	}
	for _, scope := range []string{"mcp:app", "mcp:logs", "mcp:realtime"} {
		granted, _, err := manager.Create(t.Context(), owner, scope, []string{"stats:read", "mcp:only", scope}, []int32{web.ID}, &expiry)
		if err != nil {
			t.Fatal(err)
		}
		r := mcpCall(t, env, granted, "get_connection_info", "{}")
		for group, tool := range map[string]string{"mcp:app": "get_app_overview", "mcp:logs": "search_logs", "mcp:realtime": "get_realtime"} {
			if strings.Contains(string(r.Body), tool) != (group == scope) {
				t.Fatalf("tool group %s: %s", scope, r.Body)
			}
		}
	}
	for _, name := range []string{"get_realtime", "search_logs", "get_app_overview"} {
		if r := mcpCall(t, env, key, name, "{}"); !strings.Contains(string(r.Body), "-32601") {
			t.Fatalf("restricted %s call: %s", name, r.Body)
		}
	}
	for _, scopes := range [][]string{{"stats:read", "mcp:logs"}, {"mcp:only"}, {"stats:read", "mcp:only", "keys:manage"}} {
		if _, _, err := manager.Create(t.Context(), owner, "invalid", scopes, []int32{web.ID}, &expiry); err == nil {
			t.Fatalf("issued invalid scopes %v", scopes)
		}
	}
	for _, sites := range [][]int32{nil, {web.ID}} {
		var until *time.Time
		if sites == nil {
			until = &expiry
		}
		if _, _, err := manager.Create(t.Context(), owner, "invalid", info.Scopes, sites, until); err == nil {
			t.Fatal("unbounded grant accepted")
		}
	}
	successor, next, err := manager.Roll(t.Context(), owner, info.ID, 0)
	if err != nil || next.ExpiresAt == nil {
		t.Fatalf("roll: %v", err)
	}
	if r := mcpCall(t, env, key, "get_connection_info", "{}"); !strings.Contains(string(r.Body), "-32001") {
		t.Fatal("replaced key active")
	}
	key, info = successor, next
	if r := mcpCall(t, env, key, "get_connection_info", "{}"); !strings.Contains(string(r.Body), "connected") || strings.Contains(string(r.Body), "get_realtime") {
		t.Fatalf("invalid successor: %s", r.Body)
	}
	rest := env.Do(t, testapi.Req{Method: http.MethodGet, Path: "/api/public/v1/sites", APIKey: key})
	if rest.Status != http.StatusForbidden && rest.Status != http.StatusUnauthorized {
		t.Fatalf("dedicated credential on REST: %d", rest.Status)
	}
	if err := manager.Revoke(context.Background(), owner, info.ID); err != nil {
		t.Fatal(err)
	}
	if r := mcpCall(t, env, key, "get_connection_info", "{}"); !strings.Contains(string(r.Body), "-32001") {
		t.Fatalf("expected revoked connection to fail authentication: %d %s", r.Status, r.Body)
	}
}
