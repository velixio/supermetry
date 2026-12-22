package sentryingest

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appingest"
	"supermetry/internal/appmonitors"
	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type refusingCheckIns struct{}

func (refusingCheckIns) Enqueue(appmonitors.CheckIn) bool { return false }

type dropEnv struct {
	*env
	pool     *pgxpool.Pool
	recorder *dropstats.Recorder
}

// newDropEnv is newStubEnv with drop statistics that reach a database holding
// both projects and website 44. The first project's key allows one origin only.
func newDropEnv(t *testing.T) *dropEnv {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(42,1,'appsite00042','App','UTC',30,'app'),(43,1,'appsite00043','App 2','UTC',30,'app'),(44,1,'websit000044','Web','UTC',30,'web')`); err != nil {
		t.Fatal(err)
	}
	e := newStubEnv(t, sites.DSNKey{PublicKey: fdKey, AllowedOrigins: []string{"https://app.example.test"}})
	e.reg.sites[44] = sites.Site{ID: 44, Kind: sites.KindWeb, TZ: time.UTC}
	recorder := dropstats.New(pool, dropstats.Options{MaxSites: 10})
	e.intake = appingest.NewIntake(appingest.Config{DropStats: recorder})
	e.h.intake = e.intake
	return &dropEnv{env: e, pool: pool, recorder: recorder}
}

// rows flushes the counters and returns every stored row as "site/reason".
func (e *dropEnv) rows(t *testing.T) map[string]int {
	t.Helper()
	if err := e.recorder.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	result, err := e.pool.Query(t.Context(), `select site_id,reason,count from site_drop_daily`)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	got := map[string]int{}
	for result.Next() {
		var site, count int
		var reason string
		if err := result.Scan(&site, &reason, &count); err != nil {
			t.Fatal(err)
		}
		got[fmt.Sprintf("%d/%s", site, reason)] = count
	}
	if err := result.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRefusedAndFilteredRequestsReachDropStats(t *testing.T) {
	e := newDropEnv(t)
	const unknownKey = "ffffffffffffffffffffffffffffffff"
	item := func(kind, payload string) string { return "{}\n{\"type\":\"" + kind + "\"}\n" + payload + "\n" }
	checkIn := item("check_in", `{"check_in_id":"0f1e2d3c4b5a49788796a5b4c3d2e1f0","monitor_slug":"a","status":"ok"}`)
	cases := []struct {
		name     string
		path     string
		query    string
		body     string
		headers  map[string]string
		code     int
		want     map[string]int
		checkIns CheckInQueue
	}{
		{name: "crawler filter", query: fdQuery, body: eventEnvelope(strings.Repeat("1", 32)), headers: map[string]string{"User-Agent": "Googlebot/2.1"},
			code: 200, want: map[string]int{"42/app_filtered": 1}},
		{name: "unknown or revoked key", query: "?sentry_key=" + unknownKey, body: simpleEnvelope, code: 401, want: map[string]int{"42/app_key_refused": 1}},
		{name: "no key", body: simpleEnvelope, code: 401, want: map[string]int{"42/app_key_refused": 1}},
		{name: "key of another project", path: "/api/43/envelope/", query: fdQuery, body: simpleEnvelope, code: 401, want: map[string]int{"43/app_key_refused": 1}},
		{name: "minidump key", path: "/api/42/minidump/", query: "?sentry_key=" + unknownKey, code: 401, want: map[string]int{"42/app_key_refused": 1}},
		{name: "old protocol is not a key problem", query: "?sentry_version=99&sentry_key=" + fdKey, body: simpleEnvelope, code: 400, want: map[string]int{}},
		{name: "minidump with an old protocol", path: "/api/42/minidump/", query: "?sentry_version=99&sentry_key=" + fdKey, code: 400, want: map[string]int{}},
		{name: "website id", path: "/api/44/envelope/", query: fdQuery, body: simpleEnvelope, code: 401, want: map[string]int{}},
		{name: "minidump for a website id", path: "/api/44/minidump/", query: fdQuery, code: 401, want: map[string]int{}},
		{name: "unknown project", path: "/api/999/envelope/", query: fdQuery, body: simpleEnvelope, code: 401, want: map[string]int{}},
		{name: "origin", query: fdQuery, body: simpleEnvelope, headers: map[string]string{"Origin": "https://other.example.test"},
			code: 403, want: map[string]int{"42/app_origin_refused": 1}},
		{name: "check-in name", query: fdQuery, body: strings.Replace(checkIn, `"a"`, `"a b"`, 1), code: 200, want: map[string]int{"42/app_checkin_invalid": 1}},
		{name: "check-in queue full", query: fdQuery, body: checkIn, code: 200, want: map[string]int{"42/app_rate_limited": 1}, checkIns: refusingCheckIns{}},
		{name: "accepted", query: fdQuery, body: eventEnvelope(strings.Repeat("2", 32)), code: 200, want: map[string]int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := e.pool.Exec(t.Context(), `delete from site_drop_daily`); err != nil {
				t.Fatal(err)
			}
			e.h.WithCheckIns(c.checkIns)
			if c.path == "" {
				c.path = fdPath
			}
			if w := e.do(post(c.path, c.query, c.body, c.headers)); w.Code != c.code {
				t.Fatalf("status %d, want %d: %s", w.Code, c.code, w.Body)
			}
			if got := e.rows(t); !maps.Equal(got, c.want) {
				t.Errorf("drops = %v, want %v", got, c.want)
			}
		})
	}
}

// A flood of refused requests must stay one counter per project and reason, and
// one for invented projects must leave nothing at all.
func TestRefusedFloodIsAggregatedAndBounded(t *testing.T) {
	e := newDropEnv(t)
	for i := range 3000 {
		query := fmt.Sprintf("?sentry_key=%032x", i+1)
		e.do(post(fdPath, query, "", nil))
		e.do(post(fmt.Sprintf("/api/%d/envelope/", 1000+i), query, "", nil))
	}
	if got := e.recorder.TrackedSites(); got != 1 {
		t.Errorf("counters for %d projects, want 1", got)
	}
	if got, want := e.rows(t), map[string]int{"42/app_key_refused": 3000}; !maps.Equal(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
}

func TestPerIPLimitReachesDropStats(t *testing.T) {
	e := newDropEnv(t)
	e.h.WithIPLimit(600) // burst 120
	for range 125 {
		e.do(fromIP(post(fdPath, fdQuery, "{}\n", nil), "198.51.100.1"))
	}
	for _, path := range []string{"/api/42/minidump/", "/api/999/envelope/"} {
		if w := e.do(fromIP(post(path, fdQuery, "", nil), "198.51.100.1")); w.Code != http.StatusTooManyRequests {
			t.Fatalf("%s = %d", path, w.Code)
		}
	}
	if got, want := e.rows(t), map[string]int{"42/app_rate_limited_ip": 6}; !maps.Equal(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
}
