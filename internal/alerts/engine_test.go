package alerts

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/platform/goals"
	queryengine "supermetry/internal/query"
	"supermetry/internal/sites"
)

// Without the visits of a week ago, the alert compares complete days only.
func TestVisitorDropComparesWholeDaysWithoutRawVisits(t *testing.T) {
	kathmandu := mustLocation(t, "Asia/Kathmandu")
	total := func(visitors float64) api.QueryResponse {
		return api.QueryResponse{Totals: map[string]float64{"visitors": visitors}}
	}
	query := &fakeQueryer{responses: []api.QueryResponse{total(42), total(60)}, lastDayErr: &api.RawRangeError{}}
	source := NewEngineSource(query, staticGoals{})
	if query.goals == nil {
		t.Fatal("NewEngineSource did not attach goal definitions to query engine")
	}
	now := time.Date(2026, 10, 7, 18, 30, 0, 0, time.UTC) // 8 October, 00:15
	got, err := source.VisitorDrop(context.Background(), sites.Site{ID: 9, TZ: kathmandu}, now)
	if err != nil {
		t.Fatal(err)
	}
	midnight := now.Add(-15 * time.Minute)
	if got.Value != 42 || got.Baseline != 60 || !got.WholeDay || !got.To.Equal(midnight) || !got.From.Equal(midnight.Add(-24*time.Hour)) {
		t.Fatalf("VisitorDrop() = %+v", got)
	}
	for i, want := range []string{"2026-10-07", "2026-09-30"} {
		request := query.requests[i]
		if from, to := request.DateRange.From.String(), request.DateRange.To.String(); from != want || to != want {
			t.Errorf("request %d is for %s..%s, want %s", i, from, to, want)
		}
		if request.Timezone == nil || *request.Timezone != "Asia/Kathmandu" || len(request.Metrics) != 1 || request.Metrics[0] != api.Visitors {
			t.Errorf("request %d = %+v", i, request)
		}
	}

	query.lastDayErr = errors.New("database is away")
	if _, err := source.VisitorDrop(context.Background(), sites.Site{ID: 9, TZ: kathmandu}, now); err == nil {
		t.Error("another error is hidden")
	}
}

func TestEngineSourceFiltersConversionsByGoalIDForEveryGoalKind(t *testing.T) {
	for _, goal := range []goals.Goal{
		{ID: 7, SiteID: 9, Kind: "event", Value: "signup"},
		{ID: 8, SiteID: 9, Kind: "page", Value: "/pricing"},
		{ID: 9, SiteID: 9, Kind: "scroll", Value: "/pricing", ScrollThreshold: 75},
	} {
		t.Run(goal.Kind, func(t *testing.T) {
			query := &fakeQueryer{responses: []api.QueryResponse{{Totals: map[string]float64{"conversions": 5}}}}
			source := NewEngineSource(query, staticGoals{values: []goals.Goal{goal}})

			got, err := source.Conversions(context.Background(), sites.Site{ID: 9, TZ: time.UTC}, goal.ID, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			if got != 5 {
				t.Fatalf("Conversions() = %v, want 5", got)
			}
			request := query.requests[0]
			if len(request.Metrics) != 1 || request.Metrics[0] != api.Conversions || request.Filters == nil || len(*request.Filters) != 1 {
				t.Fatalf("request = %+v", request)
			}
			filter := (*request.Filters)[0]
			if filter.Dimension != "goal_id" || filter.Operator != api.Is || len(filter.Values) != 1 || filter.Values[0] != stringInt(goal.ID) {
				t.Fatalf("goal filter = %+v", filter)
			}
		})
	}
}

func TestEngineSourceReportsDeletedGoalUnavailableWithoutQuerying(t *testing.T) {
	query := &fakeQueryer{}
	source := NewEngineSource(query, staticGoals{})
	_, err := source.Conversions(context.Background(), sites.Site{ID: 9, TZ: time.UTC}, 77, time.Now(), time.Now())
	if err == nil || !strings.Contains(err.Error(), "goal 77 is unavailable") {
		t.Fatalf("Conversions() error = %v", err)
	}
	if len(query.requests) != 0 {
		t.Fatalf("deleted goal issued requests: %+v", query.requests)
	}
}

func stringInt(value int64) string { return strconv.FormatInt(value, 10) }

type fakeQueryer struct {
	requests  []api.QueryRequest
	responses []api.QueryResponse
	goals     queryengine.GoalLookup

	lastDayErr error
}

func (f *fakeQueryer) LastDayVisitors(context.Context, sites.Site, time.Time) (last, before float64, err error) {
	return 0, 0, f.lastDayErr
}

func (f *fakeQueryer) SetGoalLookup(definitions queryengine.GoalLookup) { f.goals = definitions }

func (f *fakeQueryer) Query(_ context.Context, request api.QueryRequest) (api.QueryResponse, error) {
	f.requests = append(f.requests, request)
	response := f.responses[0]
	f.responses = f.responses[1:]
	return response, nil
}

type staticGoals struct{ values []goals.Goal }

func (g staticGoals) Goals(int32) []goals.Goal { return append([]goals.Goal(nil), g.values...) }
