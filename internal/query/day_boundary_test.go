package query

import (
	"slices"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/sites"
)

// The reports read a day from its first to its last moment, also when it has no midnight, and
// also the day before it.
func TestReportsReadWholeDaysWithoutAMidnight(t *testing.T) {
	for _, tt := range []struct{ zone, day, start, end string }{
		{"America/Santiago", "2026-09-05", "2026-09-05T04:00:00Z", "2026-09-06T04:00:00Z"},
		{"America/Santiago", "2026-09-06", "2026-09-06T04:00:00Z", "2026-09-07T03:00:00Z"},
		{"Africa/Cairo", "2026-04-24", "2026-04-23T22:00:00Z", "2026-04-24T21:00:00Z"},
	} {
		location, err := time.LoadLocation(tt.zone)
		if err != nil {
			t.Fatal(err)
		}
		day, _ := time.Parse(time.DateOnly, tt.day)
		start, _ := time.Parse(time.RFC3339, tt.start)
		end, _ := time.Parse(time.RFC3339, tt.end)
		site := sites.Site{ID: 1, TZ: location, Retention: 30}
		dates := api.DateRange{From: openapi_types.Date{Time: day}, To: openapi_types.Date{Time: day}}
		check := func(report string, from, to time.Time, err error) {
			t.Helper()
			if err != nil || !from.Equal(start) || !to.Equal(end) {
				t.Errorf("%s, %s %s: %s to %s, %v", report, tt.zone, tt.day, from.UTC(), to.UTC(), err)
			}
		}
		// Of a statement, the two moments among its parameters.
		moments := func(report string, args []any, err error) {
			t.Helper()
			for _, want := range []time.Time{start, end} {
				if !slices.ContainsFunc(args, func(arg any) bool { at, ok := arg.(time.Time); return ok && at.Equal(want) }) {
					t.Errorf("%s, %s %s: no %s in %v, %v", report, tt.zone, tt.day, want, args, err)
				}
			}
		}
		vitals, err := normalizeVitals(api.VitalsRequest{SiteId: 1, DateRange: dates}, site, end.Add(time.Hour), time.Time{})
		check("vitals", vitals.fromTimestamp, vitals.toTimestamp, err)
		events, err := normalizeEventExplore(api.EventExploreRequest{SiteID: 1, From: day, To: day, Name: "x", Limit: 10}, site, time.Time{})
		check("events", events.start, events.end, err)
		sessions, err := buildSessionExploreSources(1, location, day, day, nil, nil, nil, []int16{30})
		if err != nil {
			t.Fatal(err)
		}
		moments("sessions", sessions.builder.args, err)
		_, args, err := buildRetentionSQL(api.RetentionRequest{SiteId: 1, DateRange: dates, Interval: api.RetentionDay}, 30, location)
		moments("retention", args, err)
		_, args, err = buildJourneySQL(api.JourneyRequest{SiteId: 1, DateRange: dates}, location, end, day.AddDate(0, 0, -1))
		moments("journeys", args, err)
	}
}
