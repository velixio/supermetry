package platformhttp_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/shares"
	"supermetry/internal/platform/users"
	coresites "supermetry/internal/sites"
)

// checkServerError expects the generic 500 without a cookie, and one log line
// that has the cause but nothing the caller typed.
func checkServerError(t *testing.T, name string, response *httptest.ResponseRecorder, log fmt.Stringer, cause string, private ...string) {
	t.Helper()
	checkFailure(t, name, response, http.StatusInternalServerError, "the request could not be completed", log, cause, private...)
}

func checkFailure(t *testing.T, name string, response *httptest.ResponseRecorder, status int, text string, log fmt.Stringer, cause string, private ...string) {
	t.Helper()
	line := log.String()
	if response.Code != status || !strings.Contains(response.Body.String(), text) || strings.Contains(response.Body.String(), cause) || len(response.Result().Cookies()) != 0 {
		t.Errorf("%s: status=%d cookies=%v body=%s", name, response.Code, response.Result().Cookies(), response.Body)
	}
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, cause) || !strings.Contains(line, "route=") {
		t.Errorf("%s: log %q", name, line)
	}
	for _, value := range private {
		if strings.Contains(line, value) || strings.Contains(response.Body.String(), value) {
			t.Errorf("%s: %q is in the log %q or the answer %s", name, value, line, response.Body)
		}
	}
}

func TestAccountChecksWithoutDatabaseAreServerErrors(t *testing.T) {
	setup, data, ctx := newSetupTestHandler(t)
	userID, err := users.New(data).Create(ctx, "owner@example.test", "Owner", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	token, err := setup.auth.Login(ctx, "owner@example.test", "pw-123456789", "", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := platformhttp.New(platformhttp.Deps{
		Auth:          setup.auth,
		Authenticator: actorAuthenticator{"owner": {UserID: userID, OrgID: 1, Role: authz.RoleOwner}},
	})
	send := func(method, path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("X-Test-Actor", "owner")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-CSRF-Token", "token")
		request.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
		request.AddCookie(&http.Cookie{Name: platformauth.CookieName, Value: token})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	sessions, err := setup.auth.Sessions(ctx, userID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %v, %v", sessions, err)
	}
	data.Pool.Close()
	if response := send(http.MethodDelete, "/api/private/me/sessions/unknown", ""); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "session is invalid") {
		t.Errorf("malformed session ID: status=%d body=%s", response.Code, response.Body)
	}
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodDelete, "/api/private/me/sessions/" + sessions[0].ID, ""},
		{http.MethodPatch, "/api/private/me/totp", `{"code":"123456"}`},
		{http.MethodDelete, "/api/private/me/totp", `{"current_password":"pw-123456789","code":"123456"}`},
		{http.MethodPost, "/api/private/auth/reauth", `{"password":"pw-123456789"}`},
		{http.MethodPost, "/api/private/orgs/1/api-keys", `{"name":"key"}`},
	} {
		log := captureLog(t)
		checkServerError(t, tt.method+" "+tt.path, send(tt.method, tt.path, tt.body), log, "closed pool", "pw-123456789", "123456", "owner@example.test", token)
	}
	for i := 0; ; i++ {
		response := send(http.MethodPost, "/api/private/auth/reauth", `{"password":"pw-123456789"}`)
		if response.Code == http.StatusTooManyRequests {
			break
		}
		if i == 20 {
			t.Fatalf("attempts are not limited while the database is away: status=%d", response.Code)
		}
	}
}

func TestSharesThatCannotBeCheckedAreUnavailable(t *testing.T) {
	_, data, ctx := newSetupTestHandler(t)
	var userID, orgID int64
	var siteID int32
	if err := data.Pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('owner@example.test','Owner','hash') returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := data.Pool.QueryRow(ctx, `insert into orgs(name,slug) values ('Shares','shares') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := data.Pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner')`, orgID, userID); err != nil {
		t.Fatal(err)
	}
	if err := data.Pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'sharesite001','Share site','UTC',30) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	service := shares.New(data, []byte("0123456789abcdef0123456789abcdef"))
	const password = "correct horse battery staple"
	slug, _, err := service.Create(ctx, authz.Principal{UserID: userID, OrgID: orgID, Role: authz.RoleOwner}, siteID, password)
	if err != nil {
		t.Fatal(err)
	}
	unlocked, err := service.Open(ctx, slug, password)
	if err != nil {
		t.Fatal(err)
	}
	handler := platformhttp.New(platformhttp.Deps{
		Sites:  siteRegistry{siteID: coresites.Site{ID: siteID, OrgID: orgID, PublicID: "sharesite001", TZ: time.UTC}},
		Shares: service, Query: routeQuery{},
	})
	client := "192.0.2.1:1"
	send := func(method, path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.RemoteAddr = client
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(&http.Cookie{Name: "supermetry_share", Value: unlocked})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	open := func(slug string) *httptest.ResponseRecorder {
		return send(http.MethodPost, "/api/private/share/"+slug+"/open", `{"password":"`+password+`"}`)
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := data.Pool.Exec(ctx, `alter table `+from+` rename to `+to); err != nil {
			t.Fatal(err)
		}
	}

	rename("shared_links", "gone")
	for name, request := range map[string]func() *httptest.ResponseRecorder{
		"open":              func() *httptest.ResponseRecorder { return open(slug) },
		"open unknown link": func() *httptest.ResponseRecorder { return open("shr_unknown") },
		"summary": func() *httptest.ResponseRecorder {
			return send(http.MethodGet, "/api/private/share/"+slug+"/stats/summary", "")
		},
		"query": func() *httptest.ResponseRecorder {
			return send(http.MethodPost, "/api/private/share/"+slug+"/query", `{"section":"chart"}`)
		},
	} {
		log := captureLog(t)
		response := request()
		checkFailure(t, name, response, http.StatusServiceUnavailable, "could not be checked", log, "shared_links", password, slug, unlocked)
		if response.Header().Get("Retry-After") != "5" {
			t.Errorf("%s: Retry-After %q", name, response.Header().Get("Retry-After"))
		}
	}
	log := captureLog(t)
	if _, ok, _ := service.Principal(ctx, slug, unlocked); ok || strings.Count(log.String(), "look up shared dashboard") != 1 {
		t.Errorf("principal while links cannot be read: ok=%v log=%q", ok, log)
	}
	log.Reset()
	if policy, _ := service.EmbedPolicy(ctx, slug); policy != "'none'" || strings.Count(log.String(), "look up shared dashboard") != 1 {
		t.Errorf("embed policy while links cannot be read: %q log=%q", policy, log)
	}

	rename("gone", "shared_links")
	log.Reset()
	if response := open("shr_unknown"); response.Code != http.StatusUnauthorized {
		t.Errorf("unknown link: status=%d", response.Code)
	}
	if response := send(http.MethodGet, "/api/private/share/shr_unknown/stats/summary", ""); response.Code != http.StatusNotFound {
		t.Errorf("data of an unknown link: status=%d", response.Code)
	}
	client = "192.0.2.2:1" // attempts are limited by address
	if response := send(http.MethodPost, "/api/private/share/"+slug+"/open", `{"password":"wrong"}`); response.Code != http.StatusUnauthorized {
		t.Errorf("wrong password: status=%d", response.Code)
	}
	expire := func(at string) {
		t.Helper()
		if _, err := data.Pool.Exec(ctx, `update shared_links set expires_at=`+at); err != nil {
			t.Fatal(err)
		}
	}
	expire(`now()-interval '1 hour'`)
	if response := open(slug); response.Code != http.StatusUnauthorized {
		t.Errorf("open an expired link: status=%d", response.Code)
	}
	if response := send(http.MethodGet, "/api/private/share/"+slug+"/stats/summary", ""); response.Code != http.StatusNotFound {
		t.Errorf("summary of an expired link: status=%d", response.Code)
	}
	if response := send(http.MethodPost, "/api/private/share/"+slug+"/query", `{"section":"chart"}`); response.Code != http.StatusNotFound {
		t.Errorf("query of an expired link: status=%d", response.Code)
	}
	expire("null")
	client = "192.0.2.1:1"
	if response := open(slug); response.Code != http.StatusNoContent || len(response.Result().Cookies()) != 1 {
		t.Errorf("open after the outage: status=%d", response.Code)
	}
	if log.Len() != 0 {
		t.Errorf("logged %s", log)
	}

	rename("shared_links", "gone")
	for i := 0; ; i++ {
		response := open(slug)
		if response.Code == http.StatusTooManyRequests {
			break
		}
		if response.Code != http.StatusServiceUnavailable || i == 20 {
			t.Fatalf("attempt %d during an outage: status=%d", i+1, response.Code)
		}
	}
}

func TestSignInWithUnreadableTwoFactorSecretIsAServerError(t *testing.T) {
	setup, data, ctx := newSetupTestHandler(t)
	for _, email := range []string{"key@example.test", "plain@example.test"} {
		if _, err := users.New(data).Create(ctx, email, "Owner", "pw-123456789"); err != nil {
			t.Fatal(err)
		}
	}
	box, err := platformcrypto.NewSecretBox([]byte("another-key-another-key-another-key"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "JBSWY3DPEHPK3PXP"
	if _, err := data.Pool.Exec(ctx, `update users set totp_enabled=true, totp_secret_enc=$1 where email='key@example.test'`, box.Seal([]byte(secret))); err != nil {
		t.Fatal(err)
	}
	login := func(email, password string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		setup.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/private/auth/login",
			strings.NewReader(`{"email":"`+email+`","password":"`+password+`","totp_code":"123456"}`)))
		return response
	}
	log := captureLog(t)
	checkServerError(t, "right password", login("key@example.test", "pw-123456789"), log, "SUPERMETRY_SECRET_KEY may have changed",
		"key@example.test", "pw-123456789", "123456", secret)

	// Without the password, the account looks like any other address.
	log.Reset()
	known, plain, unknown := login("key@example.test", "wrong-password"), login("plain@example.test", "wrong-password"), login("nobody@example.test", "wrong-password")
	if known.Code != http.StatusUnauthorized || known.Code != unknown.Code || known.Body.String() != unknown.Body.String() || known.Body.String() != plain.Body.String() || log.Len() != 0 {
		t.Errorf("wrong password: %d %s, %d %s, %d %s, log %q", known.Code, known.Body, plain.Code, plain.Body, unknown.Code, unknown.Body, log)
	}
}

func TestPasswordResetLogsOnlyTheFailedMailStep(t *testing.T) {
	_, data, ctx := newSetupTestHandler(t)
	if _, err := users.New(data).Create(ctx, "owner@example.test", "Owner", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	// Nothing listens on port 1.
	mailer := mail.NewManager(config.SMTP{Host: "127.0.0.1", Port: 1, From: "supermetry@example.com"}, nil, nil)
	handler := platformhttp.New(platformhttp.Deps{Auth: platformauth.New(data, mailer, nil, "https://supermetry.example")})
	lines := make(chan string, 10)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lineWriter(lines), nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/private/auth/password-reset", strings.NewReader(`{"email":"owner@example.test"}`)))
	if response.Code != http.StatusAccepted || response.Body.Len() != 0 {
		t.Fatalf("status=%d body=%s", response.Code, response.Body)
	}
	// The email is sent in the background.
	line := ""
	select {
	case line = <-lines:
	case <-time.After(20 * time.Second):
	}
	if !strings.Contains(line, `error="send password link: connect SMTP"`) || strings.Contains(line, "owner@") || strings.Contains(line, "127.0.0.1") {
		t.Fatalf("log = %q", line)
	}
}

type lineWriter chan string

func (w lineWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

// A sign-in page that says "sent" while the database is down would be wrong for all.
func TestPasswordResetWithoutDatabaseIsAServerError(t *testing.T) {
	_, data, _ := newSetupTestHandler(t)
	handler := platformhttp.New(platformhttp.Deps{Auth: platformauth.New(data, &mail.Fake{}, nil, "https://supermetry.example")})
	data.Pool.Close()
	log := captureLog(t)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/private/auth/password-reset", strings.NewReader(`{"email":"owner@example.test"}`)))
	checkServerError(t, "password reset", response, log, "closed pool", "owner@example.test")
}
