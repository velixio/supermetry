package api

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestRollingMonthRanges(t *testing.T) {
	for _, tt := range []struct {
		period     Period
		end, start string
	}{
		{N6mo, "2026-08-31", "2026-03-01"},
		{N6mo, "2024-08-31", "2024-03-01"},
		{N6mo, "2024-02-29", "2023-08-30"},
		{N12mo, "2024-02-29", "2023-03-01"},
	} {
		t.Run(string(tt.period)+"/"+tt.end, func(t *testing.T) {
			now, err := time.Parse(time.DateOnly, tt.end)
			if err != nil {
				t.Fatal(err)
			}
			h := handlers{now: func() time.Time { return now }}
			r := httptest.NewRequest("GET", "/api/public/v1/stats/summary?site_id=1&period="+string(tt.period), nil)
			var req QueryRequest
			got, problem := h.parseStatsRange(r, 1, &req)
			if problem != nil || got.fromText != tt.start || got.toText != tt.end {
				t.Errorf("stats range = %+v, problem = %v", got, problem)
			}
			if tt.period == N6mo && (req.DateRange == nil || req.DateRange.From.Format(time.DateOnly) != tt.start) {
				t.Errorf("query dates = %v", req.DateRange)
			}
			from, to := queryRangeLabels(r, QueryRequest{Period: &tt.period}, now)
			if from != tt.start || to != tt.end {
				t.Errorf("labels = %s to %s", from, to)
			}
			if tt.period == N12mo {
				start, end, err := mcpPeriodRange(tt.period, time.UTC, now)
				if err != nil || start.Format(time.DateOnly) != tt.start || !end.Equal(now) {
					t.Errorf("MCP = %v to %v, %v", start, end, err)
				}
			}
		})
	}
}
