package platformhttp_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	if _, ok := handler.auth.Session(ctx, token); ok || !strings.Contains(log.String(), "check session") {
		t.Fatalf("signed in %v while the user cannot be read, log %q", ok, log.String())
	}
	rename("gone", "disabled_at")
	if _, ok := handler.auth.Session(ctx, token); !ok {
		t.Fatal("the failed lookup deleted the session")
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
