package sitesvc

import (
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"supermetry/internal/platform/store"
	coresites "supermetry/internal/sites"
)

func BenchmarkRegistryMemory(b *testing.B) {
	const count = 1100
	sites := make([]coresites.Site, count)
	for i := range sites {
		sites[i] = coresites.Site{ID: int32(i + 1), PublicID: strconv.Itoa(i + 1)}
	}
	build := func() *registrySnapshot {
		next := newRegistrySnapshot(count)
		for _, site := range sites {
			next.add(site)
		}
		return next
	}
	b.Run("indexes", func(b *testing.B) {
		for b.Loop() {
			runtime.KeepAlive(build())
		}
	})
	r := &Registry{}
	r.value.Store(build())
	b.Run("lookup", func(b *testing.B) {
		for b.Loop() {
			r.ByPublicID("500")
		}
	})
	for _, zone := range []string{"UTC", "America/New_York"} {
		b.Run(zone, func(b *testing.B) {
			row := store.Site{Timezone: zone}
			for b.Loop() {
				zones := make(map[string]*time.Location)
				for range count {
					if _, err := coreSiteWithZones(row, zones); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
	b.Run("defaults", func(b *testing.B) {
		raw := []byte("{}")
		for b.Loop() {
			for range count {
				if _, err := coresites.ParseReplaySiteInput(raw); err != nil {
					b.Fatal(err)
				}
				if _, err := coresites.ParseTrackerSettings(raw); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
}

func BenchmarkRegistryHeap(b *testing.B) {
	const count = 1100
	for _, zone := range []string{"UTC", "America/New_York"} {
		b.Run(zone, func(b *testing.B) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			var next *registrySnapshot
			for b.Loop() {
				next = newRegistrySnapshot(count)
				zones := make(map[string]*time.Location)
				for i := range count {
					site, err := coreSiteWithZones(store.Site{
						ID: int32(i + 1), PublicID: strconv.Itoa(i + 1), Timezone: zone, Tracker: []byte("{}"),
					}, zones)
					if err != nil {
						b.Fatal(err)
					}
					next.add(site)
				}
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(next)
			b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc))/count, "retained-B/project")
		})
	}
}

func TestRegistrySharedLocations(t *testing.T) {
	zones := make(map[string]*time.Location)
	row := store.Site{Timezone: "America/New_York"}
	first, err := coreSiteWithZones(row, zones)
	if err != nil {
		t.Fatal(err)
	}
	second, err := coreSiteWithZones(row, zones)
	if err != nil || first.TZ != second.TZ {
		t.Fatalf("expected shared location, err=%v", err)
	}
	delete(zones, row.Timezone)
	again, err := coreSiteWithZones(row, zones)
	if err != nil || again.TZ.String() != row.Timezone || zones[row.Timezone] != again.TZ {
		t.Fatalf("location not reloaded, err=%v", err)
	}
	for _, month := range []time.Month{time.January, time.July} {
		instant := time.Date(2026, month, 1, 12, 0, 0, 0, time.UTC)
		if instant.In(first.TZ).Hour() != instant.In(again.TZ).Hour() {
			t.Fatal("local hour changed after reload")
		}
	}
	if _, err := coreSiteWithZones(store.Site{Timezone: "../invalid"}, zones); err == nil {
		t.Fatal("accepted invalid location")
	}
}

func TestRegistrySnapshotReplacement(t *testing.T) {
	var r Registry
	snapshot := func(host string) *registrySnapshot {
		next := newRegistrySnapshot(1)
		next.add(coresites.Site{
			ID: 1, PublicID: "project", AllowedHosts: []string{host}, Kind: coresites.KindApp,
			App: &coresites.AppConfig{DSNKeys: []coresites.DSNKey{{PublicKey: "public"}}},
		})
		if next.byID[1] != next.byPublic["project"] {
			t.Fatal("indexes duplicated site")
		}
		return next
	}
	old, empty, current := snapshot("old.test"), newRegistrySnapshot(0), snapshot("current.test")
	r.value.Store(old)
	copyOfSite, _ := r.Site(1)
	copyOfSite.AllowedHosts[0] = "changed.test"
	if s, _ := r.ByPublicID("project"); !s.Allows("old.test") {
		t.Fatal("lookup mutated snapshot")
	}
	r.value.Store(empty)
	if _, ok := r.Site(1); ok {
		t.Fatal("removed id found")
	}
	if _, ok := r.ByPublicID("project"); ok {
		t.Fatal("removed public id found")
	}
	if _, _, ok := r.ByDSNKey("public"); ok {
		t.Fatal("removed DSN found")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				if s, ok := r.Site(1); ok && !s.Allows("current.test") {
					t.Error("stale id")
				}
				if s, ok := r.ByPublicID("project"); ok && !s.Allows("current.test") {
					t.Error("stale public id")
				}
				if s, _, ok := r.ByDSNKey("public"); ok && !s.Allows("current.test") {
					t.Error("stale DSN")
				}
			}
		})
	}
	for range 200 {
		r.value.Store(current)
		r.value.Store(empty)
	}
	r.value.Store(current)
	wg.Wait()
	byID, okID := r.Site(1)
	byPublic, okPublic := r.ByPublicID("project")
	byDSN, _, okDSN := r.ByDSNKey("public")
	if !okID || !okPublic || !okDSN || !byID.Allows("current.test") || !byPublic.Allows("current.test") || !byDSN.Allows("current.test") || len(r.All()) != 1 {
		t.Fatal("restored project missing or stale")
	}
}
