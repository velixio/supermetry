package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appingest"
	"supermetry/internal/appmonitors"
	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/sentryingest"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

const intakeTestKey = "0123456789abcdef0123456789abcdef"

type oneAppRegistry struct{ site sites.Site }

func (r oneAppRegistry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (r oneAppRegistry) Site(id int32) (sites.Site, bool)     { return r.site, id == r.site.ID }
func (r oneAppRegistry) All() []sites.Site                    { return []sites.Site{r.site} }
func (r oneAppRegistry) ByDSNKey(key string) (sites.Site, sites.DSNKey, bool) {
	return r.site, r.site.App.DSNKeys[0], key == intakeTestKey
}

// intakeConfig loads the server settings with the given project limit ("" = default).
func intakeConfig(t *testing.T, limit string) config.Config {
	t.Helper()
	cfg, err := config.Load(func(name string) string {
		return map[string]string{
			"SUPERMETRY_DATABASE_URL":      "postgres://localhost/unused",
			"SUPERMETRY_BASE_URL":          "https://stats.example.com",
			"SUPERMETRY_SECRET_KEY":        intakeTestKey + intakeTestKey,
			"SUPERMETRY_APP_SPIKE_PER_MIN": limit,
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// One DSN key can use the whole project limit for errors, and no more than it. 800 events in two requests is the case that used to store 600.
func TestOneDSNKeyCanUseTheProjectLimitButNotExceedIt(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	site := sites.Site{ID: 42, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{
		DSNKeys: []sites.DSNKey{{PublicKey: intakeTestKey}}, MaxReportAgeDays: 7, HashSecret: []byte(intakeTestKey),
	}}
	for _, tc := range []struct {
		name             string
		limit            string
		requests, events int
		codes            string
		stored           int
	}{
		{"raised limit", "5000", 2, 400, "[200 200]", 800},
		{"raised limit reached", "1000", 3, 400, "[200 200 429]", 800},
		{"default limit", "", 2, 400, "[200 429]", 400},
		{"default limit used up", "", 3, 300, "[200 200 429]", 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := intakeConfig(t, tc.limit)
			intake := appingest.NewIntake(appIntakeConfig(cfg, nil))
			h := sentryingest.NewHandler(oneAppRegistry{site}, intake, nil, nil, nil, func() time.Time { return now }).
				WithSpikeLimit(cfg.AppSpikePerMin)
			codes := []int{}
			for i := range tc.requests {
				var body strings.Builder
				body.WriteString("{}\n")
				for j := range tc.events {
					fmt.Fprintf(&body, "{\"type\":\"event\"}\n{\"event_id\":\"%032d\",\"message\":\"m\"}\n", i*tc.events+j+1)
				}
				r := httptest.NewRequest(http.MethodPost, "/api/42/envelope/?sentry_key="+intakeTestKey, strings.NewReader(body.String()))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				codes = append(codes, w.Code)
			}
			if fmt.Sprint(codes) != tc.codes || len(intake.Queue()) != tc.stored {
				t.Fatalf("codes = %v, queued = %d; want %s and %d", codes, len(intake.Queue()), tc.codes, tc.stored)
			}
		})
	}
}

// The key limit rises with the project limit but never falls below the default:
// session updates share it, and a lowered project limit must not drop them.
func TestKeyBudgetFollowsARaisedProjectLimit(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	site := sites.Site{ID: 42, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{MaxReportAgeDays: 7}}
	for limit, want := range map[string]int{"100": 600, "": 600, "5000": 5000} {
		intake := appingest.NewIntake(appIntakeConfig(intakeConfig(t, limit), nil))
		accepted := 0
		for range want + 50 {
			if intake.TakeBudget(site, "key", now).Reason == "" {
				accepted++
			}
		}
		if accepted != want {
			t.Errorf("limit %q: one key got %d, want %d", limit, accepted, want)
		}
	}
}

// A check-in the store refuses must reach the project's drop statistics.
func TestRefusedCheckInIsCountedForItsProject(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(42,1,'appsite00042','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	site := sites.Site{ID: 42, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{}}
	drops := dropstats.New(pool, dropstats.Options{MaxSites: 10})
	intake := appingest.NewIntake(appIntakeConfig(intakeConfig(t, ""), drops))
	store := appmonitors.NewStore(pool, func() time.Time { return now })
	w := newCheckInWriter(store, oneAppRegistry{site}, intake, nil)
	w.Enqueue(appmonitors.CheckIn{SiteID: 42, Slug: "nightly", Environment: "production",
		ID: "0f1e2d3c-4b5a-4978-8796-a5b4c3d2e1f0", Status: appmonitors.StatusOK, At: now})
	w.Close()
	if err := drops.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := drops.Read(ctx, []dropstats.SiteDay{{SiteID: 42, Today: now}})
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[0].Today[dropstats.AppCheckInNoSchedule]; got != 1 {
		t.Errorf("check-ins without a schedule = %d, want 1", got)
	}
}

// appProjectDatabase makes a database with one app project, 42, and returns the
// address the server can reach it at.
func appProjectDatabase(t *testing.T) (*pgxpool.Pool, *url.URL) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	keyHash := sha256.Sum256([]byte(intakeTestKey))
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
select 42,id,'appsite00042','App','UTC',30,'app' from orgs where slug='org'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_ingest_keys(site_id,prefix,hash,kind,public_key) values(42,$1,$2,'dsn',$3)`,
		intakeTestKey[:8], keyHash[:], intakeTestKey); err != nil {
		t.Fatal(err)
	}
	var database, schema string
	if err := pool.QueryRow(ctx, `select current_database(), current_schema()`).Scan(&database, &schema); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(os.Getenv("SUPERMETRY_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	dsn.Path = "/" + database
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	return pool, dsn
}

// The running server must use the raised project limit for a single key and
// count refused check-ins, so this goes through serve itself.
func TestServeWiresTheAppIntake(t *testing.T) {
	ctx := t.Context()
	pool, dsn := appProjectDatabase(t)

	cfg := intakeConfig(t, "5000")
	cfg.DatabaseURL, cfg.DataDir = dsn.String(), t.TempDir()
	address := make(chan string, 1)
	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- serve(serveCtx, cfg, withListen(func(string, string) (net.Listener, error) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err == nil {
				address <- listener.Addr().String()
			}
			return listener, err
		}))
	}()
	var target string
	select {
	case host := <-address:
		target = "http://" + host + "/api/42/envelope/?sentry_key=" + intakeTestKey
	case err := <-served:
		t.Fatalf("serve stopped early: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("serve did not listen within a minute")
	}
	send := func(body string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("User-Agent", "sentry.go/0.30.0") // Go's default counts as a crawler
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("status %d", response.StatusCode)
		}
	}
	const events = 800
	for start := 0; start < events; start += 400 {
		var body strings.Builder
		body.WriteString("{}\n")
		for i := range 400 {
			fmt.Fprintf(&body, "{\"type\":\"event\"}\n{\"event_id\":\"%032d\",\"message\":\"m\"}\n", start+i+1)
		}
		send(body.String())
	}
	send("{}\n{\"type\":\"check_in\"}\n" + `{"check_in_id":"0f1e2d3c4b5a49788796a5b4c3d2e1f0","monitor_slug":"nightly","status":"ok"}` + "\n")

	stop() // the shutdown drains every queue and flushes the counters
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	var stored, refused int
	if err := pool.QueryRow(ctx, `select (select count(*) from app_events where site_id=42),
(select coalesce(sum(count),0) from site_drop_daily where site_id=42 and reason='app_checkin_no_schedule')`).Scan(&stored, &refused); err != nil {
		t.Fatal(err)
	}
	if stored != events {
		t.Errorf("stored %d of %d events", stored, events)
	}
	if refused != 1 {
		t.Errorf("counted %d refused check-ins, want 1", refused)
	}
}
