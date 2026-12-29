package query

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/dict"
	"supermetry/internal/querylimit"
)

func TestClosedPartsOfLiveRange(t *testing.T) {
	now := time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)
	engine := setupCutSite(t, "UTC", "2026-09-08", "2026-10-08", now).engine
	ctx := context.Background()
	city, err := engine.dict.IDs(ctx, dict.City, []string{"Singapore"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.pool.Exec(ctx, "update sessions_closed set city_id=$1 where site_id=1 and day='2026-10-07'", city[0]); err != nil {
		t.Fatal(err)
	}
	period := api.N30d
	req := api.QueryRequest{SiteId: 1, Period: &period, Metrics: cutMetrics}
	query := func(e *Engine, request api.QueryRequest) api.QueryResponse {
		t.Helper()
		got, err := e.Query(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, dims := range [][]string{nil, {"city", "country"}} {
		req.Dimensions = &dims
		engine.onPart = nil
		engine.SetCache(nil)
		want := query(engine, req)
		if len(dims) > 0 && len(want.Rows) == 0 {
			t.Fatalf("no rows for %v", dims)
		}
		engine.SetCache(NewCache(32))
		var mu sync.Mutex
		var closed, open [2]int // totals and breakdown
		engine.onPart = func(n Normalized, p Part) {
			mu.Lock()
			defer mu.Unlock()
			i := 0
			if len(n.Dimensions) > 0 {
				i = 1
			}
			switch p.To {
			case dateForTest("2026-10-07"):
				if !p.From.Equal(dateForTest("2026-09-09")) {
					t.Errorf("unexpected closed range: %+v", p)
				}
				closed[i]++
			case dateForTest("2026-10-08"):
				open[i]++
			}
		}
		check := func(got api.QueryResponse) {
			t.Helper()
			if got.Meta.Cached || !reflect.DeepEqual(got.Rows, want.Rows) || !reflect.DeepEqual(got.Totals, want.Totals) {
				t.Fatalf("%v: got %+v, want %+v", dims, got, want)
			}
		}
		// Start both clients with an empty cache.
		type result struct {
			response api.QueryResponse
			err      error
		}
		done := make(chan result, 2)
		start := make(chan struct{})
		for range 2 {
			go func() {
				<-start
				response, err := engine.Query(ctx, req)
				done <- result{response, err}
			}()
		}
		close(start)
		for range 2 {
			got := <-done
			if got.err != nil {
				t.Fatal(got.err)
			}
			check(got.response)
		}
		check(query(engine, req))
		if len(dims) > 0 {
			if closed != [2]int{1, 1} || open != [2]int{3, 3} {
				t.Fatalf("%v: closed reads %v, open %v", dims, closed, open)
			}
			continue
		}
		compare, until := api.PreviousPeriod, api.CompareUntilNow
		withComparison := req
		withComparison.Compare, withComparison.CompareUntil = &compare, &until
		got := query(engine, withComparison)
		check(got)
		if got.Comparison == nil || closed[0] != 1 || open[0] != 4 {
			t.Fatalf("comparison %v, closed reads %v, open %v", got.Comparison, closed, open)
		}
		engine.InvalidateSite(1)
		check(query(engine, req))
		if closed[0] != 2 {
			t.Fatalf("after invalidation: %v", closed)
		}
		if _, err := engine.pool.Exec(ctx, "update day_close set version=version+1 where site_id=1 and day='2026-10-07'"); err != nil {
			t.Fatal(err)
		}
		// Expire just the metadata, as on a close in another process.
		engine.cache.metadataMu.Lock()
		delete(engine.cache.metadata, 1)
		engine.cache.metadataMu.Unlock()
		check(query(engine, req))
		if closed[0] != 3 {
			t.Fatalf("after reclose: %v", closed)
		}
	}
}

func TestPartCacheOwnsRowsAndRejectsOldReads(t *testing.T) {
	cache := NewCache(2)
	key := numberedKey(1)
	rows := []resultRow{{dimensions: []string{"Singapore"}, sums: Sums{Visits: 4}}}
	entry := cache.partEntry(key, 1, rows)
	cache.storePart(entry, 0)
	rows[0].dimensions[0] = "changed"
	copyRows := clonePartRows(cache.lookup(key).rows)
	copyRows[0].dimensions[0] = "changed again"
	copyRows[0].sums.Visits++
	if got := cache.lookup(key).rows[0]; got.dimensions[0] != "Singapore" || got.sums.Visits != 4 {
		t.Fatalf("cached row changed: %+v", got)
	}
	cache.storePart(cache.partEntry(numberedKey(2), 2, rows), 0)
	checkBytes(t, cache)
	cache.InvalidateSite(1)
	cache.storePart(entry, 0)
	if cache.lookup(key) != nil || cache.lookup(numberedKey(2)) == nil {
		t.Fatal("invalidation kept an old read or dropped another site's rows")
	}
	checkBytes(t, cache)
	if cache.partEntry(key, 1, make([]resultRow, 10000)) != nil {
		t.Fatal("kept an oversized part")
	}
}

func TestRawSessionContinuesAfterClose(t *testing.T) {
	engine := setupCutSite(t, "UTC", "2026-10-07", "2026-10-08", at("2026-10-08 01:00")).engine
	engine.SetCache(NewCache(16))
	ctx := context.Background()
	if _, err := engine.pool.Exec(ctx, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews)
  values(1,0,999,999,'2026-10-07 23:55+00','2026-10-08 00:40+00','2026-10-07',3)`); err != nil {
		t.Fatal(err)
	}
	req := rawQuery("2026-10-07", "2026-10-08", "weekday", "hour_of_day")
	req.Metrics = []api.Metric{api.Pageviews, api.Visits}
	before, err := engine.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.pool.Exec(ctx, `update sessions set last='2026-10-08 00:55+00', pageviews=4 where session_id=999`); err != nil {
		t.Fatal(err)
	}
	after, err := engine.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if after.Totals["pageviews"] != before.Totals["pageviews"]+1 || after.Totals["visits"] != before.Totals["visits"] || reflect.DeepEqual(before.Rows, after.Rows) {
		t.Fatalf("before %v, after %v", before, after)
	}
}

func TestSharedPartsWithOneQueryPlace(t *testing.T) {
	engine := setupCutSite(t, "UTC", "2026-10-06", "2026-10-08", at("2026-10-08 13:00")).engine
	engine.SetLimiter(querylimit.NewPlaces(1).Website(queryTimeout))
	// Only entirely closed ranges use the outer response flight. Exercise
	// those too, with the same shared totals as the live requests.
	for _, to := range []string{"2026-10-08", "2026-10-07"} {
		t.Run(to, func(t *testing.T) {
			engine.SetCache(NewCache(64))
			var totals atomic.Int32
			engine.onPart = func(req Normalized, part Part) {
				if part.Route == RouteClosed && len(req.Dimensions) == 0 {
					totals.Add(1)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), queryTimeout/2)
			defer cancel()
			start := make(chan struct{})
			done := make(chan error, 20)
			for _, dim := range []string{"city", "country", "browser", "os", "device"} {
				for _, metric := range []api.Metric{api.Visitors, api.Visits, api.Pageviews, api.BounceRate} {
					req := rawQuery("2026-10-06", to, dim, "source")
					req.Metrics = []api.Metric{api.Events, metric}
					go func() {
						<-start
						_, err := engine.Query(ctx, req)
						done <- err
					}()
				}
			}
			close(start)
			for range cap(done) {
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if got := totals.Load(); got != 4 {
				t.Errorf("read closed totals %d times, want once per metric pair", got)
			}
		})
	}
}
