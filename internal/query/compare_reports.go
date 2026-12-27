package query

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
)

// CompareReports asks every report that a day keeps without its single visits twice: from the
// visits, and as if they were gone, from the totals that WriteDetailTotals has just written.
// It returns the names of the reports with different answers. The day has to be closed and
// not marked.
//
// accepted has tables whose numbers may differ from the visits, because a person has decided
// for them. Reports that read one of them are not asked. If the summary is refused, nothing
// says that anything was compared, so it counts as different.
//
// Verified pages are not asked: that report reads verified_page_day in both cases, see
// closer.DifferingTotals.
func (e *Engine) CompareReports(ctx context.Context, siteID int32, day time.Time, accepted ...string) (differ []string, asked int, err error) {
	day = civilDate(day)
	fromVisits, asRemoved := *e, *e
	route := RouteClosed
	fromVisits.forcedRoute = &route
	fromVisits.storedNames = true
	asRemoved.asRemoved = day
	for _, engine := range []*Engine{&fromVisits, &asRemoved} {
		engine.trackingMode = privacy.Identified // a mode hides numbers, but they have to be right
		engine.cache, engine.closeMemo = nil, nil
	}
	if asRemoved.asRemovedOwn, err = closer.OwnDay(ctx, e.pool, siteID, day); err != nil {
		return nil, 0, fmt.Errorf("compare the reports of site %d on %s: %w", siteID, day.Format(time.DateOnly), err)
	}
	reports, err := e.keptReports(ctx, siteID, day)
	if err != nil {
		return nil, 0, fmt.Errorf("compare the reports of site %d on %s: %w", siteID, day.Format(time.DateOnly), err)
	}
	for _, report := range reports {
		if tables, err := e.tablesOf(report.request); err != nil {
			return nil, asked, fmt.Errorf("compare the reports of site %d on %s: %w", siteID, day.Format(time.DateOnly), err)
		} else if slices.ContainsFunc(tables, func(table string) bool { return slices.Contains(accepted, table) }) {
			continue
		}
		visits, err := fromVisits.allRows(ctx, report.request)
		if errors.As(err, new(*api.QueryInputError)) {
			if report.name == summaryReport {
				differ = append(differ, report.name)
			}
			continue // no such report for this kind of project
		}
		if err != nil {
			return nil, asked, fmt.Errorf("ask %s from the visits of site %d on %s: %w", report.name, siteID, day.Format(time.DateOnly), err)
		}
		asked++
		totals, err := asRemoved.allRows(ctx, report.request)
		if errors.As(err, new(*api.QueryInputError)) || errors.As(err, new(*api.RawRangeError)) {
			differ = append(differ, report.name)
			continue
		}
		if err != nil {
			return nil, asked, fmt.Errorf("ask %s from the totals of site %d on %s: %w", report.name, siteID, day.Format(time.DateOnly), err)
		}
		if !visits.equal(totals) {
			differ = append(differ, report.name)
		}
	}
	return differ, asked, nil
}

// tablesOf are the tables of totals that answer a report for a day without its visits.
func (e *Engine) tablesOf(request api.QueryRequest) ([]string, error) {
	site, ok := e.registry.Site(request.SiteId)
	if !ok {
		return nil, nil // the report will be refused
	}
	normalized, problem := Normalize(request, site, e.now())
	if problem != nil {
		return nil, nil
	}
	switch route := closedRoute(normalized); route {
	case RouteRollup:
		if len(normalized.Dimensions) == 0 || normalized.Dimensions[0] == "time" {
			return []string{"rollup_day"}, nil
		}
		if hasPageMetric(normalized.Metrics) {
			return []string{"rollup_day_dim"}, nil
		}
		return []string{"rollup_day_dim", "rollup_day"}, nil // the second for the sum of all rows
	case RouteVisitorDay:
		return []string{"visitor_day"}, nil
	case RouteCube:
		return []string{"cube_day"}, nil
	case RouteClosed:
		return []string{"detail_totals_day"}, nil
	default:
		return nil, fmt.Errorf("a report of a closed day has the route %s", route)
	}
}

const summaryReport = "summary"

type keptReport struct {
	name    string
	request api.QueryRequest
}

func (e *Engine) keptReports(ctx context.Context, siteID int32, day time.Time) (reports []keptReport, err error) {
	date := day.Format(time.DateOnly)
	add := func(name string, metrics []api.Metric, filters []api.Filter, dimensions ...string) {
		var dateRange api.DateRange
		if err = errors.Join(err, dateRange.From.UnmarshalText([]byte(date)), dateRange.To.UnmarshalText([]byte(date))); err != nil {
			return
		}
		request := api.QueryRequest{SiteId: siteID, DateRange: &dateRange, Metrics: metrics, Dimensions: &dimensions}
		if len(filters) > 0 {
			request.Filters = &filters
		}
		reports = append(reports, keptReport{name, request})
	}
	visits := []api.Metric{api.Visitors, api.Visits, api.Pageviews, api.BounceRate, api.ViewsPerVisit, api.VisitDuration}
	// The rest of what can be asked of visits. The metrics of pages are only for pages.
	engagement := []api.Metric{api.EngagementTime, api.ScrollDepth}
	add(summaryReport, visits, nil)
	add("engagement", engagement, nil)
	add("engagement with events", append(slices.Clone(engagement), api.Events), nil)
	add("engagement by time", append(slices.Clone(engagement), api.Events), nil, "time")
	add("summary of events", append(slices.Clone(visits), api.Events), nil)
	add("time", append(slices.Clone(visits), api.Events), nil, "time")
	for _, dimension := range slices.Sorted(maps.Keys(rollupDimensions)) {
		metrics := visits
		if dimension == "page" || dimension == "path" {
			metrics = []api.Metric{api.Visitors, api.Visits, api.Pageviews, api.BounceRate, api.ScrollDepth, api.TimeOnPage, api.ExitRate}
		}
		if dimension != "time" {
			add(dimension, metrics, nil, dimension)
			add(dimension+" with engagement", engagement, nil, dimension)
		}
	}
	for _, dimension := range totalsDimensions {
		add(dimension+" with events", append(slices.Clone(visits), api.Events), nil, dimension)
		add(dimension+" with events and engagement", append(slices.Clone(engagement), api.Events), nil, dimension)
	}
	definitions := Normalized{SiteID: siteID}
	if e.goals != nil {
		if err := e.resolveGoalBreakdown(&definitions); err != nil {
			return nil, err
		}
	}
	goals := slices.Sorted(maps.Keys(definitions.GoalDefinitions))
	if len(goals) > 0 {
		add("goal", []api.Metric{api.Visitors, api.Conversions, api.ConversionRate}, nil, "goal")
	}
	of := func(dimension, value string) api.Filter {
		return api.Filter{Dimension: dimension, Operator: api.Is, Values: []string{value}}
	}
	for _, id := range goals {
		only := []api.Filter{of("goal_id", strconv.FormatInt(id, 10))}
		add("goal "+strconv.FormatInt(id, 10), visits, only)
		add("goal "+strconv.FormatInt(id, 10)+" with engagement", engagement, only)
	}
	rows, queryErr := e.pool.Query(ctx, `select distinct revenue_currency::text from custom_closed where site_id=$1 and day=$2 and revenue_currency is not null order by 1`, siteID, dateParam(day))
	if queryErr != nil {
		return nil, fmt.Errorf("read currencies: %w", queryErr)
	}
	currencies, queryErr := pgx.CollectRows(rows, pgx.RowTo[string])
	if queryErr != nil {
		return nil, fmt.Errorf("read currencies: %w", queryErr)
	}
	revenue := []api.Metric{api.TotalRevenue, api.AverageRevenue}
	for _, currency := range currencies {
		only := []api.Filter{of("revenue_currency", currency)}
		add("revenue "+currency, revenue, only)
		add("revenue "+currency+" by time", revenue, only, "time")
		for _, dimension := range totalsRevenueDimensions {
			add("revenue "+currency+" by "+dimension, revenue, only, dimension)
		}
		for _, id := range goals {
			if definitions.GoalDefinitions[id].Kind == "event" {
				add("revenue "+currency+" of goal "+strconv.FormatInt(id, 10), revenue, append(slices.Clone(only), of("goal_id", strconv.FormatInt(id, 10))))
			}
		}
	}
	return reports, err
}

// answer has the rows of a report by the value of its dimension.
type answer struct {
	rows    map[string]string
	numbers map[string]map[api.Metric]float64
	totals  string
	grouped bool // some names share a row of the totals
}

func (e *Engine) allRows(ctx context.Context, request api.QueryRequest) (answer, error) {
	limit := maxLimit
	request.Limit = &limit
	result := answer{rows: map[string]string{}, numbers: map[string]map[api.Metric]float64{}}
	for page := 0; ; page++ {
		response, err := e.Query(ctx, request)
		if err != nil {
			return answer{}, err
		}
		if page == 0 {
			result.totals = fmt.Sprint(response.Totals)
		}
		if grouped := response.Meta.NamesGrouped; grouped != nil && *grouped {
			result.grouped = true
		}
		for _, row := range response.Rows {
			key := ""
			if request.Dimensions != nil && len(*request.Dimensions) > 0 {
				key = fmt.Sprint(row[(*request.Dimensions)[0]])
			}
			result.rows[key] += fmt.Sprint(row)
			if result.numbers[key] == nil {
				result.numbers[key] = map[api.Metric]float64{}
			}
			for _, metric := range request.Metrics {
				if number, ok := row[string(metric)].(float64); ok {
					result.numbers[key][metric] += number
				}
			}
		}
		if response.NextCursor == nil || *response.NextCursor == "" {
			return result, nil
		}
		request.Cursor = response.NextCursor
	}
}

// equal compares every row. Where names share a row, the names with a row of their own are
// compared, and the shared one with what the visits say about all others: a name that is
// missing without being counted there is a loss.
func (visits answer) equal(totals answer) bool {
	if visits.totals != totals.totals {
		return false
	}
	if !totals.grouped {
		return maps.Equal(visits.rows, totals.rows)
	}
	for name, row := range totals.rows {
		if name != dict.OtherValue && visits.rows[name] != row {
			return false
		}
	}
	sum, most := map[api.Metric]float64{}, map[api.Metric]float64{}
	for name, numbers := range visits.numbers {
		if _, own := totals.rows[name]; own && name != dict.OtherValue {
			continue
		}
		for metric, number := range numbers {
			sum[metric] += number
			most[metric] = max(most[metric], number)
		}
	}
	shared := totals.numbers[dict.OtherValue]
	for metric, sum := range sum {
		switch metric {
		case api.Visits, api.Pageviews, api.Events, api.TotalRevenue:
			if math.Abs(shared[metric]-sum) > 1e-9*max(1, math.Abs(sum)) { // sums of fractions
				return false
			}
		case api.Visitors: // one can have used several of the names
			if shared[metric] < most[metric] || shared[metric] > sum {
				return false
			}
		}
	}
	return true
}

// closeMetadata says which days of a project are closed and which have only totals.
func (e *Engine) closeMetadata(ctx context.Context, siteID int32) (closeMetadata, error) {
	metadata, err := e.closeMemo.closeMetadata(ctx, e, siteID)
	if err != nil || e.asRemoved.IsZero() {
		return metadata, err
	}
	metadata.removed = maps.Clone(metadata.removed)
	metadata.removed[e.asRemoved] = true
	metadata.visitsFrom = maxTime(metadata.visitsFrom, e.asRemoved.AddDate(0, 0, 1))
	return metadata, nil
}
