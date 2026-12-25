package sentryingest

import (
	"bytes"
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
	"supermetry/internal/spans"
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
	e := newStubEnv(t, sites.DSNKey{PublicKey: fdKey, AllowedOrigins: []string{"https://app.example.test"}})
	e.reg.sites[44] = sites.Site{ID: 44, Kind: sites.KindWeb, TZ: time.UTC}
	return withDropStats(e, dropPool(t))
}

func dropPool(t *testing.T) *pgxpool.Pool {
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
	return pool
}

func withDropStats(e *env, pool *pgxpool.Pool) *dropEnv {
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

// Requests refused with 503 or 413 count once for the project, and only when
// its key was read before.
func TestBusyAndTooLargeRequestsReachDropStats(t *testing.T) {
	busy, large := map[string]int{"42/app_request_busy": 1}, map[string]int{"42/app_request_too_large": 1}
	none := map[string]int{}
	fill := func(slots chan struct{}) func(*testing.T, *dropEnv) {
		return func(t *testing.T, _ *dropEnv) {
			for range cap(slots) {
				slots <- struct{}{}
			}
			t.Cleanup(func() {
				for range cap(slots) {
					<-slots
				}
			})
		}
	}
	budget := func(limit int64) func(*testing.T, *dropEnv) {
		return func(_ *testing.T, e *dropEnv) { e.h.bodyMem = newBodyBudget(limit) }
	}
	fullLogs := func(_ *testing.T, e *dropEnv) { e.h.WithLogs(&logSink{full: true}, nil) }
	fullSpans := func(_ *testing.T, e *dropEnv) { e.h.WithSpans(&spanSink{full: true}, spans.NewBudget(1000)) }
	fullEvents := func(t *testing.T, e *dropEnv) {
		e.intake = appingest.NewIntake(appingest.Config{QueueSize: 1, DropStats: e.recorder})
		e.h.intake = e.intake
		if w := e.do(post(fdPath, fdQuery, eventEnvelope(strings.Repeat("9", 32)), nil)); w.Code != http.StatusOK {
			t.Fatalf("first event = %d", w.Code)
		}
	}
	keyed := func(body []byte) func(*testing.T) *http.Request {
		return func(*testing.T) *http.Request { return encodedPost(fdPath, fdQuery, "", bytes.NewReader(body)) }
	}
	keyless := func(body []byte) func(*testing.T) *http.Request {
		return func(*testing.T) *http.Request { return encodedPost(fdPath, "", "", bytes.NewReader(body)) }
	}
	dump := func(url string, size int) func(*testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			data := make([]byte, size)
			copy(data, "MDMP")
			body, ct := multipartBody(t, formPart{minidumpFileField, "x.dmp", data})
			return dumpRequest(t, url, body, ct, true)
		}
	}
	transaction := itemEnv(txEventID, txItem(txPayload("", txSpan("1111111111111111", txRoot, "db.query", "select 1", 0, 0.01))))
	id := strings.Repeat("1", 32)
	const withKey = `{"dsn":"https://` + fdKey + `@h/42"}`
	oversized := make([]byte, MaxEnvelopeBytes)
	cases := []struct {
		name    string
		prepare func(*testing.T, *dropEnv)
		request func(*testing.T) *http.Request
		code    int
		want    map[string]int
	}{
		{"slots", func(t *testing.T, e *dropEnv) { fill(e.h.inflight)(t, e) }, keyed([]byte(simpleEnvelope)), 503, busy},
		{"slots before the key is read", func(t *testing.T, e *dropEnv) { fill(e.h.keyless)(t, e) }, keyless([]byte(simpleEnvelope)), 503, none},
		{"memory", budget(1), keyed([]byte(simpleEnvelope)), 503, busy},
		{"memory before the key is read", budget(1), keyless([]byte(withKey + "\n")), 503, none},
		{"memory after the key is read", budget(3 << 20), keyless(largeEnvelope(withKey, make([]byte, 4<<20))), 503, busy},
		{"too large", nil, keyed(largeEnvelope("{}", oversized)), 413, large},
		{"too large with the key in the envelope", nil, func(t *testing.T) *http.Request {
			return encodedPost(fdPath, "", "gzip", bytes.NewReader(encode(t, "gzip", largeEnvelope(withKey, oversized))))
		}, 413, large},
		{"header line too long before the key is read", nil, keyless(bytes.Repeat([]byte("a"), firstBuffer+1)), 413, none},
		{"malformed", nil, keyed([]byte("x")), 400, none},
		{"log queue", fullLogs, keyed([]byte(jsLogEnvelope(t))), 503, busy},
		{"span queue", fullSpans, keyed([]byte(transaction)), 503, busy},
		{"check-in and span queue count the check-in only", func(t *testing.T, e *dropEnv) {
			fullSpans(t, e)
			e.h.WithCheckIns(refusingCheckIns{})
		}, keyed([]byte(itemEnv(txEventID, [2]string{`{"type":"check_in"}`, `{"check_in_id":"0f1e2d3c4b5a49788796a5b4c3d2e1f0","monitor_slug":"a","status":"ok"}`},
			txItem(txPayload("", txSpan("1111111111111111", txRoot, "db.query", "select 1", 0, 0.01)))))), 503, map[string]int{"42/app_rate_limited": 1}},
		{"event queue counts the event only", fullEvents, keyed([]byte(eventEnvelope(id))), 503, map[string]int{"42/app_rate_limited": 1}},
		{"minidump slots", fill(minidumpSlots), dump(dumpURL, 100), 503, busy},
		{"minidump memory", budget(1), dump(dumpURL, 100), 503, busy},
		{"minidump too large", nil, dump(dumpURL, MaxMinidump+1), 413, large},
		{"minidump with a wrong key", fill(minidumpSlots), dump("/api/42/minidump/?sentry_key="+strings.Repeat("f", 32), 100), 401, map[string]int{"42/app_key_refused": 1}},
	}
	e := newDropEnv(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := e.pool.Exec(t.Context(), `delete from site_drop_daily`); err != nil {
				t.Fatal(err)
			}
			intake, budget := e.intake, e.h.bodyMem
			defer func() { e.intake, e.h.intake, e.h.bodyMem = intake, intake, budget }()
			if c.prepare != nil {
				c.prepare(t, e)
			}
			if w := e.do(c.request(t)); w.Code != c.code {
				t.Fatalf("status %d, want %d: %s", w.Code, c.code, w.Body)
			}
			if got := e.rows(t); !maps.Equal(got, c.want) {
				t.Errorf("drops = %v, want %v", got, c.want)
			}
		})
	}
}
