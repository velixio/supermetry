package query

import (
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/sites"
)

func TestComparisonRange(t *testing.T) {
	tests := []struct {
		name     string
		compare  api.QueryRequestCompare
		from, to string
		wantFrom string
		wantTo   string
	}{
		{name: "previous period", compare: api.PreviousPeriod, from: "2026-10-01", to: "2026-10-07", wantFrom: "2026-09-24", wantTo: "2026-09-30"},
		{name: "previous year", compare: api.PreviousYear, from: "2024-02-29", to: "2024-03-01", wantFrom: "2023-02-28", wantTo: "2023-03-01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			from, to := comparisonRange(mustComparisonDay(tt.from), mustComparisonDay(tt.to), tt.compare)
			if from.Format(time.DateOnly) != tt.wantFrom || to.Format(time.DateOnly) != tt.wantTo {
				t.Fatalf("range=%s..%s, want %s..%s", from.Format(time.DateOnly), to.Format(time.DateOnly), tt.wantFrom, tt.wantTo)
			}
		})
	}
}

func mustComparisonDay(value string) time.Time {
	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		panic(err)
	}
	return day
}

func TestCalendarComparisonOmitsLeapDayBeforeAggregation(t *testing.T) {
	req := Normalized{From: mustComparisonDay("2024-02-28"), To: mustComparisonDay("2024-03-01"), Metrics: []api.Metric{api.ViewsPerVisit}}
	whole := normalizedCacheQuery(req)
	req.skipDay = mustComparisonDay("2024-02-29")
	if normalizedCacheQuery(req) == whole {
		t.Fatal("calendar and whole ranges share a cache key")
	}
	for _, dim := range []string{"time", "hour"} {
		req.Dimensions = []string{dim}
		parts := Plan(req, req.To)
		if len(parts) != 2 || parts[0].To != req.From || parts[1].From != req.To {
			t.Fatalf("%s parts %v", dim, parts)
		}
	}
}

func TestCalendarComparisonRangeLimit(t *testing.T) {
	site := sites.Site{ID: 1, TZ: time.UTC}
	now := mustComparisonDay("2026-01-01")
	req := rawQuery("2024-01-01", "2025-01-01", "time")
	if _, problem := Normalize(req, site, now); problem == nil {
		t.Fatal("accepted a public range of 367 days")
	}
	if _, problem := normalizeQuery(req, site, now, mustComparisonDay("2024-02-29")); problem != nil {
		t.Fatalf("refused 366 matching calendar dates: %v", problem)
	}
}
