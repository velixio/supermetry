package rawcoverage

import (
	"slices"
	"testing"
	"time"
)

func TestPartitionsAcrossUTCBoundaries(t *testing.T) {
	midnight := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		table      string
		start, end time.Duration
		want       []string
	}{
		{"spans", -time.Hour, 0, []string{"spans_20261031"}},
		{"spans", -45 * time.Minute, 15 * time.Minute, []string{"spans_20261031", "spans_20261101"}},
		{"metric_points", 0, time.Hour, []string{"metric_points_20261101"}},
		{"app_events", -6 * time.Hour, 18 * time.Hour, []string{"app_events_202610", "app_events_202611"}},
		{"app_sessions", 0, 25 * time.Hour, []string{"app_sessions_202611"}},
	} {
		parents, got := partitions(tc.table, midnight.Add(tc.start), midnight.Add(tc.end))
		if len(parents) != len(got) || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.table, got, tc.want)
		}
	}
}
