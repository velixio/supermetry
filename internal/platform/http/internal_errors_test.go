package platformhttp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/users"
)

// With the database gone, a sign-in must not say that the password is wrong, and
// the log must say what happened.
func TestSignInWithoutDatabaseIsAnInternalError(t *testing.T) {
	handler, data, _ := newSetupTestHandler(t)
	data.Pool.Close()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for path, body := range map[string]string{
		"/api/private/auth/login":                  `{"email":"owner@example.test","password":"pw-123456789"}`,
		"/api/private/auth/password-reset/confirm": `{"token":"token","password":"pw-123456789"}`,
		"/api/private/setup":                       `{"token":"token","email":"owner@example.test","name":"Owner","password":"pw-123456789","org_name":"Acme"}`,
	} {
		log.Reset()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if response.Code != http.StatusInternalServerError || !strings.Contains(log.String(), "closed pool") || strings.Contains(response.Body.String(), "pool") {
			t.Errorf("%s: status=%d body=%s log=%q", path, response.Code, response.Body, log.String())
		}
		if strings.Contains(log.String(), "pw-123456789") || strings.Contains(log.String(), "owner@example.test") {
			t.Errorf("%s: the log contains the request: %q", path, log.String())
		}
	}
}

// A lookup that fails must not end a session for good: once the database
// answers again, the same cookie works.
func TestSessionSurvivesAFailedLookup(t *testing.T) {
	handler, data, ctx := newSetupTestHandler(t)
	if _, err := users.New(data).Create(ctx, "owner@example.test", "Owner", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	token, err := handler.auth.Login(ctx, "owner@example.test", "pw-123456789", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	rename := func(from, to string) {
		t.Helper()
		if _, err := data.Pool.Exec(ctx, `alter table users rename column `+from+` to `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("disabled_at", "gone")
	if _, ok, _ := handler.auth.Session(ctx, token); ok || !strings.Contains(log.String(), "check session") {
		t.Fatalf("signed in %v while the user cannot be read, log %q", ok, log.String())
	}
	rename("gone", "disabled_at")
	if _, ok, _ := handler.auth.Session(ctx, token); !ok {
		t.Fatal("the failed lookup deleted the session")
	}
}

type failingQuery struct{ err error }

func (q failingQuery) Query(context.Context, api.QueryRequest) (api.QueryResponse, error) {
	return api.QueryResponse{}, q.err
}

// checkQueryErrors sends the request to handlers whose queries fail in different
// ways: only what the caller can correct is a 400 with the reason.
func checkQueryErrors(t *testing.T, route string, handler func(failingQuery) http.Handler, request func() *http.Request) {
	t.Helper()
	for _, tt := range []struct {
		err       error
		status    int
		body, log string
	}{
		{errors.New("filter: failed to connect to host db.internal"), http.StatusInternalServerError, "could not be completed", "db.internal"},
		{fmt.Errorf("query: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, "execution time limit", "query timed out"},
		{fmt.Errorf("query: %w", &api.QueryInputError{Detail: "at most 10 filters are allowed"}), http.StatusBadRequest, `"at most 10 filters are allowed"`, ""},
	} {
		log := captureLog(t)
		response := httptest.NewRecorder()
		response.Header().Set("X-Request-ID", "abc123")
		handler(failingQuery{tt.err}).ServeHTTP(response, request())
		if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.body) || strings.Contains(response.Body.String(), "db.internal") {
			t.Errorf("%s, %v: status=%d body=%s", route, tt.err, response.Code, response.Body)
		}
		if tt.log == "" {
			if log.Len() != 0 {
				t.Errorf("%s: logged %s", route, log)
			}
			continue
		}
		for _, want := range []string{tt.log, `route="` + route + `"`, "request_id=abc123"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("%s: log %q does not contain %q", route, log, want)
			}
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &log
}

func TestFailedQueriesOfSharesAndKeysAreAnsweredLikeTheAPI(t *testing.T) {
	handler := func(query failingQuery) http.Handler {
		return platformhttp.New(platformhttp.Deps{
			Authenticator: actorAuthenticator{
				"key":   {KeyID: 5, OrgID: 1, Role: authz.RoleKey, Scopes: []string{"stats:read"}},
				"share": {ShareID: 6, OrgID: 1, Role: authz.RoleShare, SiteIDs: []int32{10}},
			},
			Sites: siteRegistry{10: {ID: 10, OrgID: 1, PublicID: "siteaaaaaaaa", TZ: time.UTC}},
			Query: query,
		})
	}
	for actor, target := range map[string][2]string{
		"key":   {"GET /api/public/v1/stats/summary", "/api/public/v1/stats/summary?site_id=10&period=7d"},
		"share": {"GET /api/private/share/{slug}/stats/summary", "/api/private/share/demo/stats/summary"},
	} {
		checkQueryErrors(t, target[0], handler, func() *http.Request {
			request := httptest.NewRequest(http.MethodGet, target[1], nil)
			request.Header.Set("X-Test-Actor", actor)
			return request
		})
	}
}

// internalError has no request at hand; its line must still name the route.
func TestInternalErrorNamesTheRoute(t *testing.T) {
	handler, data, _ := newSetupTestHandler(t)
	data.Pool.Close()
	log := captureLog(t)
	response := httptest.NewRecorder()
	response.Header().Set("X-Request-ID", "abc123")
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/private/auth/login?next=visitor", strings.NewReader(`{"email":"owner@example.test","password":"pw-123456789"}`)))
	if line := log.String(); response.Code != http.StatusInternalServerError || !strings.Contains(line, `route="POST /api/private/auth/login" request_id=abc123`) || strings.Contains(line, "visitor") {
		t.Fatalf("status=%d log=%q", response.Code, line)
	}
}

func TestInternalErrorsAreLogged(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if file == "private.go" {
			want = 2 // internalError and unavailable, which log
		}
		if got := strings.Count(string(source), "StatusInternalServerError"); got != want {
			t.Errorf("%s writes status 500 %d times, want %d: use internalError", file, got, want)
		}
	}
}
