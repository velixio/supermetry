package query

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/api"
)

// sizedResponse has rows as a report about pages has them.
func sizedResponse(rows, pathBytes int) api.QueryResponse {
	response := api.QueryResponse{
		Columns: []string{"page", "visitors", "pageviews"},
		Totals:  map[string]float64{"visitors": 1, "pageviews": 2},
		Meta:    api.QueryMeta{SourcesUsed: []string{"closed"}},
	}
	for i := range rows {
		path := fmt.Sprintf("/%0*d", pathBytes-1, i)
		response.Rows = append(response.Rows, map[string]interface{}{"page": path, "visitors": float64(i) + 0.5, "pageviews": float64(i) + 1.5})
	}
	return response
}

func numberedKey(i int) Key { return CacheKey(1, fmt.Sprint(i), time.Time{}, 1) }

// checkBytes compares the running total with the entries that are there.
func checkBytes(t *testing.T, cache *Cache) {
	t.Helper()
	sum := 0
	for element := cache.recent.Front(); element != nil; element = element.Next() {
		sum += element.Value.(*cacheEntry).bytes
	}
	if cache.bytes != sum || len(cache.entries) != cache.recent.Len() {
		t.Fatalf("the cache counts %d bytes, its %d entries have %d (%d keys)", cache.bytes, cache.recent.Len(), sum, len(cache.entries))
	}
	if cache.bytes > cache.maxBytes {
		t.Fatalf("the cache holds %d bytes; the limit is %d", cache.bytes, cache.maxBytes)
	}
}

func TestCacheKeepsManyOrdinaryResults(t *testing.T) {
	t.Parallel()
	const results = 800
	cache := NewCache(0)
	response := sizedResponse(10, 40)
	comparison := sizedResponse(10, 40)
	response.Comparison = &api.ComparisonResult{Rows: comparison.Rows, Totals: comparison.Totals}
	for i := range results {
		cache.Put(numberedKey(i), response)
	}
	checkBytes(t, cache)
	if len(cache.entries) != results {
		t.Fatalf("%d of %d ordinary results stay", len(cache.entries), results)
	}
}

func TestCacheLimitsItsBytes(t *testing.T) {
	t.Parallel()
	cache := NewCache(0)
	response := sizedResponse(1000, 1000)
	fit := cache.maxBytes / responseBytes(response)
	if fit < maxEntryShare {
		t.Fatalf("only %d of the test results fit", fit)
	}
	for i := range fit + 3 {
		cache.Put(numberedKey(i), response)
		checkBytes(t, cache)
	}
	if len(cache.entries) != fit {
		t.Fatalf("%d large results stay, want %d", len(cache.entries), fit)
	}
	for i := range fit + 3 {
		if _, ok := cache.Get(numberedKey(i)); ok != (i >= 3) {
			t.Errorf("result %d is there: %v; want only the oldest three gone", i, ok)
		}
	}
}

func TestCacheLeavesOutAVeryLargeResult(t *testing.T) {
	t.Parallel()
	cache := NewCache(0)
	small, large := sizedResponse(1, 10), sizedResponse(1000, 6000)
	cache.Put(numberedKey(1), small)
	cache.Put(numberedKey(2), small)
	cache.Put(numberedKey(2), large)
	checkBytes(t, cache)
	if _, ok := cache.Get(numberedKey(1)); !ok {
		t.Error("the large result pushed out another one")
	}
	if _, ok := cache.Get(numberedKey(2)); ok {
		t.Error("the cache answers with the large result or with the one before it")
	}
}

func TestCacheCountsReplacedAndExpiredResults(t *testing.T) {
	t.Parallel()
	cache := NewCache(0)
	now := time.Now()
	cache.now = func() time.Time { return now }
	cache.Put(numberedKey(1), sizedResponse(100, 100))
	cache.Put(numberedKey(1), sizedResponse(1, 10))
	checkBytes(t, cache)
	cache.put(numberedKey(2), sizedResponse(100, 100), true)
	checkBytes(t, cache)
	now = now.Add(provisionalTTL)
	if _, ok := cache.Get(numberedKey(2)); ok {
		t.Fatal("the provisional result is still there")
	}
	checkBytes(t, cache)
	if want := responseBytes(sizedResponse(1, 10)); cache.bytes != want {
		t.Fatalf("the cache counts %d bytes, want %d", cache.bytes, want)
	}
}

func TestCacheCountsItsBytesInParallelUse(t *testing.T) {
	t.Parallel()
	cache := NewCache(32)
	cache.maxBytes = 300_000 // both limits are reached
	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Go(func() {
			for i := range 200 {
				key := numberedKey(worker*8 + i%16)
				cache.put(key, sizedResponse(1+i%200, 40), i%3 == 0)
				cache.Get(key)
			}
		})
	}
	workers.Wait()
	checkBytes(t, cache)
	if len(cache.entries) > 32 {
		t.Fatalf("%d entries after parallel use", len(cache.entries))
	}
	// The last large results can have pushed out all others. The cache must still work.
	cache.Put(numberedKey(1000), sizedResponse(1, 10))
	checkBytes(t, cache)
	if _, ok := cache.Get(numberedKey(1000)); !ok {
		t.Fatal("the cache keeps nothing after parallel use")
	}
}

// Not parallel: it measures the memory of the process.
func TestResponseBytesIsCloseToTheRealSize(t *testing.T) {
	heap := func() int {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int(stats.HeapAlloc)
	}
	for _, pathBytes := range []int{20, 1000} {
		const copies = 20
		original := sizedResponse(1000, pathBytes)
		kept := make([]api.QueryResponse, copies)
		before := heap()
		for i := range kept {
			kept[i] = cloneResponse(original)
			for _, row := range kept[i].Rows { // a copy shares the texts, a result of its own does not
				row["page"] = strings.Clone(row["page"].(string))
				row["visitors"] = row["visitors"].(float64) + float64(i)
				row["pageviews"] = row["pageviews"].(float64) + float64(i)
			}
		}
		measured := (heap() - before) / copies
		runtime.KeepAlive(kept)
		estimate := responseBytes(original)
		if estimate < measured*7/10 || estimate > measured*15/10 {
			t.Errorf("paths of %d bytes: estimated %d bytes, measured %d", pathBytes, estimate, measured)
		}
	}
}
