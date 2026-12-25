package ingest_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/sites"
)

// A visit goes on over the change of the day, whose first minute is 01:00.
func TestVisitGoesOnIntoADayWithoutMidnight(t *testing.T) {
	for zone, change := range map[string]time.Time{
		"America/Santiago": time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC), "Africa/Cairo": time.Date(2026, 4, 23, 22, 0, 0, 0, time.UTC),
	} {
		t.Run(zone, func(t *testing.T) {
			f := newHandlerFixture(t, 32, nil)
			if err := db.EnsurePartitions(t.Context(), f.pool, change.AddDate(0, 0, -2), change.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "sites.json")
			if err := os.WriteFile(path, []byte(`[{"id":1,"public_id":"abc123","timezone":"`+zone+`","retention_days":30,"allowed_hosts":["supermetry.com"]}]`), 0o600); err != nil {
				t.Fatal(err)
			}
			registry, err := sites.LoadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			f.h.Sites = registry
			f.clock.now = change.Add(-10 * time.Minute)
			if err := f.h.Salts.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if rr := post(t, f.h, okBody, testUA, "198.51.100.7:5555"); rr.Code != http.StatusAccepted {
					t.Fatalf("code=%d", rr.Code)
				}
				f.clock.now = f.clock.now.Add(20 * time.Minute)
			}
			f.stop(t)
			var visits, views int
			if err := f.pool.QueryRow(t.Context(), `select count(*), sum(pageviews) from sessions`).Scan(&visits, &views); err != nil {
				t.Fatal(err)
			}
			if visits != 1 || views != 2 {
				t.Errorf("%d visits with %d pages, want 1 with 2", visits, views)
			}
		})
	}
}
