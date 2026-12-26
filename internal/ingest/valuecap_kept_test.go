package ingest

import (
	"strings"
	"testing"
	"time"

	"supermetry/internal/dict"
	"supermetry/internal/memtest"
)

// The admitted values are kept for two days. A path is a part of its URL.
func TestValueCapDoesNotKeepTheURL(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	day := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	raw := "https://example.com/a?" + strings.Repeat("q", 256<<10)
	if kept := memtest.Kept(func() any {
		u, err := parsePageURL(strings.Clone(raw))
		if err != nil {
			t.Fatal(err)
		}
		c := dict.NewDailyLimit(10)
		c.Admit(1, day, dict.Path, u.Path)
		return c
	}); kept > 32<<10 {
		t.Errorf("%d KB kept for one path", kept>>10)
	}
}
