package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
)

// limited returns the fixture with a handler whose App Monitoring reads are
// bounded by l.
func (f linkFixture) limited(l *querylimit.Limiter) linkFixture {
	f.handler = platformhttp.New(platformhttp.Deps{
		Authenticator: f.authenticator, Sites: f.registry, Store: f.data, TrackingMode: privacy.Identified,
		BaseURL: "https://sm.example.test", Now: func() time.Time { return f.now }, AppReads: l,
	})
	return f
}

func wantQueryLimit(t *testing.T, name string, res *httptest.ResponseRecorder, detail string) {
	t.Helper()
	var p struct {
		Type, Title, Detail string
		Status              int
	}
	_ = json.Unmarshal(res.Body.Bytes(), &p)
	if res.Code != http.StatusServiceUnavailable || res.Header().Get("Content-Type") != "application/problem+json" ||
		p.Type != "https://supermetry.com/problems/query-timeout" || p.Title != "Query timed out" || p.Status != 503 || !strings.Contains(p.Detail, detail) {
		t.Errorf("%s = %d %s, want the query-timeout problem with %q", name, res.Code, res.Body, detail)
	}
}

func TestAppReadsNeedAPlace(t *testing.T) {
	f := newAppHealthFixture(t)
	reads := querylimit.New(1, 30*time.Millisecond) // one place
	h := f.limited(reads)
	_, done, err := reads.Begin(context.Background(), f.pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	site := fmt.Sprintf("/api/private/sites/%d", f.siteID)
	issue := fmt.Sprintf("%s/app/issues/%d", site, f.crashIssue)
	public := fmt.Sprintf("/api/public/v1/sites/%d", f.siteID)
	metric := `{"name":"m","agg":"avg","from":"2026-10-12T00:00:00Z","to":"2026-10-12T12:00:00Z","interval":"1h"}`
	for _, c := range []struct{ actor, method, path, body string }{
		{"viewer", "GET", site + "/app/overview", ""},
		{"viewer", "GET", site + "/app/issues", ""},
		{"editor", "POST", site + "/app/issues/bulk", `{"query":"is:unresolved","change":{"status":"resolved"}}`},
		{"viewer", "GET", issue, ""},
		{"viewer", "GET", issue + "/events", ""},
		{"viewer", "GET", issue + "/feedback", ""},
		{"viewer", "GET", issue + "/merged", ""},
		{"viewer", "GET", site + "/app/feedback", ""},
		{"viewer", "GET", site + "/app/events/c1", ""},
		{"viewer", "GET", site + "/app/compatibility", ""},
		{"viewer", "GET", site + "/app/releases", ""},
		{"viewer", "GET", site + "/app/releases/compare?a=1.0.0&b=1.1.0", ""},
		{"viewer", "GET", site + "/app/releases/1.0.0", ""},
		{"viewer", "GET", site + "/app/deploys", ""},
		{"viewer", "GET", site + "/app/platforms", ""},
		{"viewer", "GET", site + "/app/performance", ""},
		{"viewer", "GET", site + "/app/transactions", ""},
		{"viewer", "GET", site + "/app/transactions/detail?name=x", ""},
		{"viewer", "GET", site + "/app/traces/" + obsTraceHex, ""},
		{"viewer", "GET", site + "/app/performance/regressions?base=1.0.0&target=1.1.0", ""},
		{"viewer", "GET", site + "/app/performance/network", ""},
		{"viewer", "GET", site + "/app/product/active-users", ""},
		{"viewer", "GET", site + "/app/product/adoption?by=release", ""},
		{"viewer", "GET", site + "/app/product/adoption?by=release&total=true", ""},
		{"viewer", "GET", site + "/app/product/engagement", ""},
		{"viewer", "GET", site + "/app/product/features/1/adoption", ""},
		{"viewer", "GET", site + "/obs/logs", ""},
		{"viewer", "GET", site + "/obs/traces/" + obsTraceHex + "/logs", ""},
		{"viewer", "GET", site + "/obs/metrics", ""},
		{"viewer", "POST", site + "/obs/metrics/query", metric},
		{"key", "GET", public + "/obs/logs", ""},
		{"key", "GET", public + "/obs/metrics", ""},
		{"key", "POST", public + "/obs/metrics/query", metric},
		{"key", "GET", public + "/app/product/active-users", ""},
		{"key", "GET", public + "/app/product/adoption?by=release", ""},
		{"key", "GET", public + "/app/product/engagement", ""},
		{"key", "GET", public + "/app/product/features/1/adoption", ""},
	} {
		wantQueryLimit(t, c.method+" "+c.path, h.request(t, c.actor, c.method, c.path, c.body), "too many other queries")
	}
	// Small reads of settings and lists do not wait for a place.
	for _, path := range []string{"/app/monitors", "/app/views", "/app/rules", "/app/assignees", "/app/product/features", "/obs/ingest", fmt.Sprintf("/app/issues/%d/activity", f.crashIssue), fmt.Sprintf("/app/issues/%d/comments", f.crashIssue)} {
		if res := h.request(t, "viewer", "GET", site+path, ""); res.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, res.Code, res.Body)
		}
	}
	// A wrong parameter is answered at once.
	if res := h.request(t, "viewer", "GET", site+"/app/issues?status=nope", ""); res.Code != http.StatusBadRequest {
		t.Errorf("wrong status = %d %s", res.Code, res.Body)
	}
	done()
	if res := h.request(t, "viewer", "GET", site+"/app/overview", ""); res.Code != http.StatusOK {
		t.Errorf("overview with a free place = %d %s", res.Code, res.Body)
	}
}

// Two projects of two people: the one that asks for a lot uses its share, and
// the other still gets answers.
func TestSlowAppReadsOfOneProjectLeavePlacesForAnother(t *testing.T) {
	f := newAppHealthFixture(t)
	ctx := context.Background()
	if err := f.pool.QueryRow(ctx, `update sites set kind = 'app' where id = $1 returning id`, f.otherSite).Scan(new(int32)); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	f.authenticator["second"] = authz.Principal{UserID: f.userID + 1, OrgID: f.authenticator["viewer"].OrgID, Role: authz.RoleViewer}
	h := f.limited(querylimit.New(4, 700*time.Millisecond)) // two places, one for each person

	// Spans are locked, so performance reads run until the time limit.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `lock table spans, span_hour_state in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	slow := make(chan *httptest.ResponseRecorder, 4)
	for range cap(slow) {
		go func() {
			slow <- h.request(t, "viewer", "GET", fmt.Sprintf("/api/private/sites/%d/app/performance", f.siteID), "")
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for running := 0; running != 1; time.Sleep(5 * time.Millisecond) {
		if err := f.pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&running); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d slow reads run, want 1", running)
		}
	}
	start := time.Now()
	res := h.request(t, "second", "GET", fmt.Sprintf("/api/private/sites/%d/app/issues", f.otherSite), "")
	if res.Code != http.StatusOK || time.Since(start) > 600*time.Millisecond {
		t.Errorf("other project = %d after %v: %s", res.Code, time.Since(start), res.Body)
	}
	timedOut := 0
	for range cap(slow) {
		res := <-slow
		wantQueryLimit(t, "slow read", res, "")
		if strings.Contains(res.Body.String(), "shorter period") {
			timedOut++
		}
	}
	if timedOut == 0 {
		t.Error("no slow read reached the time limit")
	}
	var left int
	if err := f.pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d reads still run (%v)", left, err)
	}
}
