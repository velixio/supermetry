package platformhttp_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/oidc"
	"supermetry/internal/platform/oidc/oidctest"
)

type ssoEnv struct {
	*authLimitsEnv
	fake *oidctest.Provider
	logs *bytes.Buffer
}

func newSSOEnv(t *testing.T, change func(*platformauth.SSO)) *ssoEnv {
	t.Helper()
	e := &ssoEnv{authLimitsEnv: newAuthLimitsEnv(t), fake: oidctest.New(t), logs: &bytes.Buffer{}}
	provider, err := oidc.New(oidc.Options{
		Issuer: e.fake.Issuer(), ClientID: e.fake.ClientID, ClientSecret: e.fake.ClientSecret, RedirectURL: e.fake.RedirectURL,
		MasterKey: limitsSecret, AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	options := platformauth.SSO{Provider: provider, Issuer: e.fake.Issuer(), Name: "Example", SecretKey: limitsSecret, Invites: e.invites, SessionLifetime: 24 * time.Hour}
	if change != nil {
		change(&options)
	}
	if err := e.auth.EnableSSO(options); err != nil {
		t.Fatal(err)
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return e
}

// browser keeps cookies like a real one, but ignores their paths.
type browser struct {
	t       *testing.T
	e       *ssoEnv
	remote  string
	cookies map[string]string
	header  map[string]string
	https   bool
	last    *httptest.ResponseRecorder
}

func (e *ssoEnv) browser(t *testing.T, remote string) *browser {
	return &browser{t: t, e: e, remote: remote + ":1234", cookies: map[string]string{"supermetry_csrf": "token"}}
}

func (b *browser) send(method, target, body string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr = b.remote
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Supermetry-Org", itoa64(b.e.orgID))
	req.Header.Set("X-CSRF-Token", b.cookies["supermetry_csrf"])
	req.Header.Set("Origin", "https://supermetry.example")
	if b.https {
		req.TLS = &tls.ConnectionState{}
	}
	for name, value := range b.header {
		req.Header.Set(name, value)
	}
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	b.last = httptest.NewRecorder()
	b.e.handler.ServeHTTP(b.last, req)
	for _, cookie := range b.last.Result().Cookies() {
		if cookie.MaxAge < 0 {
			delete(b.cookies, cookie.Name)
		} else {
			b.cookies[cookie.Name] = cookie.Value
		}
	}
	return b.last
}

func (b *browser) location() string { return b.last.Header().Get("Location") }

// start goes to the provider and returns the query it answers with.
func (b *browser) start(query string) string {
	b.t.Helper()
	if got := b.send("GET", "/api/private/auth/oidc/start"+query, ""); got.Code != http.StatusSeeOther {
		b.t.Fatalf("start: %d %s", got.Code, got.Body)
	}
	return b.e.fake.Approve(b.t, b.location())
}

// invited goes to the provider from the invitation's page.
func (b *browser) invited(token string) string {
	b.t.Helper()
	got := b.send("POST", "/api/private/auth/oidc/invite", `{"token":"`+token+`"}`)
	var answer struct{ URL string }
	if json.Unmarshal(got.Body.Bytes(), &answer) != nil || got.Code != http.StatusOK {
		b.t.Fatalf("invite: %d %s", got.Code, got.Body)
	}
	return b.e.fake.Approve(b.t, answer.URL)
}

func (b *browser) callback(query, want string) {
	b.t.Helper()
	b.send("GET", "/api/private/auth/oidc/callback?"+query, "")
	if _, kept := b.cookies["supermetry_oidc"]; kept {
		b.t.Error("the login cookie was not cleared")
	}
	b.checkCallback(want)
}

// otherCallback brings an answer that does not end the login in progress.
func (b *browser) otherCallback(query, want string) {
	b.t.Helper()
	before := b.cookies["supermetry_oidc"]
	b.send("GET", "/api/private/auth/oidc/callback?"+query, "")
	if before == "" || b.cookies["supermetry_oidc"] != before {
		b.t.Error("the login in progress was ended")
	}
	b.checkCallback(want)
}

func (b *browser) checkCallback(want string) {
	b.t.Helper()
	if b.last.Code != http.StatusSeeOther || b.location() != want {
		b.t.Fatalf("callback: %d to %q, want %q", b.last.Code, b.location(), want)
	}
	if b.last.Header().Get("Cache-Control") != "no-store" {
		b.t.Error("the answer may be cached")
	}
}

func (b *browser) signIn(want string) {
	b.t.Helper()
	b.callback(b.start(""), want)
}

// reauth confirms at the provider for the session the browser has.
func (b *browser) reauth(want string) {
	b.t.Helper()
	got := b.send("POST", "/api/private/auth/oidc/begin", `{"purpose":"reauth","next":"/app"}`)
	var answer struct{ URL string }
	if json.Unmarshal(got.Body.Bytes(), &answer) != nil || got.Code != http.StatusOK {
		b.t.Fatalf("begin: %d %s", got.Code, got.Body)
	}
	b.callback(b.e.fake.Approve(b.t, answer.URL), want)
}

func (b *browser) code(code string, want int) {
	b.t.Helper()
	if got := b.send("POST", "/api/private/auth/oidc/code", `{"totp_code":"`+code+`"}`); got.Code != want {
		b.t.Fatalf("code: %d %s, want %d", got.Code, got.Body, want)
	}
}

func (b *browser) me(want int) map[string]any {
	b.t.Helper()
	got := b.send("GET", "/api/private/me", "")
	if got.Code != want {
		b.t.Fatalf("me: %d %s, want %d", got.Code, got.Body, want)
	}
	var me struct{ User map[string]any }
	_ = json.Unmarshal(got.Body.Bytes(), &me)
	return me.User
}

func (e *ssoEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.data.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (e *ssoEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.data.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *ssoEnv) connect(t *testing.T, userID int64, passwordSet bool) {
	t.Helper()
	e.exec(t, `insert into user_identities(user_id,issuer,subject) values ($1,$2,'subject-1')`, userID, e.fake.Issuer())
	e.exec(t, `update users set password_set=$2 where id=$1`, userID, passwordSet)
}

// secondFactor turns two-factor authentication on and returns its secret.
func (e *ssoEnv) secondFactor(t *testing.T, userID int64) string {
	t.Helper()
	box, err := platformcrypto.NewSecretBox(limitsSecret, "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	e.exec(t, `update users set totp_enabled=true,totp_secret_enc=$2 where id=$1`, userID, box.Seal([]byte(secret)))
	return secret
}

func (e *ssoEnv) codeNow(t *testing.T, secret string) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (e *ssoEnv) email(email string, verified any) {
	e.fake.IDToken = func(c map[string]any) { c["email"], c["email_verified"] = email, verified }
}

func TestSSORoutesDoNotExistWithoutAProvider(t *testing.T) {
	e := newAuthLimitsEnv(t)
	for _, call := range []struct{ method, path string }{
		{"GET", "start"}, {"GET", "callback?code=a&state=b"}, {"POST", "begin"}, {"POST", "invite"}, {"POST", "code"}, {"POST", "connected"}, {"POST", "../../me/identity"}, {"DELETE", "../../me/identity"},
		{"DELETE", "../../admin/users/2/identity"},
	} {
		got := e.from("192.0.2.1:1", call.method, strings.Replace("/api/private/auth/oidc/"+call.path, "auth/oidc/../../", "", 1), `{}`)
		if got.Code != http.StatusNotFound || len(got.Result().Cookies()) != 0 {
			t.Errorf("%s %s: %d, cookies %v", call.method, call.path, got.Code, got.Result().Cookies())
		}
	}
	if got := e.from("192.0.2.1:1", "GET", "/api/private/auth/config", ""); strings.Contains(got.Body.String(), "sso") {
		t.Errorf("config: %s", got.Body)
	}
}

func TestSSOConfigNamesTheProvider(t *testing.T) {
	e := newSSOEnv(t, nil)
	got := e.from("192.0.2.1:1", "GET", "/api/private/auth/config", "")
	if !strings.Contains(got.Body.String(), `"sso":{"name":"Example"}`) {
		t.Errorf("config: %s", got.Body)
	}
}

func TestSSOSignIn(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	// The provider's address plays no part for a connected person.
	e.email("someone-else@example.test", false)
	b := e.browser(t, "192.0.2.1")
	b.callback(b.start("?next="+url.QueryEscape("/app/x?tab=a&b=c")), "/app/x?tab=a&b=c")
	if user := b.me(http.StatusOK); int64(user["id"].(float64)) != e.ownerID {
		t.Fatalf("signed in as %v", user["id"])
	}
	for _, cookie := range b.last.Result().Cookies() {
		t.Errorf("unexpected cookie %s", cookie.Name)
	}
	if n := e.count(t, `select count(*) from audit_log where action='auth.login' and metadata->>'method'='oidc' and actor_user_id=$1`, e.ownerID); n != 1 {
		t.Errorf("%d audit entries", n)
	}
	if n := e.count(t, `select count(*) from user_identities where last_used_at is not null`); n != 1 {
		t.Error("the use of the identity was not recorded")
	}
	// Being signed in at the provider is no recent confirmation.
	if err := e.auth.RequireRecentAuth(context.Background(), b.cookies[platformauth.CookieName]); err == nil {
		t.Error("a sign-in through the provider counts as recent")
	}
	// The session ends after a day, however active it is.
	for range 23 {
		e.clock.now = e.clock.now.Add(time.Hour)
		b.me(http.StatusOK)
	}
	e.clock.now = e.clock.now.Add(time.Hour)
	b.me(http.StatusUnauthorized)
}

// Signing in again must not leave a session behind that this browser forgot.
func TestSSOReplacesTheSessionOfThisBrowser(t *testing.T) {
	for _, withCode := range []bool{false, true} {
		e := newSSOEnv(t, nil)
		e.connect(t, e.ownerID, true)
		other := e.browser(t, "192.0.2.2")
		other.signIn("/")
		b := e.browser(t, "192.0.2.1")
		b.signIn("/")
		before := b.cookies[platformauth.CookieName]
		if withCode {
			secret := e.secondFactor(t, e.ownerID)
			b.signIn("/login?sso=code")
			b.me(http.StatusOK) // not before the sign-in is complete
			b.code(e.codeNow(t, secret), http.StatusOK)
		} else {
			b.signIn("/")
		}
		b.me(http.StatusOK)
		if _, ok, err := e.auth.Session(context.Background(), before); ok || err != nil {
			t.Errorf("code=%v: the session before is still open", withCode)
		}
		other.me(http.StatusOK)
	}
}

// Signing out everywhere also ends a sign-in that only lacks its code.
func TestSSOUnfinishedSignInEndsWithTheSessions(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(*ssoEnv) error{
		"sign out everywhere": func(e *ssoEnv) error { return e.auth.RevokeOthers(ctx, e.ownerID, e.cookie) },
		"by an administrator": func(e *ssoEnv) error {
			_, err := admin.New(e.data).RevokeUserSessions(ctx, e.ownerID, e.ownerID)
			return err
		},
		"new password": func(e *ssoEnv) error {
			return e.auth.ChangePassword(platformauth.WithClientKey(ctx, "x"), e.ownerID, limitsPassword, "new-password-1", e.cookie)
		},
		"disabled for a moment": func(e *ssoEnv) error {
			e.exec(t, `update users set is_admin=true where id=$1`, e.viewerID)
			for _, disabled := range []bool{true, false} {
				if err := admin.New(e.data).UpdateUser(ctx, e.viewerID, e.ownerID, admin.UserPatch{Disabled: &disabled}); err != nil {
					return err
				}
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.ownerID, true)
			secret := e.secondFactor(t, e.ownerID)
			b := e.browser(t, "192.0.2.1")
			b.signIn("/login?sso=code")
			if err := end(e); err != nil {
				t.Fatal(err)
			}
			b.code(e.codeNow(t, secret), http.StatusUnauthorized)
			if !strings.Contains(b.last.Body.String(), "sso_expired") {
				t.Errorf("answer: %s", b.last.Body)
			}
			b.me(http.StatusUnauthorized)
			b.signIn("/login?sso=code")
			b.code(e.codeNow(t, secret), http.StatusOK)
		})
	}
}

func TestSSOCookiesAreProtected(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	b := e.browser(t, "192.0.2.1")
	answer := b.start("")
	cookies := b.last.Result().Cookies()
	b.callback(answer, "/")
	cookies = append(cookies, b.last.Result().Cookies()...)
	seen := map[string]*http.Cookie{}
	for _, c := range cookies {
		if c.MaxAge > 0 {
			seen[c.Name] = c
		}
	}
	login, session := seen["supermetry_oidc"], seen[platformauth.CookieName]
	if login == nil || !login.HttpOnly || login.SameSite != http.SameSiteLaxMode || login.Path != "/api/private/auth/oidc" || login.MaxAge != 600 {
		t.Errorf("login cookie: %+v", login)
	}
	if session == nil || !session.HttpOnly || session.MaxAge != 24*3600 {
		t.Errorf("session cookie: %+v", session)
	}
}

// Over HTTPS no other host of the domain can plant these cookies.
func TestSSOCookiesBelongToThisHost(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	secret := e.secondFactor(t, e.ownerID)
	b := e.browser(t, "192.0.2.1")
	b.https = true
	check := func(name string) {
		t.Helper()
		for _, c := range b.last.Result().Cookies() {
			if c.MaxAge > 0 && (c.Name != name || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "") {
				t.Errorf("cookie %+v, want %s", c, name)
			}
		}
		if b.cookies[name] == "" {
			t.Fatalf("no cookie %s", name)
		}
	}
	answer := b.start("")
	check("__Host-supermetry_oidc")
	planted := e.browser(t, "192.0.2.2")
	planted.https = true
	planted.cookies["supermetry_oidc"] = b.cookies["__Host-supermetry_oidc"]
	planted.send("GET", "/api/private/auth/oidc/callback?"+answer, "")
	planted.checkCallback("/login?sso_error=expired")
	b.callback(answer, "/login?sso=code")
	check("__Host-supermetry_oidc_pending")
	if b.cookies["__Host-supermetry_oidc"] != "" {
		t.Error("the login cookie was not cleared")
	}
	b.code(e.codeNow(t, secret), http.StatusOK)
	if b.cookies["__Host-supermetry_oidc_pending"] != "" {
		t.Error("the pending cookie was not cleared")
	}
	b.me(http.StatusOK)
}

func TestSSONeverConnectsByEmail(t *testing.T) {
	for name, test := range map[string]struct {
		email    string
		verified any
		want     string
	}{
		"verified":        {limitsOwner, true, "exists"},
		"other case":      {strings.ToUpper(limitsOwner), true, "exists"},
		"not verified":    {limitsOwner, false, "no_account"}, // or a stranger could ask who has an account
		"no verification": {limitsOwner, nil, "no_account"},
		"unknown":         {"new@example.test", true, "no_account"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.email(test.email, test.verified)
			before := e.count(t, `select count(*) from users`)
			b := e.browser(t, "192.0.2.1")
			b.signIn("/login?sso_error=" + test.want)
			b.me(http.StatusUnauthorized)
			if e.count(t, `select count(*) from user_identities`) != 0 || e.count(t, `select count(*) from users`) != before {
				t.Error("something was created")
			}
		})
	}
}

func TestSSORefusesClosedAccounts(t *testing.T) {
	for name, change := range map[string]string{
		"disabled":       `update users set disabled_at=now() where id=$1`,
		"password reset": `update users set password_reset_required=true where id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.ownerID, true)
			e.exec(t, change, e.ownerID)
			b := e.browser(t, "192.0.2.1")
			b.signIn("/login?sso_error=account")
			b.me(http.StatusUnauthorized)
		})
	}
}

func TestSSOAcceptsEachAnswerOnce(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	b := e.browser(t, "192.0.2.1")
	location := func() string { b.send("GET", "/api/private/auth/oidc/start", ""); return b.location() }()
	login := maps.Clone(b.cookies)
	first, second := e.fake.Approve(t, location), e.fake.Approve(t, location)
	b.callback(first, "/")
	// The same login with the same code, and with a new one from the provider.
	for _, answer := range []string{first, second} {
		again := e.browser(t, "192.0.2.2")
		again.cookies = maps.Clone(login)
		again.callback(answer, "/login?sso_error=expired")
		again.me(http.StatusUnauthorized)
	}
	if n := e.count(t, `select count(*) from user_sessions where auth_method='oidc'`); n != 1 {
		t.Fatalf("%d sessions", n)
	}
}

func TestSSOParallelAnswersOpenOneSession(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	b := e.browser(t, "192.0.2.1")
	b.send("GET", "/api/private/auth/oidc/start", "")
	done := make(chan struct{})
	for range 6 {
		answer := e.fake.Approve(t, b.location())
		req := httptest.NewRequest("GET", "/api/private/auth/oidc/callback?"+answer, nil)
		req.AddCookie(&http.Cookie{Name: "supermetry_oidc", Value: b.cookies["supermetry_oidc"]})
		go func() {
			e.handler.ServeHTTP(httptest.NewRecorder(), req)
			done <- struct{}{}
		}()
	}
	for range 6 {
		<-done
	}
	if n := e.count(t, `select count(*) from user_sessions where auth_method='oidc'`); n != 1 {
		t.Fatalf("%d sessions", n)
	}
}

func TestSSOCallbackNeedsItsOwnLogin(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	victim, attacker := e.browser(t, "192.0.2.1"), e.browser(t, "192.0.2.2")
	answer := attacker.start("")
	victim.callback(answer, "/login?sso_error=expired") // no cookie
	victim.start("")
	victim.otherCallback(answer, "/login?sso_error=expired") // another login's cookie
	victim.otherCallback("error=access_denied&state=x", "/login?sso_error=expired")
	victim.me(http.StatusUnauthorized)
	if n := e.fake.Requests(oidctest.TokenPath); n != 0 {
		t.Errorf("%d requests to the token endpoint", n)
	}
	// HEAD must not use up an answer, and says nothing.
	attacker.send("HEAD", "/api/private/auth/oidc/callback?"+answer, "")
	if attacker.last.Code != http.StatusNotFound {
		t.Errorf("HEAD: %d", attacker.last.Code)
	}
	attacker.callback(answer, "/")
}

func TestSSOTwoTabs(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	b := e.browser(t, "192.0.2.1")
	first, second := b.start(""), b.start("")
	b.otherCallback(first, "/login?sso_error=expired")
	b.callback(second, "/")
	b.me(http.StatusOK)
}

func TestSSOLimitsRequestsToTheProvider(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.start("")
	parsed, _ := url.Parse(b.location())
	login := maps.Clone(b.cookies)
	for range 60 {
		b.cookies = maps.Clone(login)
		b.send("GET", "/api/private/auth/oidc/callback?code=invented&state="+parsed.Query().Get("state"), "")
	}
	if b.location() != "/login?sso_error=rate_limited" {
		t.Errorf("last answer: %s", b.location())
	}
	if n := e.fake.Requests(oidctest.TokenPath); n != 20 {
		t.Errorf("%d requests to the token endpoint, want 20", n)
	}
	limited := 0
	for range 60 {
		if b.send("GET", "/api/private/auth/oidc/start", ""); b.location() == "/login?sso_error=rate_limited" {
			limited++
		}
	}
	if limited < 40 {
		t.Errorf("%d of 60 starts refused", limited)
	}
	if n := e.count(t, `select count(*) from used_sign_in_answers`); n != 0 {
		t.Errorf("%d rows written by someone who never signed in", n)
	}
}

// Another site can make a browser request these addresses. That must not keep
// the person from signing in, by the provider or with a password.
func TestSSORequestsOfOtherSitesBlockNothing(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	b := e.browser(t, "192.0.2.1")
	b.start("")
	parsed, _ := url.Parse(b.location())
	for _, header := range []map[string]string{
		{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "image"},
		{"Sec-Fetch-Mode": "cors"},
		{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"},
	} {
		b.header = header
		for range 25 {
			for _, path := range []string{"start", "callback?code=invented&state=" + parsed.Query().Get("state")} {
				if got := b.send("GET", "/api/private/auth/oidc/"+path, ""); got.Code != http.StatusForbidden || len(got.Result().Cookies()) != 0 {
					t.Fatalf("%v %s: %d %v", header, path, got.Code, got.Result().Cookies())
				}
			}
		}
	}
	if n := e.fake.Requests(oidctest.TokenPath); n != 0 {
		t.Errorf("%d requests to the token endpoint", n)
	}
	b.header = map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "same-origin"}
	answer := b.start("")
	b.header["Sec-Fetch-Site"] = "cross-site" // the provider's
	b.callback(answer, "/")
	b.header = nil
	// Popups can still use up the allowance of the start, but only that one.
	for range 25 {
		b.send("GET", "/api/private/auth/oidc/start", "")
	}
	if b.location() != "/login?sso_error=rate_limited" {
		t.Fatalf("start: %s", b.location())
	}
	if got := b.send("POST", "/api/private/auth/login", loginBody(limitsOwner, limitsPassword)); got.Code != http.StatusOK {
		t.Errorf("password: %d %s", got.Code, got.Body)
	}
}

// A link on another site must not change who is signed in here.
func TestSSOStartsOnlyFromOurOwnPage(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	for site, starts := range map[string]bool{"": true, "none": true, "same-origin": true, "same-site": false, "cross-site": false} {
		for next, want := range map[string]string{
			"": "/login", "?next=%2Fapp%2Fx%3Fa%3Db%26c": "/login?next=%2Fapp%2Fx%3Fa%3Db%26c", "?next=https%3A%2F%2Fevil.example": "/login",
		} {
			b.header = map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": site}
			delete(b.cookies, "supermetry_oidc")
			got := b.send("GET", "/api/private/auth/oidc/start"+next, "")
			atProvider := strings.HasPrefix(b.location(), e.fake.Issuer()+"/") && b.cookies["supermetry_oidc"] != ""
			if got.Code != http.StatusSeeOther || atProvider != starts || !starts && (b.location() != want || len(got.Result().Cookies()) != 0) {
				t.Errorf("%q %q: %d to %s", site, next, got.Code, b.location())
			}
		}
	}
	// Refused ones cost nothing.
	b.header = map[string]string{"Sec-Fetch-Site": "cross-site"}
	for range 25 {
		b.send("GET", "/api/private/auth/oidc/start", "")
	}
	b.header = nil
	b.start("")
}

func TestSSOGoesBackOnlyToOwnPaths(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	for i, next := range []string{"https://evil.example", "//evil.example", `/\evil.example`, "/\tevil", "javascript:alert(1)", "/a/../..//evil.example", "app"} {
		b := e.browser(t, "192.0.2."+itoa64(int64(i+1)))
		b.callback(b.start("?next="+url.QueryEscape(next)), "/")
	}
}

func TestSSOAsksForTheLocalSecondFactor(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	secret := e.secondFactor(t, e.ownerID)
	b := e.browser(t, "192.0.2.1")
	b.callback(b.start("?next=/app"), "/login?sso=code")
	if _, signedIn := b.cookies[platformauth.CookieName]; signedIn {
		t.Fatal("a session before the code")
	}
	b.me(http.StatusUnauthorized)
	pending := maps.Clone(b.cookies)
	b.code("", http.StatusUnauthorized)
	b.code("000000", http.StatusUnauthorized)
	b.code(e.codeNow(t, secret), http.StatusOK)
	if !strings.Contains(b.last.Body.String(), `"next":"/app"`) {
		t.Errorf("answer: %s", b.last.Body)
	}
	b.me(http.StatusOK)

	// The cookie is accepted once, also with a new code.
	e.clock.now = e.clock.now.Add(time.Minute)
	again := e.browser(t, "192.0.2.2")
	again.cookies = pending
	again.code(e.codeNow(t, secret), http.StatusUnauthorized)
	again.me(http.StatusUnauthorized)
}

func TestSSOCodeStep(t *testing.T) {
	for name, test := range map[string]struct {
		before func(*testing.T, *ssoEnv, *browser)
		want   string // code of the problem
	}{
		"too late":     {func(_ *testing.T, e *ssoEnv, _ *browser) { e.clock.now = e.clock.now.Add(5 * time.Minute) }, "sso_expired"},
		"disabled":     {func(t *testing.T, e *ssoEnv, _ *browser) { e.exec(t, `update users set disabled_at=now()`) }, "sso_account"},
		"disconnected": {func(t *testing.T, e *ssoEnv, _ *browser) { e.exec(t, `delete from user_identities`) }, "sso_expired"},
		"no cookie":    {func(_ *testing.T, _ *ssoEnv, b *browser) { clear(b.cookies) }, "sso_expired"},
		"login cookie": {func(_ *testing.T, _ *ssoEnv, b *browser) {
			b.start("")
			b.cookies["supermetry_oidc_pending"] = b.cookies["supermetry_oidc"]
		}, "sso_expired"},
		"foreign bytes": {func(_ *testing.T, _ *ssoEnv, b *browser) { b.cookies["supermetry_oidc_pending"] += "AAAA" }, "sso_expired"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.ownerID, true)
			secret := e.secondFactor(t, e.ownerID)
			b := e.browser(t, "192.0.2.1")
			b.signIn("/login?sso=code")
			test.before(t, e, b)
			b.code(e.codeNow(t, secret), http.StatusUnauthorized)
			if !strings.Contains(b.last.Body.String(), `"code":"`+test.want+`"`) {
				t.Errorf("answer: %s", b.last.Body)
			}
			b.me(http.StatusUnauthorized)
		})
	}
}

// Guessing codes after the provider's step runs into the account's own lock.
func TestSSOCodeGuessingIsLocked(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	secret := e.secondFactor(t, e.ownerID)
	b := e.browser(t, "192.0.2.1")
	b.signIn("/login?sso=code")
	for range 5 {
		b.code("000000", http.StatusUnauthorized)
	}
	b.code(e.codeNow(t, secret), http.StatusTooManyRequests)
}

// A failed code after the provider's step is recorded, also when the server cannot
// read the secret any more.
func TestSSORecordsFailedCodes(t *testing.T) {
	for name, unreadable := range map[string]bool{"wrong code": false, "secret unreadable": true} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.ownerID, true)
			e.secondFactor(t, e.ownerID)
			if unreadable {
				e.exec(t, `update users set totp_secret_enc='\x00' where id=$1`, e.ownerID)
			}
			b := e.browser(t, "192.0.2.1")
			b.signIn("/login?sso=code")
			if got := b.send("POST", "/api/private/auth/oidc/code", `{"totp_code":"000000"}`); got.Code < 400 {
				t.Fatalf("code: %d %s", got.Code, got.Body)
			}
			if err := e.auth.Shutdown(context.Background()); err != nil { // waits for audit writes
				t.Fatal(err)
			}
			want := e.count(t, `select count(*) from memberships where user_id=$1`, e.ownerID)
			if got := e.count(t, `select count(*) from audit_log where action='auth.login_failed'`); want == 0 || got != want {
				t.Errorf("%d records, want %d", got, want)
			}
		})
	}
}

func TestSSOTrustedProviderReplacesTheLocalSecondFactor(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		e := newSSOEnv(t, func(o *platformauth.SSO) { o.ProviderMFA = trusted })
		e.connect(t, e.ownerID, true)
		b := e.browser(t, "192.0.2.1")
		b.signIn("/")
		if required := b.me(http.StatusOK)["two_factor_setup_required"]; required != false {
			t.Fatalf("trusted=%v: required=%v without a policy", trusted, required)
		}
		e.exec(t, `update instance_settings set two_factor_scope='everyone',two_factor_grace_days=0`)
		if got := b.me(http.StatusOK)["two_factor_setup_required"]; got != !trusted {
			t.Errorf("trusted=%v: setup required=%v", trusted, got)
		}
		want := http.StatusUnauthorized // no days of grace
		if trusted {
			want = http.StatusOK
		}
		if got := b.send("GET", "/api/private/orgs", ""); got.Code != want {
			t.Errorf("trusted=%v: %d %s, want %d", trusted, got.Code, got.Body, want)
		}
		e.secondFactor(t, e.ownerID)
		next := "/login?sso=code"
		if trusted {
			next = "/"
		}
		e.browser(t, "192.0.2.2").signIn(next)
	}
}

func TestSSOInvitation(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.email("Invited@Example.test", false) // the link is the proof, not the provider's word
	b := e.browser(t, "192.0.2.1")
	b.callback(b.invited(e.invite), "/")
	user := b.me(http.StatusOK)
	if user["email"] != "invited@example.test" || user["password_set"] != false || user["name"] != "Test Person" {
		t.Errorf("user: %v", user)
	}
	id := int64(user["id"].(float64))
	if n := e.count(t, `select count(*) from memberships where user_id=$1 and org_id=$2 and role='viewer'`, id, e.orgID); n != 1 {
		t.Error("not a member")
	}
	for _, action := range []string{"invitation.accepted", "account.created", "account.sso_linked", "auth.login"} {
		if n := e.count(t, `select count(*) from audit_log where action=$1 and actor_user_id=$2`, action, id); n != 1 {
			t.Errorf("%d audit entries %s", n, action)
		}
	}
	if n := e.count(t, `select count(*) from audit_log where metadata::text like '%subject-1%'`); n != 0 {
		t.Error("the audit log names the subject")
	}
	// Later the person signs in without the invitation.
	e.browser(t, "192.0.2.2").signIn("/")
}

func TestSSOInvitationRefused(t *testing.T) {
	invited := "invited@example.test"
	for name, test := range map[string]struct {
		email, invite string
		before        string
		want          string
	}{
		"other address":   {email: "other@example.test", want: "email"},
		"no address":      {email: "", want: "email"},
		"wrong token":     {email: invited, invite: "nope", want: "invitation"},
		"revoked":         {email: invited, before: `update invitations set revoked_at=now()`, want: "invitation"},
		"inviter demoted": {email: invited, before: `update memberships set role='viewer'`, want: "invitation"},
		"account exists": {email: invited, before: `insert into users(email,name,password_hash) values ('invited@example.test','Existing','x')`,
			want: "exists"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.email(test.email, true)
			e.fake.UserInfo = func(c map[string]any) { c["email"] = test.email }
			if test.before != "" {
				e.exec(t, test.before)
			}
			users, invite := e.count(t, `select count(*) from users`), test.invite
			if invite == "" {
				invite = e.invite
			}
			b := e.browser(t, "192.0.2.1")
			b.callback(b.invited(invite), "/login?sso_error="+test.want)
			b.me(http.StatusUnauthorized)
			if e.count(t, `select count(*) from users`) != users || e.count(t, `select count(*) from user_identities`) != 0 {
				t.Error("something was created")
			}
			if n := e.count(t, `select count(*) from invitations where accepted_at is not null`); n != 0 {
				t.Error("the invitation was used up")
			}
		})
	}
}

// A link from elsewhere must not accept an invitation: whoever is signed in at
// the provider would get an account in a stranger's organization without a word.
func TestSSOInvitationNeedsOurOwnPage(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.email("invited@example.test", true)
	b := e.browser(t, "192.0.2.1")
	b.callback(b.start("?invite="+url.QueryEscape(e.invite)), "/login?sso_error=no_account")
	body := `{"token":"` + e.invite + `"}`
	for _, origin := range []string{"https://evil.example", "null", ""} {
		b.header = map[string]string{"Origin": origin}
		for range 25 { // also uses up nothing
			if got := b.send("POST", "/api/private/auth/oidc/invite", body); got.Code != http.StatusForbidden || len(got.Result().Cookies()) != 0 {
				t.Fatalf("origin %q: %d %s", origin, got.Code, got.Body)
			}
		}
	}
	b.header = nil
	if got := b.send("GET", "/api/private/auth/oidc/invite?token="+url.QueryEscape(e.invite), ""); got.Code < 400 {
		t.Errorf("GET: %d", got.Code)
	}
	if got := b.send("POST", "/api/private/auth/oidc/invite", `{}`); got.Code != http.StatusBadRequest {
		t.Errorf("without a token: %d", got.Code)
	}
	if n := e.count(t, `select count(*) from invitations where accepted_at is not null`); n != 0 {
		t.Error("accepted")
	}
	b.callback(b.invited(e.invite), "/")
}

// Someone with an account signs in and accepts on the invitation's page.
func TestSSOInvitationForAConnectedPerson(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, true)
	b := e.browser(t, "192.0.2.1")
	b.callback(b.invited(e.invite), "/invite?token="+url.QueryEscape(e.invite))
	if n := e.count(t, `select count(*) from invitations where accepted_at is not null`); n != 0 {
		t.Error("accepted without asking")
	}
}

func (b *browser) sensitive(want int) {
	b.t.Helper()
	got := b.send("POST", "/api/private/me/password", `{"new_password":"new-password-1"}`)
	if got.Code != want {
		b.t.Fatalf("sensitive action: %d %s, want %d", got.Code, got.Body, want)
	}
}

func TestSSOReauth(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, false)
	b := e.browser(t, "192.0.2.1")
	b.signIn("/")
	b.sensitive(http.StatusForbidden)
	b.reauth("/app?sso=confirmed")
	b.sensitive(http.StatusNoContent)
	// With a password, that is the proof.
	if got := b.send("POST", "/api/private/auth/oidc/begin", `{"purpose":"reauth"}`); got.Code != http.StatusConflict {
		t.Errorf("begin with a password: %d %s", got.Code, got.Body)
	}
}

func TestSSOReauthNeedsAFreshSignIn(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, false)
	b := e.browser(t, "192.0.2.1")
	b.signIn("/")
	e.fake.IDToken = func(c map[string]any) { c["auth_time"] = time.Now().Add(-time.Hour).Unix() }
	b.reauth("/app?sso_error=not_fresh")
	b.sensitive(http.StatusForbidden)
}

func TestSSOReauthIsForTheSamePersonAndSession(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *ssoEnv, *browser){
		"another person": func(_ *testing.T, e *ssoEnv, _ *browser) {
			e.fake.IDToken = func(c map[string]any) { c["sub"] = "subject-2" }
		},
		"another account": func(t *testing.T, e *ssoEnv, _ *browser) {
			e.exec(t, `update user_identities set user_id=$1`, e.viewerID)
		},
		"signed out": func(_ *testing.T, _ *ssoEnv, b *browser) { delete(b.cookies, platformauth.CookieName) },
		"another session": func(t *testing.T, e *ssoEnv, b *browser) {
			other := e.browser(t, "192.0.2.9")
			other.signIn("/")
			b.cookies[platformauth.CookieName] = other.cookies[platformauth.CookieName]
		},
		"impersonated": func(t *testing.T, e *ssoEnv, _ *browser) {
			e.exec(t, `update user_sessions set impersonated_by=$1 where auth_method='oidc'`, e.ownerID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.ownerID, false)
			b := e.browser(t, "192.0.2.1")
			b.signIn("/")
			got := b.send("POST", "/api/private/auth/oidc/begin", `{"purpose":"reauth","next":"/app"}`)
			var answer struct{ URL string }
			if json.Unmarshal(got.Body.Bytes(), &answer) != nil || answer.URL == "" {
				t.Fatalf("begin: %s", got.Body)
			}
			change(t, e, b)
			b.callback(e.fake.Approve(t, answer.URL), "/app?sso_error=person")
			if n := e.count(t, `select count(*) from user_sessions where reauth_at is not null`); n != 0 {
				t.Errorf("%d sessions confirmed", n)
			}
		})
	}
}

func TestSSOReauthAsksForTheSecondFactor(t *testing.T) {
	for _, authTime := range []bool{true, false} {
		e := newSSOEnv(t, nil)
		e.connect(t, e.ownerID, false)
		b := e.browser(t, "192.0.2.1")
		b.signIn("/")
		secret := e.secondFactor(t, e.ownerID)
		if !authTime {
			e.fake.IDToken = func(c map[string]any) { c["auth_time"] = nil }
		}
		b.reauth("/app?sso=code")
		b.sensitive(http.StatusForbidden)
		b.code("000000", http.StatusUnauthorized)
		pending := b.cookies["supermetry_oidc_pending"]
		b.code(e.codeNow(t, secret), http.StatusOK)

		// Used a second time, the same confirmation does not last longer.
		stamp := func() (at time.Time) {
			at, err := e.data.SessionReauthAt(context.Background(), platformcrypto.HashToken(b.cookies[platformauth.CookieName]))
			if err != nil {
				t.Fatal(err)
			}
			return at
		}
		first := stamp()
		e.clock.now = e.clock.now.Add(4 * time.Minute)
		b.cookies["supermetry_oidc_pending"] = pending
		b.code(e.codeNow(t, secret), http.StatusUnauthorized)
		if !stamp().Equal(first) {
			t.Errorf("auth_time=%v: the confirmation was extended", authTime)
		}
		b.sensitive(http.StatusNoContent)
	}
}

// Some providers never say when a person signed in. Without a second factor that
// confirms nothing and allows nothing: someone at an unlocked browser could add
// an authenticator of their own.
func TestSSOReauthWithoutAuthTime(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.ownerID, false)
	e.fake.IDToken = func(c map[string]any) { c["auth_time"] = nil }
	b := e.browser(t, "192.0.2.1")
	b.signIn("/")
	cookies := len(b.cookies)
	b.reauth("/app?sso_error=needs_password")
	if len(b.cookies) != cookies {
		t.Errorf("cookies: %v", b.last.Result().Cookies())
	}
	b.sensitive(http.StatusForbidden)
	if got := b.send("POST", "/api/private/me/totp", `{}`); got.Code != http.StatusForbidden {
		t.Fatalf("enroll: %d %s", got.Code, got.Body)
	}
	if n := e.count(t, `select count(*) from users where totp_enabled or totp_pending_secret_enc is not null`); n != 0 {
		t.Error("a second factor was set up")
	}
	// With a password from the emailed link the account confirms with that.
	hash, err := platformcrypto.HashPassword(context.Background(), "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(t, `update users set password_hash=$2 where id=$1`, e.ownerID, hash)
	if got := b.send("POST", "/api/private/me/totp", `{"current_password":"pw-123456789"}`); got.Code != http.StatusCreated {
		t.Fatalf("enroll with a password: %d %s", got.Code, got.Body)
	}
}

// With a policy that asks for a second factor at once, someone without a
// password must still be able to set one up, whatever their provider sends.
func TestSSOSetsUpTheRequiredSecondFactor(t *testing.T) {
	for name, authTime := range map[string]bool{"provider with auth_time": true, "provider without": false} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.viewerID, false)
			e.secondFactor(t, e.ownerID) // an administrator must have one before the policy
			if err := admin.New(e.data).UpdateTwoFactorPolicy(context.Background(), e.ownerID, admin.TwoFactorPolicy{Scope: admin.ScopeEveryone}); err != nil {
				t.Fatal(err)
			}
			if !authTime {
				e.fake.IDToken = func(c map[string]any) { c["auth_time"] = nil }
			}
			b := e.browser(t, "192.0.2.1")
			sites := func(want int) {
				t.Helper()
				if got := b.send("GET", "/api/private/sites", ""); got.Code != want {
					t.Fatalf("sites: %d %s, want %d", got.Code, got.Body, want)
				}
			}
			b.signIn("/")
			sites(http.StatusUnauthorized)
			if b.me(http.StatusOK)["two_factor_setup_required"] != true {
				t.Fatal("not told to set up a second factor")
			}
			body := `{}`
			if authTime {
				b.reauth("/app?sso=confirmed")
			} else {
				b.reauth("/app?sso_error=needs_password")
				const email, password = "lifecycle-viewer@example.test", "new-password-1"
				if got := b.send("POST", "/api/private/auth/password-reset", `{"email":"`+email+`"}`); got.Code >= 300 {
					t.Fatalf("reset: %d %s", got.Code, got.Body)
				}
				e.auth.StopMail(context.Background()) // returns when the email is out
				_, link, _ := strings.Cut(e.mailer.Sent[len(e.mailer.Sent)-1].Text, "\n\n")
				token := queryToken(t, strings.TrimSpace(link))
				if got := b.send("POST", "/api/private/auth/password-reset/confirm", `{"token":"`+token+`","password":"`+password+`"}`); got.Code >= 300 {
					t.Fatalf("set a password: %d %s", got.Code, got.Body)
				}
				if got := b.send("POST", "/api/private/auth/login", loginBody(email, password)); got.Code != http.StatusOK {
					t.Fatalf("sign in: %d %s", got.Code, got.Body)
				}
				sites(http.StatusUnauthorized)
				body = `{"current_password":"` + password + `"}`
			}
			got := b.send("POST", "/api/private/me/totp", body)
			var answer struct{ URL string }
			if json.Unmarshal(got.Body.Bytes(), &answer) != nil || got.Code != http.StatusCreated {
				t.Fatalf("set up: %d %s", got.Code, got.Body)
			}
			parsed, _ := url.Parse(answer.URL)
			if got := b.send("PATCH", "/api/private/me/totp", `{"code":"`+e.codeNow(t, parsed.Query().Get("secret"))+`"}`); got.Code >= 300 {
				t.Fatalf("finish: %d %s", got.Code, got.Body)
			}
			sites(http.StatusOK)
		})
	}
}

func TestSSOBeginRefusals(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.exec(t, `update users set password_set=false where id=$1`, e.ownerID)
	b := e.browser(t, "192.0.2.1")
	for _, step := range []struct {
		body string
		want int
	}{
		{`{"purpose":"reauth"}`, http.StatusUnauthorized}, // signed out
		{`{"purpose":"reauth"}`, http.StatusConflict},     // not connected
		{`{"purpose":"link"}`, http.StatusBadRequest},     // has its own route
		{`{"purpose":"signin"}`, http.StatusBadRequest},
		{`{"purpose":"reauth","next":"//evil.example"}`, http.StatusBadRequest},
	} {
		if got := b.send("POST", "/api/private/auth/oidc/begin", step.body); got.Code != step.want {
			t.Errorf("%s: %d %s, want %d", step.body, got.Code, got.Body, step.want)
		}
		b.cookies[platformauth.CookieName] = e.cookie
	}
	hash := platformcrypto.HashToken(e.cookie)
	e.exec(t, `update user_sessions set impersonated_by=$2,hard_expires_at=expires_at where id_hash=$1`, hash, e.ownerID)
	if got := b.send("POST", "/api/private/auth/oidc/begin", `{"purpose":"reauth"}`); got.Code != http.StatusForbidden {
		t.Errorf("impersonated: %d %s", got.Code, got.Body)
	}
}

func TestSSOWaitsForTheFirstAdministrator(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	answer := b.start("")
	e.exec(t, `truncate users cascade`)
	login := maps.Clone(b.cookies)
	b.send("GET", "/api/private/auth/oidc/start", "")
	if b.location() != "/login?sso_error=setup" {
		t.Errorf("start: %s", b.location())
	}
	b.cookies = login
	b.otherCallback(answer, "/login?sso_error=setup") // it can go on afterwards
}

func TestSSOFailuresShowAFixedReason(t *testing.T) {
	const leak = "secret-from-the-provider"
	for name, test := range map[string]struct {
		change func(*ssoEnv)
		want   string
	}{
		"down": {func(e *ssoEnv) {
			e.fake.Handle(oidctest.TokenPath, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, leak, 503) })
		}, "unavailable"},
		"refused": {func(e *ssoEnv) {
			e.fake.Handle(oidctest.TokenPath, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, leak, 400) })
		}, "provider"},
		"wrong nonce": {func(e *ssoEnv) { e.fake.IDToken = func(c map[string]any) { c["nonce"] = leak } }, "provider"},
		"clock":       {func(e *ssoEnv) { e.fake.Now = func() time.Time { return time.Now().Add(-time.Hour) } }, "clock"},
		"denied": {func(e *ssoEnv) {
			e.fake.Response = func(v url.Values) { v.Del("code"); v.Set("error", "access_denied"); v.Set("error_description", leak) }
		}, "denied"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.connect(t, e.ownerID, true)
			test.change(e)
			b := e.browser(t, "192.0.2.1")
			answer := b.start("")
			b.callback(answer, "/login?sso_error="+test.want)
			b.me(http.StatusUnauthorized)
			query, _ := url.ParseQuery(answer)
			for _, secret := range []string{leak, query.Get("code"), query.Get("state"), "subject-1", "person@example.com", e.fake.ClientSecret} {
				if secret != "" && strings.Contains(e.logs.String()+b.last.Body.String(), secret) {
					t.Errorf("%q leaked: %s", secret, e.logs)
				}
			}
			if test.want == "provider" && !strings.Contains(e.logs.String(), "single sign-on failed") {
				t.Errorf("the operator is not told: %s", e.logs)
			}
		})
	}
}

// What goes right must not put the person or the tokens into the log either.
func TestSSOLogsNoPersonalData(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.signIn("/login?sso_error=no_account")
	e.connect(t, e.ownerID, true)
	answer := b.start("")
	b.callback(answer, "/")
	query, _ := url.ParseQuery(answer)
	for _, secret := range []string{query.Get("code"), query.Get("state"), "subject-1", "person@example.com", b.cookies[platformauth.CookieName], "192.0.2.1"} {
		if strings.Contains(e.logs.String(), secret) {
			t.Errorf("%q is in the log: %s", secret, e.logs)
		}
	}
}
