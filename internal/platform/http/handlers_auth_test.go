package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"supermetry/internal/db"
	platformauth "supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
	"supermetry/internal/testpg"
)

func TestSetupStatusReportsOnlyAvailability(t *testing.T) {
	tests := []struct {
		name      string
		addUser   bool
		available bool
	}{
		{name: "empty installation", available: true},
		{name: "initialized installation", addUser: true, available: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, data, ctx := newSetupTestHandler(t)
			if tt.addUser {
				if _, err := users.New(data).Create(ctx, "owner@example.test", "Owner", "pw-123456789"); err != nil {
					t.Fatal(err)
				}
			}

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/private/setup/status", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body) != 1 || body["available"] != tt.available {
				t.Fatalf("body=%v, want only available=%t", body, tt.available)
			}
		})
	}
}

func TestSetupPostRejectedAfterInitialization(t *testing.T) {
	handler, _, ctx := newSetupTestHandler(t)
	authService := setupAuthFromHandler(t, handler)
	setupURL, ok := authService.SetupURL(ctx)
	if !ok {
		t.Fatal("setup URL missing")
	}
	parsed, err := url.Parse(setupURL)
	if err != nil {
		t.Fatal(err)
	}
	token := parsed.Query().Get("token")
	body := fmt.Sprintf(`{"token":%q,"email":"owner@example.test","name":"Owner","password":"pw-123456789","org_name":"Acme"}`, token)

	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/api/private/setup", strings.NewReader(body)))
	if first.Code != http.StatusCreated {
		t.Fatalf("first setup status=%d body=%s, want 201", first.Code, first.Body.String())
	}

	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodPost, "/api/private/setup", strings.NewReader(body)))
	if second.Code != http.StatusBadRequest {
		t.Fatalf("repeated setup status=%d body=%s, want 400", second.Code, second.Body.String())
	}
}

func setupBody(t *testing.T, handler *setupTestHandler, ctx context.Context) string {
	t.Helper()
	setupURL, ok := handler.auth.SetupURL(ctx)
	if !ok {
		t.Fatal("setup URL missing")
	}
	return fmt.Sprintf(`{"token":%q,"email":"Owner@example.test","name":"Owner","password":"pw-123456789","org_name":"Acme"}`, queryToken(t, setupURL))
}

func TestSetupSignsTheFirstPersonIn(t *testing.T) {
	handler, data, ctx := newSetupTestHandler(t)
	organizations := orgs.New(data)
	handler.Handler = platformhttp.New(platformhttp.Deps{Auth: handler.auth, Store: data, Orgs: organizations,
		Authenticator: platformhttp.NewAuthenticator(handler.auth, nil, nil, organizations)})
	body := setupBody(t, handler, ctx)
	send := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0")
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	refused := send(http.MethodPost, "/api/private/setup", strings.Replace(body, `"token":"`, `"token":"x`, 1))
	if refused.Code != http.StatusBadRequest || len(refused.Result().Cookies()) != 0 {
		t.Fatalf("setup with a wrong token: status=%d cookies=%v", refused.Code, refused.Result().Cookies())
	}

	first := send(http.MethodPost, "/api/private/setup", body)
	var answer struct {
		UserID        int64 `json:"user_id"`
		OrgID         int64 `json:"org_id"`
		Authenticated bool  `json:"authenticated"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil || first.Code != http.StatusCreated {
		t.Fatalf("setup status=%d body=%s, %v", first.Code, first.Body, err)
	}
	if answer.UserID == 0 || answer.OrgID == 0 || !answer.Authenticated {
		t.Fatalf("setup answer = %+v", answer)
	}
	if me := send(http.MethodGet, "/api/private/me", "", first.Result().Cookies()...); me.Code != http.StatusOK {
		t.Fatalf("me after setup: status=%d body=%s", me.Code, me.Body)
	}

	// It is the same as a sign-in on the sign-in page.
	login := send(http.MethodPost, "/api/private/auth/login", loginBody("owner@example.test", "pw-123456789"))
	shape := func(response *httptest.ResponseRecorder) (out []string) {
		for _, cookie := range response.Result().Cookies() {
			cookie.Value = ""
			out = append(out, cookie.String())
		}
		return out
	}
	if got, want := shape(first), shape(login); len(got) != 2 || !slices.Equal(got, want) {
		t.Errorf("cookies of setup = %q, of a sign-in = %q", got, want)
	}
	var sessions, kinds, audits int
	if err := data.Pool.QueryRow(ctx, `select count(*), count(distinct (expires_at - created_at, hard_expires_at is null, device_label, ip_address, browser)),
		(select count(*) from audit_log where action='auth.login' and actor_user_id=$1 and org_id=$2)
		from user_sessions where user_id=$1`, answer.UserID, answer.OrgID).Scan(&sessions, &kinds, &audits); err != nil {
		t.Fatal(err)
	}
	if sessions != 2 || kinds != 1 || audits != 2 {
		t.Errorf("sessions=%d kinds=%d sign-ins in the audit log=%d, want 2, 1 and 2", sessions, kinds, audits)
	}

	second := send(http.MethodPost, "/api/private/setup", body)
	if second.Code != http.StatusBadRequest || len(second.Result().Cookies()) != 0 {
		t.Errorf("repeated setup: status=%d cookies=%v", second.Code, second.Result().Cookies())
	}
}

func TestSetupKeepsTheSignInLimit(t *testing.T) {
	handler, data, ctx := newSetupTestHandler(t)
	body := setupBody(t, handler, ctx)
	post := func(path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return response
	}
	for tries := 0; post("/api/private/auth/login", loginBody("owner@example.test", "wrong")).Code != http.StatusTooManyRequests; tries++ {
		if tries > 100 {
			t.Fatal("the sign-in limit is never reached")
		}
	}
	response := post("/api/private/setup", body)
	if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), `"authenticated":false`) || len(response.Result().Cookies()) != 0 {
		t.Fatalf("setup status=%d body=%s cookies=%v", response.Code, response.Body, response.Result().Cookies())
	}
	var accounts, sessions int
	if err := data.Pool.QueryRow(ctx, `select (select count(*) from users where not is_system), (select count(*) from user_sessions)`).Scan(&accounts, &sessions); err != nil || accounts != 1 || sessions != 0 {
		t.Fatalf("accounts=%d sessions=%d, %v; want 1 and 0", accounts, sessions, err)
	}
}

type setupTestHandler struct {
	http.Handler
	auth *platformauth.Auth
}

func newSetupTestHandler(t *testing.T) (*setupTestHandler, *store.Store, context.Context) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	authService := platformauth.New(data, &mail.Fake{}, box, "https://supermetry.example")
	return &setupTestHandler{
		Handler: platformhttp.New(platformhttp.Deps{Auth: authService}),
		auth:    authService,
	}, data, ctx
}

func setupAuthFromHandler(t *testing.T, handler *setupTestHandler) *platformauth.Auth {
	t.Helper()
	return handler.auth
}

// createSetupAdmin gives the server its administrator so that signup is available.
func createSetupAdmin(t *testing.T, ctx context.Context, data *store.Store) {
	t.Helper()
	if _, err := data.Pool.Exec(ctx, `insert into users(email,name,password_hash,is_admin) values ('root@admin.test','Root','x',true)`); err != nil {
		t.Fatal(err)
	}
}

func TestSignupBeforeSetupPointsToTheSetupLink(t *testing.T) {
	handler, data, ctx := newSetupTestHandler(t)
	open := platformhttp.New(platformhttp.Deps{Auth: handler.auth, Signup: "open"})
	signup := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		open.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/private/auth/signup", strings.NewReader(`{"email":"new@example.test","name":"New","password":"pw-123456789","org_name":"New"}`)))
		return response
	}

	refused := signup()
	var problem struct{ Type, Detail string }
	if err := json.Unmarshal(refused.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if refused.Code != http.StatusConflict || !strings.HasSuffix(problem.Type, "/setup-required") || !strings.Contains(problem.Detail, "setup link") || len(refused.Result().Cookies()) != 0 {
		t.Fatalf("signup before setup: status=%d body=%s", refused.Code, refused.Body.String())
	}

	createSetupAdmin(t, ctx, data)
	if created := signup(); created.Code != http.StatusCreated {
		t.Fatalf("signup after setup: status=%d body=%s", created.Code, created.Body.String())
	}
}
