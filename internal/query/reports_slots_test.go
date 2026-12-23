package query

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/oapi-codegen/runtime/types"
	"golang.org/x/sync/errgroup"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type oneSiteRegistry struct{ site sites.Site }

func (r oneSiteRegistry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (r oneSiteRegistry) Site(id int32) (sites.Site, bool) {
	return r.site, id == r.site.ID
}
func (r oneSiteRegistry) All() []sites.Site { return []sites.Site{r.site} }

// slotReports is one call of every report that reads the database.
func slotReports(engine *Engine) map[string]func(context.Context) error {
	from, to := dateForTest("2026-10-07"), dateForTest("2026-10-08")
	dates := api.DateRange{From: types.Date{Time: from}, To: types.Date{Time: to}}
	long := api.DateRange{From: types.Date{Time: dateForTest("2026-09-01")}, To: types.Date{Time: to}}
	path, compare := "/", api.PreviousPeriod
	step := api.FunnelStep{Type: api.Page, Match: "prefix", Value: path}
	def := definition("all", 7, condEvent("signup", 1))
	revenue := RevenueReportRequest{From: from, To: to, Dimension: RevenueBySource, Attribution: RevenueAttributionEvent}
	return map[string]func(context.Context) error{
		"query": func(ctx context.Context) error {
			dimensions := []string{"page"}
			_, err := engine.Query(ctx, api.QueryRequest{SiteId: 1, DateRange: &long, Metrics: []api.Metric{api.Visitors}, Dimensions: &dimensions, Compare: &compare})
			return err
		},
		"funnel": func(ctx context.Context) error {
			_, err := engine.Funnel(ctx, api.FunnelRequest{SiteId: 1, DateRange: long, Steps: []api.FunnelStep{step, step}})
			return err
		},
		"journey": func(ctx context.Context) error {
			_, err := engine.Journey(ctx, api.JourneyRequest{SiteId: 1, DateRange: dates, Steps: 3, Limit: 5})
			return err
		},
		"retention": func(ctx context.Context) error {
			_, err := engine.Retention(ctx, api.RetentionRequest{SiteId: 1, DateRange: dates, Interval: api.RetentionDay})
			return err
		},
		"vitals": func(ctx context.Context) error {
			_, err := engine.Vitals(ctx, api.VitalsRequest{SiteId: 1, DateRange: dates})
			return err
		},
		"events": func(ctx context.Context) error {
			_, err := engine.Events(ctx, api.EventExploreRequest{SiteID: 1, From: from, To: to, Limit: 10})
			return err
		},
		"properties": func(ctx context.Context) error {
			_, err := engine.Properties(ctx, api.PropertyExploreRequest{SiteID: 1, From: from, To: to, Event: "signup"})
			return err
		},
		"property values": func(ctx context.Context) error {
			_, err := engine.PropertyValues(ctx, api.PropertyValueExploreRequest{SiteID: 1, From: from, To: to, Event: "signup", Key: "plan"})
			return err
		},
		"suggestions": func(ctx context.Context) error {
			_, err := engine.Suggestions(ctx, api.SuggestionExploreRequest{SiteID: 1, From: from, To: to, Dimension: "page", Query: "a"})
			return err
		},
		"sessions": func(ctx context.Context) error {
			_, err := engine.Sessions(ctx, 1, api.ListSessionsParams{From: dates.From, To: dates.To}, nil)
			return err
		},
		"session": func(ctx context.Context) error {
			_, err := engine.Session(ctx, 1, 42)
			if errors.Is(err, api.ErrSessionNotFound) {
				return nil
			}
			return err
		},
		"cohort": func(ctx context.Context) error {
			_, err := engine.EvaluateCohort(ctx, 1, 0, &def, 5, true)
			return err
		},
		"power users": func(ctx context.Context) error {
			_, err := engine.PowerUsers(ctx, 1, from, to, "sessions", 1, 10)
			return err
		},
		"revenue": func(ctx context.Context) error {
			_, err := engine.RevenueReport(ctx, 1, revenue)
			return err
		},
		"revenue customers": func(ctx context.Context) error {
			_, err := engine.RevenueCustomers(ctx, 1, from, to, "", 10)
			return err
		},
	}
}

func slotEngine(t *testing.T, conns int32) (*pgxpool.Pool, *Engine) {
	t.Helper()
	base, _ := testpg.New(t)
	config := base.Config()
	config.MaxConns = conns
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	engine := NewEngine(pool, nil, oneSiteRegistry{site: sites.Site{ID: 1, TZ: time.UTC, Retention: db.RetForever, ProfilesEnabled: true}})
	engine.SetTrackingMode(privacy.Identified)
	engine.SetClock(func() time.Time { return now })
	return pool, engine
}

// Every report shares the places, so that half of the pool stays free.
func TestReportsWaitForAPlace(t *testing.T) {
	pool, engine := slotEngine(t, 4)
	places := querylimit.NewPlaces(4) // 2 places
	engine.SetLimiter(places.Website(0))
	var done []func()
	for _, caller := range []string{"a", "b"} {
		_, end, err := places.App(time.Minute).Begin(querylimit.WithCaller(context.Background(), caller), pool)
		if err != nil {
			t.Fatal(err)
		}
		done = append(done, end)
	}
	for name, call := range slotReports(engine) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		err := call(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s with all places taken: error = %v, want context deadline exceeded", name, err)
		}
	}
	for _, end := range done {
		end()
	}
	for name, call := range slotReports(engine) {
		if err := call(context.Background()); err != nil {
			t.Errorf("%s with free places: %v", name, err)
		}
	}
	if n := pool.Stat().AcquiredConns(); n != 0 {
		t.Errorf("%d connections still in use", n)
	}
}

// With a small pool there is one place. Reports that need several reads, and
// many reports at once, must still all finish.
func TestReportsFinishOnSmallPools(t *testing.T) {
	for _, conns := range []int32{2, 3, 4} {
		pool, engine := slotEngine(t, conns)
		engine.SetCache(NewCache(0))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		group, groupCtx := errgroup.WithContext(ctx)
		for range 4 {
			for name, call := range slotReports(engine) {
				group.Go(func() error {
					if err := call(groupCtx); err != nil {
						return fmt.Errorf("%s: %w", name, err)
					}
					return nil
				})
			}
		}
		stop := make(chan struct{})
		most := make(chan int32, 1)
		go func() {
			var high int32
			for {
				select {
				case <-stop:
					most <- high
					return
				case <-time.After(time.Millisecond):
					high = max(high, pool.Stat().AcquiredConns())
				}
			}
		}()
		if err := group.Wait(); err != nil {
			t.Errorf("pool of %d: %v", conns, err)
		}
		cancel()
		close(stop)
		t.Logf("pool of %d: at most %d connections in use", conns, <-most)
	}
}

// Three people open a page of 15 reports at the same time, on the smallest
// default pool and with the default limits: nobody may be refused.
func TestThreePagesAtOnceAreNotRefused(t *testing.T) {
	pool, engine := slotEngine(t, 4)
	engine.SetCache(NewCache(0))
	engine.SetLimiter(querylimit.NewPlaces(4).Website(10 * time.Second).Within(time.Minute))
	reports := slotReports(engine)
	if len(reports) < 15 {
		t.Fatalf("%d reports, want a page of 15", len(reports))
	}
	var group errgroup.Group
	for range 3 {
		for name, call := range reports {
			group.Go(func() error {
				var err error
				querylimit.PerRequest(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					// Every read of the page takes a moment, as on a site with many events.
					err = engine.Read(r.Context(), func(tx pgx.Tx) error {
						_, err := tx.Exec(r.Context(), "select pg_sleep(0.1)")
						return err
					})
					err = errors.Join(err, call(r.Context()))
				}), time.Minute).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
				if err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				return nil
			})
		}
	}
	if err := group.Wait(); err != nil {
		t.Error(err)
	}
	if n := pool.Stat().AcquiredConns(); n != 0 {
		t.Errorf("%d connections still in use", n)
	}
}

// PostgreSQL ends every report that takes too long, also the revenue reports.
func TestReportsHaveATimeLimit(t *testing.T) {
	pool, engine := slotEngine(t, 4)
	engine.SetCache(NewCache(0))
	before := queryTimeout
	queryTimeout = 50 * time.Millisecond
	t.Cleanup(func() { queryTimeout = before })
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `lock table events, sessions, sessions_closed, custom_closed, profiles in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	for name, call := range slotReports(engine) {
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := call(callCtx)
		if !querylimit.IsTimeout(err) || callCtx.Err() != nil {
			t.Errorf("%s behind a lock: %v, want the time limit", name, err)
		}
		cancel()
	}
}

type countReads struct{ n atomic.Int32 }

func (c *countReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "begin" {
		c.n.Add(1)
	}
	return ctx
}

func (*countReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func funnelOf(steps int) api.FunnelRequest {
	request := api.FunnelRequest{SiteId: 1, DateRange: api.DateRange{From: types.Date{Time: dateForTest("2026-10-08")}, To: types.Date{Time: dateForTest("2026-10-08")}}}
	for i := range steps {
		request.Steps = append(request.Steps, api.FunnelStep{Type: api.Page, Match: "exact", Value: fmt.Sprintf("/%d", i)})
	}
	return request
}

// Each read waits for a place, so a funnel looks up all its steps in one.
func TestFunnelWaitsOnceForItsSteps(t *testing.T) {
	base, _ := testpg.New(t)
	config := base.Config()
	reads := &countReads{}
	config.ConnConfig.Tracer = reads
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	engine := NewEngine(pool, nil, oneSiteRegistry{site: sites.Site{ID: 1, TZ: time.UTC, Retention: db.RetForever}})
	engine.SetTrackingMode(privacy.Identified)
	count := func(steps int) int32 {
		reads.n.Store(0)
		if _, err := engine.Funnel(context.Background(), funnelOf(steps)); err != nil {
			t.Fatal(err)
		}
		return reads.n.Load()
	}
	count(2) // the first call of a process also reads the time zones
	if two, eight := count(2), count(8); two == 0 || two != eight {
		t.Errorf("a funnel of 2 steps takes %d reads, one of 8 steps %d", two, eight)
	}
}

// No read of a funnel holds a place while it waits for another one: many funnels
// finish on a pool with a single connection.
func TestFunnelsAtOnceFinishOnOneConnection(t *testing.T) {
	pool, engine := slotEngine(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request := funnelOf(5)
	request.DateRange.From = types.Date{Time: dateForTest("2026-09-01")} // eight reads at once
	group, groupCtx := errgroup.WithContext(ctx)
	for range 20 {
		group.Go(func() error {
			_, err := engine.Funnel(groupCtx, request)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		t.Error(err)
	}
	if n := pool.Stat().AcquiredConns(); n != 0 {
		t.Errorf("%d connections still in use", n)
	}
}
