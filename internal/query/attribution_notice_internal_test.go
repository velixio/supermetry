package query

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/querylimit"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestAttributionNoticeNeverFailsTheReport(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	date := func(value string) time.Time {
		parsed, err := time.Parse(time.DateOnly, value)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	if err := db.EnsurePartitions(ctx, pool, date("2026-07-01"), date("2026-10-31")); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(pool, nil, nil)
	req := Normalized{SiteID: 1, EventAttribution: true, Metrics: []api.Metric{api.TotalRevenue}, Dimensions: []string{"source"}}
	parts := []Part{
		{Route: RouteClosed, From: date("2026-07-01"), To: date("2026-10-30")},
		{Route: RouteHot, From: date("2026-10-31"), To: date("2026-10-31")},
	}
	want := func(name string, leftOut bool) (provisional bool) {
		t.Helper()
		start := time.Now()
		meta, provisional, err := engine.eventAttributionMeta(ctx, req, parts)
		if err != nil || meta == nil {
			t.Fatalf("%s: meta=%+v err=%v", name, meta, err)
		}
		coverage := api.QueryEventAttributionCoverageExact
		if leftOut {
			coverage = api.QueryEventAttributionCoverageAvailableOnly
		}
		if meta.LegacyExcluded != leftOut || meta.Coverage != coverage {
			t.Fatalf("%s: meta=%+v, want left out %v", name, meta, leftOut)
		}
		if took := time.Since(start); took > noticeTimeout+5*time.Second {
			t.Fatalf("%s: took %v", name, took)
		}
		return provisional
	}
	setLimit := func(limit time.Duration) {
		before := noticeTimeout
		noticeTimeout = limit
		t.Cleanup(func() { noticeTimeout = before })
	}
	setLimit(time.Minute) // The answers below must not come from the limit.

	want("no events", false)
	// An event in any piece of the period counts, also on its first and last day.
	for _, day := range []string{"2026-07-01", "2026-08-19", "2026-10-30"} {
		if _, err := pool.Exec(ctx, `insert into custom_closed
 (site_id,day,visitor_id,name_id,path_id,source_id,utm_source_id,utm_medium_id,medium_id,campaign_id,utm_content_id,utm_term_id,revenue_micros,revenue_currency)
 values(1,$1::date,9,99,1,10,10,11,11,12,13,14,5000000,'USD')`, day); err != nil {
			t.Fatal(err)
		}
		want("event on "+day, true)
		if _, err := pool.Exec(ctx, `delete from custom_closed`); err != nil {
			t.Fatal(err)
		}
	}
	want("events removed", false)

	// Behind the reports of others, the check waits longer than it may take.
	setLimit(time.Second)
	var held []*pgxpool.Conn
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	time.AfterFunc(2*time.Second, func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	if start := time.Now(); want("long wait for a connection", false) || time.Since(start) < noticeTimeout {
		t.Fatalf("the check did not wait, or did not finish: %v", time.Since(start))
	}

	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `lock table custom_closed in access exclusive mode`); err != nil {
		t.Fatal(err)
	}

	setLimit(400 * time.Millisecond)
	if !want("check that runs into its limit", true) {
		t.Fatal("the answer of a check that did not finish is not provisional")
	}

	// The client that goes away gets no answer, however careful.
	setLimit(time.Minute)
	gone, cancel := context.WithCancel(ctx)
	time.AfterFunc(200*time.Millisecond, cancel)
	if meta, _, err := engine.eventAttributionMeta(gone, req, parts); !errors.Is(err, context.Canceled) || meta != nil {
		t.Fatalf("cancelled request: meta=%+v err=%v", meta, err)
	}
	late, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if meta, _, err := engine.eventAttributionMeta(late, req, parts); !errors.Is(err, context.DeadlineExceeded) || meta != nil {
		t.Fatalf("request at its end: meta=%+v err=%v", meta, err)
	}
}

// failingCheck lets the check for left-out events fail for the pieces that have
// the day, and nothing else of the report.
type failingCheck struct{ day atomic.Pointer[string] }

func (f *failingCheck) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	day := f.day.Load()
	if day == nil || !strings.HasPrefix(data.SQL, "select exists(select 1 from custom_closed ") || !strings.Contains(fmt.Sprint(data.Args), *day) {
		return ctx
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func (f *failingCheck) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type oneSite struct{ site sites.Site }

func (r oneSite) ByPublicID(id string) (sites.Site, bool) { return r.site, id == r.site.PublicID }
func (r oneSite) Site(id int32) (sites.Site, bool)        { return r.site, id == r.site.ID }
func (r oneSite) All() []sites.Site                       { return []sites.Site{r.site} }

func TestNoticeOfUnfinishedCheckDoesNotStay(t *testing.T) {
	plain, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, plain); err != nil {
		t.Fatal(err)
	}
	first, last := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, plain, first, last); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Exec(ctx, `insert into day_close(site_id,day,status,version) values (1,'2026-10-06','done',1),(1,'2026-10-07','done',1)`); err != nil {
		t.Fatal(err)
	}
	failing := &failingCheck{}
	config := plain.Config()
	config.ConnConfig.Tracer = failing
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}

	compare := api.PreviousPeriod
	for _, tc := range []struct {
		name, failingDay      string
		compare               *api.QueryRequestCompare
		leftOut, leftOutThere bool
	}{
		{name: "report", failingDay: "2026-10-07", leftOut: true},
		{name: "comparison", failingDay: "2026-10-06", compare: &compare, leftOutThere: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := identifiedEngine(pool, dictionary, oneSite{sites.Site{ID: 1, PublicID: "notice", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}})
			engine.SetClock(func() time.Time { return time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC) })
			cache := NewCache(8)
			now := time.Now()
			cache.now = func() time.Time { return now }
			engine.SetCache(cache)
			read := func(step string, cached, leftOut, leftOutThere bool) {
				t.Helper()
				response, err := engine.Query(ctx, api.QueryRequest{
					SiteId: 1, Metrics: []api.Metric{api.TotalRevenue}, Dimensions: &[]string{"source"}, Compare: tc.compare,
					DateRange: &api.DateRange{From: openapi_types.Date{Time: last}, To: openapi_types.Date{Time: last}},
				})
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				if response.Meta.Cached != cached {
					t.Fatalf("%s: cached=%v, want %v", step, response.Meta.Cached, cached)
				}
				if meta := response.Meta.EventAttribution; meta == nil || meta.LegacyExcluded != leftOut {
					t.Fatalf("%s: notice=%+v, want %v", step, meta, leftOut)
				}
				if tc.compare == nil {
					return
				}
				if response.Comparison == nil || response.Comparison.EventAttribution == nil || response.Comparison.EventAttribution.LegacyExcluded != leftOutThere {
					t.Fatalf("%s: comparison=%+v, want notice %v", step, response.Comparison, leftOutThere)
				}
			}

			failing.day.Store(&tc.failingDay)
			read("check fails", false, tc.leftOut, tc.leftOutThere)
			failing.day.Store(nil)
			read("right after it", true, tc.leftOut, tc.leftOutThere)
			now = now.Add(provisionalTTL)
			read("a moment later", false, false, false)
			now = now.Add(time.Hour)
			read("an hour later", true, false, false)
		})
	}
}

// busyAtCheck calls busy when the first check for left-out events starts.
type busyAtCheck struct {
	once sync.Once
	busy func()
}

func (b *busyAtCheck) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "select exists(select 1 from custom_closed ") {
		b.once.Do(b.busy)
	}
	return ctx
}

func (b *busyAtCheck) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A finished report is answered when the check gets no more places in time.
func TestReportIsAnsweredWhenTheCheckGetsNoPlace(t *testing.T) {
	plain, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, plain); err != nil {
		t.Fatal(err)
	}
	first, last := time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, plain, first, last); err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Exec(ctx, `insert into day_close(site_id,day,status,version)
 select 1,day::date,'done',1 from generate_series('2026-10-04'::date,'2026-10-07'::date,'1 day') day`); err != nil {
		t.Fatal(err)
	}
	previous := api.PreviousPeriod
	for name, compare := range map[string]*api.QueryRequestCompare{"report": nil, "with comparison": &previous} {
		t.Run(name, func(t *testing.T) {
			places := querylimit.NewPlaces(2) // one place
			var pool *pgxpool.Pool
			taken := make(chan func(), 1)
			tracer := &busyAtCheck{busy: func() {
				// Another read is next in the queue, and keeps the place.
				go func() {
					_, done, err := places.App(time.Minute).Begin(ctx, pool)
					if err != nil {
						t.Errorf("other read: %v", err)
						done = func() {}
					}
					taken <- done
				}()
				time.Sleep(300 * time.Millisecond)
			}}
			config := plain.Config()
			config.MaxConns = 4
			config.ConnConfig.Tracer = tracer
			var err error
			if pool, err = pgxpool.NewWithConfig(ctx, config); err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			dictionary := dict.New(pool)
			if err := dictionary.Load(ctx); err != nil {
				t.Fatal(err)
			}
			engine := identifiedEngine(pool, dictionary, oneSite{sites.Site{ID: 1, PublicID: "notice", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}})
			engine.SetClock(func() time.Time { return time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC) })
			engine.SetLimiter(places.Website(0).Within(8 * time.Second)) // waits for 3 seconds
			cache := NewCache(8)
			now := time.Now()
			cache.now = func() time.Time { return now }
			engine.SetCache(cache)
			read := func(step string, leftOut bool) {
				t.Helper()
				response, err := engine.Query(ctx, api.QueryRequest{
					SiteId: 1, Metrics: []api.Metric{api.TotalRevenue}, Dimensions: &[]string{"source"}, Compare: compare,
					DateRange: &api.DateRange{From: openapi_types.Date{Time: last.AddDate(0, 0, -1)}, To: openapi_types.Date{Time: last}},
				})
				if err != nil {
					t.Errorf("%s: %v", step, err)
					return
				}
				if meta := response.Meta.EventAttribution; meta == nil || meta.LegacyExcluded != leftOut {
					t.Errorf("%s: notice=%+v, want %v", step, meta, leftOut)
				}
				if compare != nil && (response.Comparison == nil || response.Comparison.EventAttribution == nil || response.Comparison.EventAttribution.LegacyExcluded != leftOut) {
					t.Errorf("%s: comparison=%+v, want notice %v", step, response.Comparison, leftOut)
				}
			}
			read("no place for the check", true)
			select {
			case done := <-taken:
				done()
			case <-time.After(10 * time.Second):
				t.Fatal("the other read got no place")
			}
			now = now.Add(provisionalTTL)
			read("with places again", false)
		})
	}
}
