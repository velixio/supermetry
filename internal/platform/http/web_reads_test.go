package platformhttp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/imports"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/visitdays"
)

type limitedReads struct {
	pool    *pgxpool.Pool
	limit   *querylimit.Limiter
	timeout time.Duration
}

func (r limitedReads) Read(ctx context.Context, fn func(pgx.Tx) error) error {
	return r.limit.Run(ctx, r.pool, r.timeout, fn)
}

func (r limitedReads) AvailableFrom(ctx context.Context, site sites.Site) (available time.Time, err error) {
	err = r.Read(ctx, func(tx pgx.Tx) error {
		available, err = visitdays.From(ctx, tx, site.ID, time.Time{}, time.Now())
		return err
	})
	return available, err
}

// webHandler serves the private API from pool.
func (f linkFixture) webHandler(pool *pgxpool.Pool, reads limitedReads) http.Handler {
	data := &store.Store{Pool: pool}
	overview := sitesvc.NewOverview(data, session.NewMemory(1, nil))
	overview.SetReader(reads)
	return platformhttp.New(platformhttp.Deps{
		Authenticator: f.authenticator, Sites: f.registry, Store: data, TrackingMode: privacy.Identified,
		BaseURL: "https://sm.example.test", Now: func() time.Time { return f.now },
		Imports: imports.NewStore(pool), Query: failingQuery{}, Overview: overview, WebReads: reads,
	})
}

// webReads are the larger reads of the platform routes; each names a table that
// only its limited part reads.
func (f linkFixture) webReads(t *testing.T) map[string]string {
	t.Helper()
	ctx := context.Background()
	var profile int64
	if err := f.pool.QueryRow(ctx, `insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values ($1,'customer-1',$2,$2) returning id`, f.siteID, f.now).Scan(&profile); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into memberships(org_id,user_id,role) select org_id,$2,'owner' from sites where id=$1`, f.siteID, f.userID); err != nil {
		t.Fatal(err)
	}
	site := fmt.Sprintf("/api/private/sites/%d", f.siteID)
	return map[string]string{
		site + "/profiles": "events",
		fmt.Sprintf("/api/private/profiles/%d", profile):        "events",
		site + "/replays?from=2026-10-01&to=2026-10-12":         "replay_sessions",
		site + "/imports/compare?from=2026-10-01&to=2026-10-12": "imported_day",
		"/api/private/sites/overview":                           "sessions",
		"/api/private/sites/overview?period=7d":                 "rollup_day",
		"/api/private/sites/overview?period=30d":                "app_events",
	}
}

func TestLargerWebsiteReadsNeedAPlace(t *testing.T) {
	f := newLinkFixture(t)
	places := querylimit.NewPlaces(1) // one place
	reads := limitedReads{f.pool, places.Website(0).Within(time.Second), time.Second}
	f.handler = f.webHandler(f.pool, reads)
	routes := f.webReads(t)
	ctx := context.Background()
	_, done, err := places.App(time.Minute).Begin(ctx, f.pool)
	if err != nil {
		t.Fatal(err)
	}
	for path := range routes {
		wantQueryLimit(t, path, f.request(t, "owner", http.MethodGet, path, ""), "too many other queries")
	}
	// Small lookups and refusals do not wait.
	for path, status := range map[string]int{fmt.Sprintf("/api/private/sites/%d", f.siteID): 200, "/api/private/profiles/999999": 404} {
		if res := f.request(t, "owner", http.MethodGet, path, ""); res.Code != status {
			t.Errorf("GET %s = %d %s", path, res.Code, res.Body)
		}
	}
	done()

	reads.timeout = 50 * time.Millisecond
	f.handler = f.webHandler(f.pool, reads)
	for path, table := range routes {
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `lock table `+table+` in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		wantQueryLimit(t, path+" behind a lock", f.request(t, "owner", http.MethodGet, path, ""), "execution time limit")
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for path := range routes {
		if res := f.request(t, "owner", http.MethodGet, path, ""); res.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, res.Code, res.Body)
		}
	}
}

type datedReads struct {
	limitedReads
	from time.Time
	err  error
}

func (r datedReads) AvailableFrom(context.Context, sites.Site) (time.Time, error) {
	return r.from, r.err
}

// The day is for profiles that can have more than is counted, and the page does without it.
func TestProfilesSayFromWhenTheirNumbersAreComplete(t *testing.T) {
	f := newLinkFixture(t)
	f.webReads(t) // customer-1
	var profile int64
	if err := f.pool.QueryRow(context.Background(), `update profiles set first_seen_at='2026-10-03 05:00+00' returning id`).Scan(&profile); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `update sites set timezone='America/New_York' where id=$1`, f.siteID); err != nil {
		t.Fatal(err)
	}
	list := fmt.Sprintf("/api/private/sites/%d/profiles", f.siteID)
	for name, c := range map[string]struct {
		from, seen string
		err        error
		want       bool
	}{
		"seen before":             {from: "2026-10-03", seen: "2026-10-03 03:59+00", want: true}, // 2 October in New York
		"seen on the day":         {from: "2026-10-03", seen: "2026-10-03 04:00+00"},
		"seen later":              {from: "2026-10-03", seen: "2026-10-08 04:00+00"},
		"nothing is missing":      {seen: "2026-10-01 04:00+00"},
		"the day cannot be found": {err: errors.New("no connection"), seen: "2026-10-01 04:00+00"},
	} {
		if _, err := f.pool.Exec(context.Background(), `update profiles set first_seen_at=$1::text::timestamptz`, c.seen); err != nil {
			t.Fatal(err)
		}
		reads := datedReads{limitedReads: limitedReads{f.pool, nil, time.Minute}, err: c.err}
		if c.from != "" {
			reads.from, _ = time.Parse(time.DateOnly, c.from)
		}
		data := &store.Store{Pool: f.pool}
		registry := sitesvc.NewRegistry(data, 0)
		t.Cleanup(registry.Close)
		f.handler = platformhttp.New(platformhttp.Deps{
			Authenticator: f.authenticator, Sites: registry, Store: data, TrackingMode: privacy.Identified,
			BaseURL: "https://sm.example.test", Now: func() time.Time { return f.now }, WebReads: reads,
		})
		for _, path := range []string{list, fmt.Sprintf("/api/private/profiles/%d", profile)} {
			response := f.request(t, "owner", http.MethodGet, path, "")
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, "customer-1") {
				t.Errorf("%s: GET %s = %d %s", name, path, response.Code, body)
			}
			if got := strings.Contains(body, `"data_available_from":"`+c.from+`"`); got != c.want || got != strings.Contains(body, "data_available_from") {
				t.Errorf("%s: GET %s says %s, want a day: %v", name, path, body, c.want)
			}
		}
		if body := f.request(t, "owner", http.MethodGet, list+"?search=nobody", "").Body.String(); strings.Contains(body, "data_available_from") {
			t.Errorf("%s: an empty list says %s", name, body)
		}
	}
}

// One connection is enough for each: no read waits for a second one.
func TestLargerWebsiteReadsUseOneConnection(t *testing.T) {
	f := newLinkFixture(t)
	routes := f.webReads(t)
	config := f.pool.Config()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	f.handler = f.webHandler(pool, limitedReads{pool, querylimit.NewPlaces(1).Website(0).Within(time.Second), time.Second})
	for path := range routes {
		if res := f.request(t, "owner", http.MethodGet, path, ""); res.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, res.Code, res.Body)
		}
	}
}

// leaving ends a request when it starts its nth statement.
type leaving struct {
	statements int
	cancel     context.CancelFunc
}

func (l *leaving) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if l.statements--; l.statements == 0 {
		l.cancel()
	}
	return ctx
}

func (*leaving) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRequestsOfAClientThatLeftAreNotLogged(t *testing.T) {
	f := newLinkFixture(t)
	site := fmt.Sprintf("/api/private/sites/%d", f.siteID)
	routes := map[string]string{site: "", site + "/links": "", site + "/segments": "", site + "/shares": "", site + "/dashboards": "", "/api/private/sites": ""}
	for path := range f.webReads(t) {
		routes[path] = ""
	}
	config := f.pool.Config()
	client := &leaving{}
	config.ConnConfig.Tracer = client
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	f.handler = f.webHandler(pool, limitedReads{pool, querylimit.NewPlaces(2).Website(0), time.Second})
	log := captureLog(t)
	for path := range routes {
		for n := 1; ; n++ {
			ctx, cancel := context.WithCancel(context.Background())
			client.statements, client.cancel = n, cancel
			request := httptest.NewRequest(http.MethodGet, path, strings.NewReader("")).WithContext(ctx)
			request.Header.Set("X-Test-Actor", "owner")
			f.handler.ServeHTTP(httptest.NewRecorder(), request)
			left := ctx.Err() != nil
			cancel()
			if log.Len() != 0 {
				t.Errorf("GET %s, left at statement %d: %s", path, n, log)
				log.Reset()
			}
			if !left {
				if n == 1 {
					t.Errorf("GET %s runs no statement", path)
				}
				break
			}
		}
	}
}
