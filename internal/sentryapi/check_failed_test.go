package sentryapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"supermetry/internal/db"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/store"
	"supermetry/internal/testpg"
)

// sentry-cli sends a request again after a 503, but not after a 401 (see
// RETRY_STATUS_CODES in its source).
func TestAKeyThatCannotBeCheckedIsNotInvalid(t *testing.T) {
	pool, _ := testpg.New(t)
	if err := db.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `alter table api_keys rename to gone`); err != nil {
		t.Fatal(err)
	}
	k := keys.New(&store.Store{Pool: pool})
	t.Cleanup(k.Close)
	h := New(Deps{Pool: pool, Keys: k})
	for _, path := range []string{"/api/0/", "/api/0/organizations/acme/"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer pnl_abcdefgh_"+strings.Repeat("A", 35))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || strings.Contains(w.Body.String(), "api_keys") {
			t.Errorf("%s: status %d, body %s", path, w.Code, w.Body)
		}
	}
}
