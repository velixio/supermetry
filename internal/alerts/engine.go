package alerts

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/localday"
	"supermetry/internal/platform/goals"
	queryengine "supermetry/internal/query"
	"supermetry/internal/querylimit"
	"supermetry/internal/sites"
)

// Queryer is implemented by query.Engine.
type Queryer interface {
	EarlierDayVisitors(context.Context, sites.Site, time.Time, int) (float64, error)
	Query(context.Context, api.QueryRequest) (api.QueryResponse, error)
	LastDayVisitors(context.Context, sites.Site, time.Time) (last, before float64, err error)
}

type GoalLookup interface {
	Goals(int32) []goals.Goal
}

// EngineSource answers the questions of Evaluator with the query engine. Its reports
// know whole civil days: a day that is not over counts as far as it has come.
type EngineSource struct {
	query Queryer
	goals GoalLookup
}

func NewEngineSource(query Queryer, definitions GoalLookup) *EngineSource {
	if configurable, ok := query.(interface{ SetGoalLookup(queryengine.GoalLookup) }); ok {
		configurable.SetGoalLookup(definitions)
	}
	return &EngineSource{query: query, goals: definitions}
}

// VisitorDrop first compares the last 24 hours with the same hours last week.
// If raw visits are unavailable, it compares yesterday with the same local
// day last week. Earlier weeks use the same kind of window.
func (s *EngineSource) VisitorDrop(ctx context.Context, site sites.Site, now time.Time) (VisitorDrop, error) {
	ctx = querylimit.Background(ctx)
	last, before, err := s.query.LastDayVisitors(ctx, site, now)
	if err == nil {
		return VisitorDrop{Value: last, Baseline: before, From: now.Add(-24 * time.Hour), To: now}, nil
	}
	var refused *api.RawRangeError
	if !errors.As(err, &refused) {
		return VisitorDrop{}, err
	}
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	yesterday := civilDateIn(now, location).AddDate(0, 0, -1)
	drop := VisitorDrop{WholeDay: true}
	drop.From, drop.To = localday.Range(yesterday, yesterday, location)
	if drop.Value, err = s.visitorsOn(ctx, site, yesterday); err != nil {
		return VisitorDrop{}, err
	}
	drop.Baseline, err = s.visitorsOn(ctx, site, yesterday.AddDate(0, 0, -7))
	return drop, err
}

// EarlierVisitors keeps the original window even if only daily totals remain
// for an older week. Such totals cannot stand in for a rolling 24 hours.
func (s *EngineSource) EarlierVisitors(ctx context.Context, site sites.Site, drop VisitorDrop, weeks int) (float64, error) {
	ctx = querylimit.Background(ctx)
	var count float64
	var err error
	if drop.WholeDay {
		day := civilDateIn(drop.From, drop.From.Location()).AddDate(0, 0, -7*weeks)
		count, err = s.visitorsOn(ctx, site, day)
	} else {
		count, err = s.query.EarlierDayVisitors(ctx, site, drop.To, weeks)
	}
	var refused *api.RawRangeError
	if errors.As(err, &refused) {
		return 0, nil
	}
	return count, err
}

func (s *EngineSource) visitorsOn(ctx context.Context, site sites.Site, day time.Time) (float64, error) {
	request := metricRequest(site, day, day, api.Visitors, nil)
	request.DateRange = &api.DateRange{From: openapi_types.Date{Time: day}, To: openapi_types.Date{Time: day}}
	response, err := s.query.Query(ctx, request)
	return response.Totals[string(api.Visitors)], err
}

func (s *EngineSource) Conversions(ctx context.Context, site sites.Site, goalID int64, from, to time.Time) (float64, error) {
	if s.goals == nil {
		return 0, errors.New("goal definitions are unavailable")
	}
	found := false
	for _, goal := range s.goals.Goals(site.ID) {
		if goal.ID == goalID {
			found = true
			break
		}
	}
	if !found {
		return 0, fmt.Errorf("goal %d is unavailable for site %d", goalID, site.ID)
	}
	filters := []api.Filter{{Dimension: "goal_id", Operator: api.Is, Values: []string{strconv.FormatInt(goalID, 10)}}}
	response, err := s.query.Query(querylimit.Background(ctx), metricRequest(site, from, to, api.Conversions, &filters))
	if err != nil {
		return 0, err
	}
	return response.Totals[string(api.Conversions)], nil
}

func metricRequest(site sites.Site, from, to time.Time, metric api.Metric, filters *[]api.Filter) api.QueryRequest {
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	timezone := location.String()
	return api.QueryRequest{
		SiteId: site.ID,
		DateRange: &api.DateRange{
			From: openapi_types.Date{Time: civilDateIn(from, location)},
			To:   openapi_types.Date{Time: civilDateIn(to, location)},
		},
		Timezone: &timezone,
		Metrics:  []api.Metric{metric},
		Filters:  filters,
	}
}

func civilDateIn(value time.Time, location *time.Location) time.Time {
	local := value.In(location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}
