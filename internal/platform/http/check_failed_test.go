package platformhttp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/ingest"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authn"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

// While the database cannot say whether a session or key is valid, the answer is
// 503: a 401 would tell the dashboard that the person is signed out.
func TestAFailedSignInCheckIsNotAMissingSignIn(t *testing.T) {
	f := newMembershipHTTPFixture(t)
	ctx := context.Background()
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.CreateSession(ctx, f.data.Pool, store.UserSession{IDHash: platformcrypto.HashToken("expired-session"), UserID: f.users["owner"], CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour), DeviceLabel: "Test"}); err != nil {
		t.Fatal(err)
	}
	a, k, o := platformauth.New(f.data, &mail.Fake{}, box, "https://supermetry.example"), keys.New(f.data), orgs.New(f.data)
	t.Cleanup(k.Close)
	key, _, err := k.Create(ctx, authz.Principal{UserID: f.users["owner"], OrgID: f.orgID, Role: authz.RoleOwner}, "key", []string{"stats:read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	platform := platformhttp.New(platformhttp.Deps{Auth: a, Store: f.data, Orgs: o, Keys: k, Sites: siteRegistry{},
		Invites:       invites.New(f.data, users.New(f.data), &mail.Fake{}, "https://supermetry.example"),
		Authenticator: platformhttp.NewAuthenticator(a, k, nil, o)})
	apiAuth := authn.New(a, k, nil, o)
	router := api.NewRouter(api.Deps{Config: config.Config{}, RateLimiter: ingest.NewTokenBuckets(0, 1000), PublicAuth: apiAuth, PrivateAuth: apiAuth, Platform: platform, Sites: siteRegistry{}})
	address := 0
	send := func(route, credential string) *httptest.ResponseRecorder {
		method, path, _ := strings.Cut(route, " ")
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		address++
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1", address)
		r.Header.Set("Content-Type", "application/json")
		if strings.HasPrefix(path, "/api/public/") {
			r.Header.Set("Authorization", "Bearer "+credential)
		} else {
			r.Header.Set("X-CSRF-Token", "token")
			r.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
			r.AddCookie(&http.Cookie{Name: platformauth.CookieName, Value: credential})
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	account := []string{
		"GET /api/private/me", "DELETE /api/private/me/sessions",
		"GET /api/private/auth/email-change/confirm?token=t", "POST /api/private/auth/email-change/confirm",
		"POST /api/private/invitations/t/accept",
	}
	organization := []string{
		fmt.Sprintf("GET /api/private/orgs/%d/members", f.orgID), "POST /api/private/query",
		fmt.Sprintf("GET /api/private/realtime/stream?site_id=%d", f.siteID),
	}
	public := []string{"GET /api/public/v1/stats/summary?site_id=1&period=7d", "POST /api/public/v1/mcp", "GET /api/public/v1/sites"}

	for table, c := range map[string]struct {
		routes     []string
		credential string
	}{
		"user_sessions": {append(account, organization...), "owner-session"},
		"users":         {append(account, organization...), "owner-session"},
		"memberships":   {organization, "owner-session"},
		"api_keys":      {public, key},
	} {
		rename := func(from, to string) {
			t.Helper()
			if _, err := f.data.Pool.Exec(ctx, `alter table `+from+` rename to `+to); err != nil {
				t.Fatal(err)
			}
		}
		rename(table, "gone")
		for _, route := range c.routes {
			w := send(route, c.credential)
			body := w.Body.String()
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || len(w.Result().Cookies()) != 0 || w.Header().Get("WWW-Authenticate") != "" {
				t.Errorf("without %s, %s: status %d, headers %v, body %s", table, route, w.Code, w.Header(), body)
			}
			if strings.Contains(body, table) || strings.Contains(body, "SQLSTATE") || strings.Contains(body, "relation") {
				t.Errorf("without %s, %s: the answer names the cause: %s", table, route, body)
			}
		}
		rename("gone", table)
	}

	for _, route := range []string{"GET /api/private/me", organization[0], organization[1], organization[2]} {
		for _, credential := range []string{"unknown-session", "expired-session"} {
			if w := send(route, credential); w.Code != http.StatusUnauthorized || w.Header().Get("Retry-After") != "" {
				t.Errorf("%s with an %s: status %d", route, credential, w.Code)
			}
		}
		if w := send(route, "owner-session"); w.Code == http.StatusUnauthorized || w.Code == http.StatusServiceUnavailable {
			t.Errorf("%s after the failure: status %d %s", route, w.Code, w.Body)
		}
	}
	for _, route := range []string{public[0], public[2]} {
		if w := send(route, key+"x"); w.Code != http.StatusUnauthorized {
			t.Errorf("%s with an unknown key: status %d", route, w.Code)
		}
		if w := send(route, key); w.Code == http.StatusUnauthorized || w.Code == http.StatusServiceUnavailable {
			t.Errorf("%s after the failure: status %d %s", route, w.Code, w.Body)
		}
	}
}
