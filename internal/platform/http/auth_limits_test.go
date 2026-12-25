package platformhttp_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/shares"
	"supermetry/internal/platform/users"
	"supermetry/internal/updatehelper"
)

const (
	limitsOwner    = "lifecycle-owner@example.test"
	limitsPassword = "pw-123456789"
)

var limitsSecret = []byte("0123456789abcdef0123456789abcdef")

type authLimitsEnv struct {
	lifecycleHTTPFixture
	handler http.Handler
	auth    *platformauth.Auth
	mailer  *mail.Fake
	invites *invites.Invites
	clock   *stepUpClock
	cookie  string
	siteID  int32
	share   string
	invite  string
}

// newAuthLimitsEnv wires every service that hashes or checks a password. The
// owner is also an instance admin.
func newAuthLimitsEnv(t *testing.T) *authLimitsEnv {
	t.Helper()
	ctx := context.Background()
	f := newLifecycleHTTPFixture(t)
	if _, err := f.data.Pool.Exec(ctx, `update users set is_admin=true where id=$1`, f.ownerID); err != nil {
		t.Fatal(err)
	}
	box, err := platformcrypto.NewSecretBox(limitsSecret, "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	clock := &stepUpClock{now: time.Now()} // Stands still, so budgets do not refill.
	e := &authLimitsEnv{clock: clock, lifecycleHTTPFixture: f, mailer: &mail.Fake{}, siteID: f.createSite(t, "Limits")}
	e.auth = platformauth.New(f.data, e.mailer, box, "https://supermetry.example", platformauth.WithAuditSecret(limitsSecret), platformauth.WithClock(clock), platformauth.WithPolicySource(admin.New(f.data)))
	shareService := shares.New(f.data, limitsSecret)
	inviteService := invites.New(f.data, users.New(f.data), e.mailer, "https://supermetry.example", invites.WithClock(clock))
	e.invites = inviteService
	owner := authz.Principal{UserID: f.ownerID, OrgID: f.orgID, Role: authz.RoleOwner}
	if e.share, _, err = shareService.Create(ctx, owner, e.siteID, limitsPassword); err != nil {
		t.Fatal(err)
	}
	link, err := inviteService.Create(ctx, owner, "invited@example.test", authz.RoleViewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	e.invite = parsed.Query().Get("token")
	e.handler = platformhttp.New(platformhttp.Deps{
		BaseURL: "https://supermetry.example", Now: clock.Now, Version: "v1.2.0", Signup: "open", SecretKey: limitsSecret, SSOName: "Example",
		Auth: e.auth, Authenticator: platformhttp.NewAuthenticator(e.auth, nil, shareService, f.orgs),
		Store: f.data, Sites: f.registry, Orgs: f.orgs, Shares: shareService, Invites: inviteService,
		Admin: admin.New(f.data), Mutations: platformhttp.Services{Sites: f.sites, Store: f.data},
		UpdateMode: updatehelper.DeploymentBinary, UpdateStarter: &fakeUpdateStarter{},
	})
	if e.cookie, err = e.auth.Login(ctx, limitsOwner, limitsPassword, "", "test"); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *authLimitsEnv) from(remote, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = remote
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Supermetry-Org", itoa64(e.orgID))
	req.Header.Set("X-CSRF-Token", "token")
	req.Header.Set("Origin", "https://supermetry.example")
	req.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
	if !strings.HasPrefix(path, "/api/private/invitations/") { // Accepted by someone without an account.
		req.AddCookie(&http.Cookie{Name: platformauth.CookieName, Value: e.cookie})
	}
	response := httptest.NewRecorder()
	e.handler.ServeHTTP(response, req)
	return response
}

func loginBody(email, password string) string {
	return `{"email":"` + email + `","password":"` + password + `"}`
}

func TestBusyPasswordHashingIsATemporaryError(t *testing.T) {
	e := newAuthLimitsEnv(t)
	ctx := context.Background()
	if _, err := e.auth.StartReset(ctx, "lifecycle-viewer@example.test"); err != nil {
		t.Fatal(err)
	}
	_, link, _ := strings.Cut(e.mailer.Sent[len(e.mailer.Sent)-1].Text, "\n\n")
	resetToken := queryToken(t, strings.TrimSpace(link))

	site, org := "/api/private/sites/"+itoa32(e.siteID), "/api/private/orgs/"+itoa64(e.orgID)
	viewer := "/api/private/admin/users/" + itoa64(e.viewerID)
	password := `{"password":"` + limitsPassword + `"}`
	currentPassword := `{"current_password":"` + limitsPassword + `"}`
	calls := []struct{ name, method, path, body string }{
		{"login, known email", "POST", "/api/private/auth/login", loginBody(limitsOwner, limitsPassword)},
		{"login, unknown email", "POST", "/api/private/auth/login", loginBody("nobody@example.test", limitsPassword)},
		{"signup", "POST", "/api/private/auth/signup", `{"email":"new@example.test","name":"New","password":"pw-123456789","org_name":"New"}`},
		{"reset", "POST", "/api/private/auth/password-reset/confirm", `{"token":"` + resetToken + `","password":"new-password-1"}`},
		{"reset with sign-in", "POST", "/api/private/auth/password-reset/confirm", `{"token":"` + resetToken + `","password":"new-password-1","sign_in":true}`},
		{"accept invitation", "POST", "/api/private/invitations/" + e.invite + "/accept", `{"name":"Invited","password":"pw-123456789"}`},
		{"open share", "POST", "/api/private/share/" + e.share + "/open", password},
		{"create share", "POST", site + "/shares", password},
		{"reauthenticate", "POST", "/api/private/auth/reauth", password},
		{"change email", "POST", "/api/private/me/email", `{"new_email":"changed@example.test","password":"pw-123456789"}`},
		{"change password", "POST", "/api/private/me/password", `{"current_password":"pw-123456789","new_password":"new-password-1"}`},
		{"enroll TOTP", "POST", "/api/private/me/totp", currentPassword},
		{"disable TOTP", "DELETE", "/api/private/me/totp", currentPassword},
		{"recovery codes", "POST", "/api/private/me/totp/recovery-codes", currentPassword},
		{"delete account", "DELETE", "/api/private/me", password},
		{"delete organization", "DELETE", org, password},
		{"purge data", "POST", site + "/purge-requests", `{"from":"2026-10-01","to":"2026-10-05","source":"spam.test","password":"pw-123456789"}`},
		{"admin password reset", "POST", viewer + "/password-reset", password},
		{"admin impersonate", "POST", viewer + "/impersonate", password},
		{"admin update", "POST", "/api/private/admin/update/apply", `{"target_version":"v1.3.0","idempotency_key":"update-2026-10-14","password":"pw-123456789"}`},
	}
	// Every endpoint has its own client, so that no budget runs out.
	remote := func(name string) string {
		return fmt.Sprintf("192.0.2.%d:1234", 1+slices.IndexFunc(calls, func(c struct{ name, method, path, body string }) bool { return c.name == name }))
	}
	restore := platformcrypto.SaturatePasswordHashing()
	defer restore()
	want := e.from("198.51.100.1:1", calls[0].method, calls[0].path, calls[0].body)
	for _, call := range calls {
		for range 2 {
			got := e.from(remote(call.name), call.method, call.path, call.body)
			if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") != "5" || got.Header().Get("Content-Type") != "application/problem+json" {
				t.Errorf("%s: status=%d headers=%v body=%s, want 503 with Retry-After", call.name, got.Code, got.Header(), got.Body)
			}
			if got.Body.String() != want.Body.String() || len(got.Result().Cookies()) != 0 {
				t.Errorf("%s: body=%s cookies=%v, want %s and none", call.name, got.Body, got.Result().Cookies(), want.Body)
			}
		}
	}
	// An account nobody can sign in to yet needs no hashing.
	if got := e.from("198.51.100.1:1", "POST", "/api/private/admin/users", `{"email":"created@example.test","name":"Created"}`); got.Code != http.StatusCreated {
		t.Errorf("admin create user while busy: status=%d body=%s, want 201", got.Code, got.Body)
	}
	restore()

	// One-time tokens survived.
	for _, name := range []string{"login, known email", "reset", "accept invitation", "open share"} {
		call := calls[slices.IndexFunc(calls, func(c struct{ name, method, path, body string }) bool { return c.name == name })]
		if got := e.from(remote(call.name), call.method, call.path, call.body); got.Code/100 != 2 {
			t.Errorf("%s after busy: status=%d body=%s", name, got.Code, got.Body)
		}
	}
	if err := e.auth.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var failures int
	if err := e.data.Pool.QueryRow(ctx, `select count(*) from audit_log where action='auth.login_failed'`).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if failures != 0 {
		t.Errorf("failed-login audit entries = %d, want 0", failures)
	}
}

func TestBusySetupIsATemporaryError(t *testing.T) {
	handler, _, ctx := newSetupTestHandler(t)
	setupURL, ok := handler.auth.SetupURL(ctx)
	if !ok {
		t.Fatal("setup URL missing")
	}
	_, token, _ := strings.Cut(setupURL, "token=")
	post := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/private/setup", strings.NewReader(
			`{"token":"`+token+`","email":"owner@example.test","name":"Owner","password":"pw-123456789","org_name":"Acme"}`)))
		return response
	}
	restore := platformcrypto.SaturatePasswordHashing()
	defer restore()
	if got := post(); got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") == "" {
		t.Fatalf("busy status=%d body=%s, want 503 with Retry-After", got.Code, got.Body)
	}
	restore()
	if got := post(); got.Code != http.StatusCreated {
		t.Fatalf("status after busy=%d body=%s, want 201", got.Code, got.Body)
	}
}

func TestClientLimitsGroupIPv6ByNetwork(t *testing.T) {
	e := newAuthLimitsEnv(t)
	endpoints := []struct {
		name, path, body string
		allowed          int // attempts per client before 429
	}{
		{"login", "/api/private/auth/login", loginBody("nobody@example.test", "wrong"), 3},
		{"reset", "/api/private/auth/password-reset", `{"email":"nobody@example.test"}`, 3},
		{"share", "/api/private/share/" + e.share + "/open", `{"password":"wrong"}`, 5},
		// Shares the login client budget, so the 4 login requests above count.
		{"signup", "/api/private/auth/signup", `{"email":"","name":"","password":"","org_name":""}`, 16},
	}
	for _, endpoint := range endpoints {
		limited := func(remote string) bool {
			return e.from(remote, http.MethodPost, endpoint.path, endpoint.body).Code == http.StatusTooManyRequests
		}
		for i := range endpoint.allowed {
			if limited("[2001:db8:1:1::" + itoa64(int64(i+1)) + "]:1234") {
				t.Fatalf("%s: attempt %d limited, want %d allowed", endpoint.name, i+1, endpoint.allowed)
			}
		}
		if !limited("[2001:db8:1:1:ffff::1]:1234") {
			t.Errorf("%s: another address of the same /64 was not limited", endpoint.name)
		}
		if limited("[2001:db8:1:2::1]:1234") {
			t.Errorf("%s: a different /64 was limited", endpoint.name)
		}
	}

	// IPv4-mapped addresses are the IPv4 client, not one shared /64.
	login := func(remote string) int {
		return e.from(remote, http.MethodPost, "/api/private/auth/login", loginBody("mapped@example.test", "wrong")).Code
	}
	for _, remote := range []string{"192.0.2.1:1", "[::ffff:192.0.2.1]:1", "192.0.2.1:2"} {
		if got := login(remote); got != http.StatusUnauthorized {
			t.Fatalf("login from %s status=%d, want 401", remote, got)
		}
	}
	if got := login("[::ffff:192.0.2.1]:2"); got != http.StatusTooManyRequests {
		t.Errorf("mapped form of a limited IPv4 address: status=%d, want 429", got)
	}
	if got := login("[::ffff:192.0.2.2]:1"); got != http.StatusUnauthorized {
		t.Errorf("another mapped IPv4 address: status=%d, want 401", got)
	}
}

func TestFailedLoginAuditKeepsTheExactClient(t *testing.T) {
	e := newAuthLimitsEnv(t)
	var want []string
	for _, address := range []string{"2001:db8:1:1::1", "2001:db8:1:1::2"} {
		if got := e.from("["+address+"]:1234", http.MethodPost, "/api/private/auth/login", loginBody(limitsOwner, "wrong")); got.Code != http.StatusUnauthorized {
			t.Fatalf("status=%d body=%s", got.Code, got.Body)
		}
		client := sha256.Sum256([]byte(address))
		mac := hmac.New(sha256.New, limitsSecret)
		mac.Write([]byte("supermetry/auth-login-client/v1\x00" + hex.EncodeToString(client[:])))
		want = append(want, hex.EncodeToString(mac.Sum(nil)))
	}
	ctx := context.Background()
	if err := e.auth.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := e.data.Pool.QueryRow(ctx, `select array_agg(metadata->>'client_hash') from audit_log where action='auth.login_failed'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("client hashes = %v, want %v", got, want)
	}
}

// Each step of a normal user's bad day succeeds without waiting.
func TestOrdinaryMishapsDoNotLockAnyoneOut(t *testing.T) {
	const remote = "192.0.2.10:1234"
	login := func(e *authLimitsEnv, email, password string) int {
		return e.from(remote, http.MethodPost, "/api/private/auth/login", loginBody(email, password)).Code
	}
	// twice sends a request two times at once and returns the sorted statuses.
	twice := func(send func() int) []int {
		statuses := make(chan int, 2)
		for range 2 {
			go func() { statuses <- send() }()
		}
		got := []int{<-statuses, <-statuses}
		slices.Sort(got)
		return got
	}
	t.Run("mistyped password, then a double click", func(t *testing.T) {
		e := newAuthLimitsEnv(t)
		if got := login(e, limitsOwner, "pw-12345678"); got != http.StatusUnauthorized {
			t.Fatalf("mistyped login = %d, want 401", got)
		}
		if got := twice(func() int { return login(e, limitsOwner, limitsPassword) }); !slices.Equal(got, []int{200, 200}) {
			t.Fatalf("double-clicked login = %v, want both 200", got)
		}
	})
	t.Run("connection lost during a reset, then a double click", func(t *testing.T) {
		e := newAuthLimitsEnv(t)
		const email = "lifecycle-viewer@example.test"
		if _, err := e.auth.StartReset(context.Background(), email); err != nil {
			t.Fatal(err)
		}
		_, link, _ := strings.Cut(e.mailer.Sent[len(e.mailer.Sent)-1].Text, "\n\n")
		body := `{"token":"` + queryToken(t, strings.TrimSpace(link)) + `","password":"new-password-1"}`
		const path = "/api/private/auth/password-reset/confirm"

		for range 2 {
			ctx, cancel := context.WithCancel(context.Background())
			restore := platformcrypto.HookPasswordHashing(cancel)
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
			req.RemoteAddr = remote
			e.handler.ServeHTTP(httptest.NewRecorder(), req)
			restore()
			cancel()
		}
		// The link still works, once.
		if got := twice(func() int { return e.from(remote, http.MethodPost, path, body).Code }); !slices.Equal(got, []int{204, 400}) {
			t.Fatalf("double-clicked reset = %v, want 204 and 400", got)
		}
		if got := login(e, email, "new-password-1"); got != http.StatusOK {
			t.Fatalf("login with the new password = %d, want 200", got)
		}
	})
}

func TestPasswordBudgetsAnswer429(t *testing.T) {
	e := newAuthLimitsEnv(t)
	if _, err := e.auth.StartReset(context.Background(), "lifecycle-viewer@example.test"); err != nil {
		t.Fatal(err)
	}
	_, link, _ := strings.Cut(e.mailer.Sent[len(e.mailer.Sent)-1].Text, "\n\n")
	reset := queryToken(t, strings.TrimSpace(link))
	restore := platformcrypto.SaturatePasswordHashing()
	defer restore()
	for _, tt := range []struct {
		name, path, body string
		allowed          int
		remote           func(i int) string
	}{
		{"reset link from many clients", "/api/private/auth/password-reset/confirm", `{"token":"` + reset + `","password":"new-password-1"}`, 5, func(i int) string { return fmt.Sprintf("192.0.2.%d:1", i+1) }},
		{"unknown reset links from one client", "/api/private/auth/password-reset/confirm", `{"token":"nope","password":"new-password-1"}`, 20, func(int) string { return "198.51.100.1:1" }},
		{"invitation from many clients", "/api/private/invitations/" + e.invite + "/accept", `{"name":"Invited","password":"pw-123456789"}`, 5, func(i int) string { return fmt.Sprintf("192.0.2.%d:1", i+1) }},
		{"protected shares by one user", "/api/private/sites/" + itoa32(e.siteID) + "/shares", `{"password":"pw-123456789"}`, 9 /* the fixture made one */, func(i int) string { return fmt.Sprintf("192.0.2.%d:1", i+1) }},
		{"signups from one /48", "/api/private/auth/signup", `{"email":"new@example.test","name":"New","password":"pw-123456789","org_name":"New"}`, 120, func(i int) string { return fmt.Sprintf("[2001:db8:1:%x::1]:1", i+1) }},
	} {
		for i := range tt.allowed {
			if got := e.from(tt.remote(i), http.MethodPost, tt.path, tt.body); got.Code == http.StatusTooManyRequests {
				t.Fatalf("%s: attempt %d limited, want %d allowed", tt.name, i+1, tt.allowed)
			}
		}
		if got := e.from(tt.remote(tt.allowed), http.MethodPost, tt.path, tt.body); got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") == "" {
			t.Errorf("%s: status=%d body=%s, want 429 with Retry-After", tt.name, got.Code, got.Body)
		}
	}
}

// The answer at the limit of emails is the same for an address with an account and
// for one without.
func TestTooManyResetEmailsOfOneClient(t *testing.T) {
	e := newAuthLimitsEnv(t)
	const path = "/api/private/auth/password-reset"
	ask := func(email string) *httptest.ResponseRecorder {
		return e.from("198.51.100.7:1", http.MethodPost, path, `{"email":"`+email+`"}`)
	}
	for i := range 20 {
		if got := ask(fmt.Sprintf("none%d@example.test", i)); got.Code != http.StatusAccepted {
			t.Fatalf("request %d: status=%d body=%s", i, got.Code, got.Body)
		}
	}
	e.clock.now = e.clock.now.Add(time.Minute) // for the other limit, of requests per minute
	var bodies []string
	for _, email := range []string{limitsOwner, "nobody@example.test"} {
		got := ask(email)
		wait, err := strconv.Atoi(got.Header().Get("Retry-After"))
		if got.Code != http.StatusTooManyRequests || err != nil || wait <= 60 || wait > 480 || !strings.Contains(got.Body.String(), `"rate_limited"`) {
			t.Errorf("%s: status=%d wait=%d, %v, body=%s", email, got.Code, wait, err, got.Body)
		}
		bodies = append(bodies, got.Body.String())
	}
	if bodies[0] != bodies[1] {
		t.Errorf("the answers differ: %s and %s", bodies[0], bodies[1])
	}
	if got := e.from("198.51.100.8:1", http.MethodPost, path, `{"email":"nobody@example.test"}`); got.Code != http.StatusAccepted {
		t.Errorf("another client: status=%d body=%s", got.Code, got.Body)
	}
}
