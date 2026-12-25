package alerts

import (
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/sites"
)

// The day of a goal alert has no midnight. Yesterday's conversions do not count.
func TestGoalAlertOnADayWithoutAMidnight(t *testing.T) {
	location := mustLocation(t, "America/Santiago")
	now := time.Date(2026, 9, 6, 15, 0, 0, 0, time.UTC)
	site := sites.Site{ID: 10, TZ: location}
	goal := int64(44)
	repo := &fakeRepository{alerts: []Alert{{ID: 1, SiteID: 10, Kind: AlertGoalReached, Threshold: 3, GoalID: &goal, ChannelIDs: []int64{1}, Enabled: true}}}
	source := &fakeMetricSource{conversionValues: []float64{0}}
	if err := NewEvaluator(repo, source, staticRegistry{site: site}, &fakeActiveVisitors{}, &fakeDeliverer{}, func() time.Time { return now }).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(source.conversionCalls) != 1 {
		t.Fatalf("%d calls", len(source.conversionCalls))
	}
	request := metricRequest(site, source.conversionCalls[0].from, source.conversionCalls[0].to, api.Conversions, nil)
	if from, to := request.DateRange.From.String(), request.DateRange.To.String(); from != "2026-09-06" || to != "2026-09-06" {
		t.Errorf("the alert asks for %s to %s", from, to)
	}
}
