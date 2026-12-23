package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"supermetry/internal/api"
	"supermetry/internal/testpg"
)

// Before the first user exists, the server asks the database on every request
// with a key. Without a key there is nothing to check.
func TestAdminKeyWithoutUsersWhileTheDatabaseIsAway(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	pool, _ := testpg.New(t)
	auth := &compatibilityAuthenticator{mode: newCompatibilityMode(pool, nil, nil), platform: api.StaticKey(""), fallback: api.StaticKey(key)}
	router := api.NewRouter(api.Deps{PublicAuth: auth})
	send := func(authorization string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/public/v1/stats/summary?site_id=1&period=7d", nil)
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := send("Bearer wrong"); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong key: status %d", w.Code)
	}
	if w := send("Bearer " + key); w.Code == http.StatusUnauthorized || w.Code == http.StatusServiceUnavailable {
		t.Errorf("the key: status %d", w.Code)
	}
	pool.Close()
	if w := send(""); w.Code != http.StatusUnauthorized {
		t.Errorf("no key while the database is away: status %d", w.Code)
	}
	if w := send("Bearer " + key); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Errorf("the key while the database is away: status %d", w.Code)
	}
}
