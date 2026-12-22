package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/mail"
)

type accountHTTPClock struct {
	now time.Time
}

func (c *accountHTTPClock) Now() time.Time {
	return c.now
}

func (c *accountHTTPClock) Advance(d time.Duration) {
	c.now = c.now.Add(d)
}

func TestTOTPHTTPRequiresReauthenticationAndSupportsRecoveryLifecycle(t *testing.T) {
	clock := &accountHTTPClock{now: time.Now()}
	fixture := newAccountHTTPFixture(t, &mail.Fake{}, platformauth.WithClock(clock))
	for _, route := range []struct {
		method string
		path   string
	}{
		{method: http.MethodDelete, path: "/api/private/me/totp"},
		{method: http.MethodPost, path: "/api/private/me/totp/recovery-codes"},
	} {
		request := httptest.NewRequest(route.method, route.path, nil)
		request.Header.Set("X-CSRF-Token", "token")
		request.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s status=%d body=%s", route.method, route.path, response.Code, response.Body.String())
		}
	}
	if got := fixture.request(t, http.MethodPost, "/api/private/me/totp", `{"current_password":"wrong"}`, true); got.Code != http.StatusUnauthorized {
		t.Fatalf("wrong enrollment password status=%d body=%s", got.Code, got.Body.String())
	}
	enrolled := fixture.request(t, http.MethodPost, "/api/private/me/totp", `{"current_password":"pw-123456789"}`, true)
	if enrolled.Code != http.StatusCreated {
		t.Fatalf("enroll status=%d body=%s", enrolled.Code, enrolled.Body.String())
	}
	var enrollment struct {
		URL           string   `json:"url"`
		RecoveryCodes []string `json:"recovery_codes"`
	}
	if err := json.Unmarshal(enrolled.Body.Bytes(), &enrollment); err != nil {
		t.Fatal(err)
	}
	code := currentTOTPCode(t, enrollment.URL, clock.Now())
	if got := fixture.request(t, http.MethodPatch, "/api/private/me/totp", `{"code":"`+code+`"}`, true); got.Code != http.StatusNoContent {
		t.Fatalf("confirm status=%d body=%s", got.Code, got.Body.String())
	}

	missing := fixture.request(t, http.MethodPost, "/api/private/me/totp/recovery-codes", `{"current_password":"pw-123456789"}`, true)
	if missing.Code != http.StatusUnauthorized {
		t.Fatalf("regenerate without factor status=%d body=%s", missing.Code, missing.Body.String())
	}
	clock.Advance(time.Minute)
	regenerated := fixture.request(t, http.MethodPost, "/api/private/me/totp/recovery-codes", `{"current_password":"pw-123456789","code":"`+enrollment.RecoveryCodes[0]+`"}`, true)
	if regenerated.Code != http.StatusOK {
		t.Fatalf("regenerate status=%d body=%s", regenerated.Code, regenerated.Body.String())
	}
	var recovery struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	if err := json.Unmarshal(regenerated.Body.Bytes(), &recovery); err != nil {
		t.Fatal(err)
	}
	if len(recovery.RecoveryCodes) != 10 || recovery.RecoveryCodes[0] == enrollment.RecoveryCodes[0] {
		t.Fatalf("regenerated recovery codes = %v", recovery.RecoveryCodes)
	}
	disabled := fixture.request(t, http.MethodDelete, "/api/private/me/totp", `{"current_password":"pw-123456789","code":"`+recovery.RecoveryCodes[0]+`"}`, true)
	if disabled.Code != http.StatusNoContent {
		t.Fatalf("disable status=%d body=%s", disabled.Code, disabled.Body.String())
	}
	user, err := fixture.store.UserByID(context.Background(), fixture.userID)
	if err != nil {
		t.Fatal(err)
	}
	if user.TOTPEnabled {
		t.Fatal("TOTP remains enabled")
	}
}

// After five wrong codes the answer carries the time that is really left, but
// only to a caller who has the right password.
func TestSecondFactorLockoutTellsTheRemainingTime(t *testing.T) {
	clock := &accountHTTPClock{now: time.Now()}
	fixture := newAccountHTTPFixture(t, &mail.Fake{}, platformauth.WithClock(clock), platformauth.WithLoginAttemptCapacity(100))
	ctx := context.Background()
	enrollmentURL, recovery, err := fixture.auth.EnrollTOTP(ctx, fixture.userID, "pw-123456789", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.auth.ConfirmTOTP(ctx, fixture.userID, currentTOTPCode(t, enrollmentURL, clock.Now())); err != nil {
		t.Fatal(err)
	}
	login := func(password, code string) *httptest.ResponseRecorder {
		return fixture.request(t, http.MethodPost, "/api/private/auth/login", `{"email":"owner@example.test","password":"`+password+`","totp_code":"`+code+`"}`, false)
	}
	wrongPassword := login("wrong", recovery[0])
	if wrongPassword.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password status=%d body=%s", wrongPassword.Code, wrongPassword.Body.String())
	}
	for i := range 5 {
		if got := login("pw-123456789", "wrong-code"); got.Code != http.StatusUnauthorized || got.Header().Get("Retry-After") != "" {
			t.Fatalf("wrong code %d status=%d retry-after=%q", i+1, got.Code, got.Header().Get("Retry-After"))
		}
	}

	clock.Advance(90*time.Second + 500*time.Millisecond)
	expectLocked := func(name string, got *httptest.ResponseRecorder, retryAfter string) {
		t.Helper()
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(got.Body.Bytes(), &body)
		if got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") != retryAfter || body.Code != "second_factor_locked" {
			t.Fatalf("%s: status=%d retry-after=%q body=%s, want 429 after %s s", name, got.Code, got.Header().Get("Retry-After"), got.Body.String(), retryAfter)
		}
	}
	expectLocked("sign-in", login("pw-123456789", recovery[0]), "810")
	for _, tt := range []struct{ name, method, path, body string }{
		{"confirm identity", http.MethodPost, "/api/private/auth/reauth", `{"password":"%s","totp_code":"123456"}`},
		{"delete account", http.MethodDelete, "/api/private/me", `{"password":"%s","totp_code":"123456"}`},
		{"disable", http.MethodDelete, "/api/private/me/totp", `{"current_password":"%s","code":"123456"}`},
	} {
		expectLocked(tt.name, fixture.request(t, tt.method, tt.path, fmt.Sprintf(tt.body, "pw-123456789"), true), "810")
		got := fixture.request(t, tt.method, tt.path, fmt.Sprintf(tt.body, "wrong"), true)
		if got.Code != http.StatusUnauthorized || got.Header().Get("Retry-After") != "" {
			t.Fatalf("%s with a wrong password: status=%d retry-after=%q body=%s", tt.name, got.Code, got.Header().Get("Retry-After"), got.Body.String())
		}
	}
	// Without the password the answer is the same as before the lockout.
	locked := login("wrong", recovery[0])
	if locked.Code != wrongPassword.Code || locked.Body.String() != wrongPassword.Body.String() || locked.Header().Get("Retry-After") != "" {
		t.Fatalf("wrong password during the lockout: status=%d retry-after=%q body=%s", locked.Code, locked.Header().Get("Retry-After"), locked.Body.String())
	}

	clock.Advance(809 * time.Second)
	expectLocked("last second", login("pw-123456789", recovery[0]), "1")
	clock.Advance(time.Second)
	if got := login("pw-123456789", recovery[0]); got.Code != http.StatusOK {
		t.Fatalf("after the lockout: status=%d body=%s", got.Code, got.Body.String())
	}
}

// The password limit keeps its fixed delay: it applies before the password is checked.
func TestPasswordLimitDoesNotTellTheSecondFactorLockout(t *testing.T) {
	fixture := newAccountHTTPFixture(t, &mail.Fake{}, platformauth.WithClock(&accountHTTPClock{now: time.Now()}))
	var got *httptest.ResponseRecorder
	for range 4 {
		got = fixture.request(t, http.MethodPost, "/api/private/auth/login", `{"email":"owner@example.test","password":"wrong","totp_code":"123456"}`, false)
	}
	if got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") != "60" || strings.Contains(got.Body.String(), "second_factor_locked") {
		t.Fatalf("status=%d retry-after=%q body=%s", got.Code, got.Header().Get("Retry-After"), got.Body.String())
	}
}

func currentTOTPCode(t *testing.T, otpauthURL string, now time.Time) string {
	t.Helper()
	parsed, err := url.Parse(otpauthURL)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(parsed.Query().Get("secret"), now)
	if err != nil {
		t.Fatal(err)
	}
	return code
}
