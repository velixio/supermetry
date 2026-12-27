package query

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/localday"
	platformgoals "supermetry/internal/platform/goals"
	"supermetry/internal/querylimit"
	"supermetry/internal/sites"
)

const (
	defaultLimit    = 100
	maxLimit        = 1000
	maxRangeDays    = api.MaxStatsRangeDays
	maxDimensions   = 3
	maxFilters      = 10
	maxFilterValues = 50
	maxLikeClauses  = 100
)

var validDimensions = map[string]struct{}{
	"browser":         {},
	"browser_version": {},
	"channel":         {},
	"city":            {},
	"country":         {},
	"device":          {},
	"entry":           {},
	"event":           {},
	"exit":            {},
	"goal":            {},
	"hour":            {},
	"hour_of_day":     {},
	"hostname":        {},
	"language":        {},
	"os":              {},
	"os_version":      {},
	"page":            {},
	"path":            {},
	"prop":            {},
	"region":          {},
	"source":          {},
	"screen_size":     {},
	"time":            {},
	"utm_campaign":    {},
	"utm_content":     {},
	"utm_medium":      {},
	"utm_source":      {},
	"utm_term":        {},
	"weekday":         {},
}

// Normalized is a validated query with an inclusive civil-date range and
// concrete defaults. From and To encode date labels at UTC midnight; callers
// must use Location when deriving real timestamp boundaries for those dates.
type Normalized struct {
	SiteID   int32
	From     time.Time
	To       time.Time
	Location *time.Location
	// PGZone is the PostgreSQL-safe name for Location, set by the engine.
	PGZone          string
	Metrics         []api.Metric
	Dimensions      []string
	Filters         []api.Filter
	OrderBy         []api.OrderBy
	Limit           int
	Cursor          *string
	Compare         *api.QueryRequestCompare
	CompareUntilNow bool
	IncludeImported bool
	GoalDefinitions map[int64]platformgoals.Goal
	// EventAttribution keeps event-scoped attribution semantics when derived
	// queries (notably totals) remove their displayed dimensions.
	EventAttribution bool
	RevenueCurrency  string
	calendarSeries   bool
	skipDay          time.Time
	// classes are the retention classes to read (see Engine.rawClasses).
	classes []int16
	// cut ends the last day early, for a comparison (see comparisonCut).
	cut time.Time
	// cutSince is before every event of that last day (see firstEventOf).
	cutSince time.Time
	// ownRows, if set, are the values that keep a row of their own in a breakdown by one
	// dimension, for a name its id of dict. All others share the row sharedRow.
	ownRows []string
}

// Normalize validates req and resolves its date range in the requested time
// zone, defaulting to the site's time zone.
func Normalize(req api.QueryRequest, site sites.Site, now time.Time) (Normalized, *api.Problem) {
	return normalizeQuery(req, site, now, time.Time{})
}

func normalizeQuery(req api.QueryRequest, site sites.Site, now time.Time, skipDay time.Time) (Normalized, *api.Problem) {
	location, problem := queryLocation(req.Timezone, site.TZ)
	if problem != nil {
		return Normalized{}, problem
	}
	if req.SiteId != site.ID {
		return Normalized{}, badQuery("site_id does not match the requested site")
	}
	if len(req.Metrics) == 0 {
		return Normalized{}, badQuery("at least one metric is required")
	}
	for _, metric := range req.Metrics {
		if !metric.Valid() && metric != api.Metric(ExitRate) && metric != api.Metric(TimeOnPage) {
			return Normalized{}, badQuery(fmt.Sprintf("unknown metric %q", metric))
		}
	}

	from, to, problem := normalizeRange(req, location, now)
	if problem != nil {
		return Normalized{}, problem
	}
	if from.After(to) {
		return Normalized{}, badQuery("date_range.from must not be after date_range.to")
	}
	days := daysInclusive(from, to)
	if !skipDay.IsZero() && !skipDay.Before(from) && !skipDay.After(to) {
		days--
	}
	if days > maxRangeDays {
		return Normalized{}, badQuery("date range must not exceed 366 days")
	}

	dimensions := copyValues(req.Dimensions)
	if len(dimensions) > maxDimensions {
		return Normalized{}, badQuery("at most 3 dimensions are allowed")
	}
	for _, dimension := range dimensions {
		if !knownDimension(dimension) {
			return Normalized{}, badQuery(fmt.Sprintf("unknown dimension %q", dimension))
		}
	}
	if containsDimension(dimensions, "goal") && (len(dimensions) != 1 || dimensions[0] != "goal") {
		return Normalized{}, badQuery("goal cannot be combined with another dimension")
	}
	for _, metric := range req.Metrics {
		if !pageMetricSupportsDimensions(metric, dimensions) {
			return Normalized{}, badQuery(fmt.Sprintf("metric %q is unsupported for the requested dimensions", metric))
		}
	}

	filters := copyValues(req.Filters)
	if err := ValidateFilters(filters); err != nil {
		return Normalized{}, badQuery(err.Error())
	}
	for _, filter := range filters {
		if filter.Dimension == "goal_id" {
			if filter.Operator != api.Is || len(filter.Values) != 1 {
				return Normalized{}, badQuery("goal_id requires operator is and exactly one value")
			}
			id, err := strconv.ParseInt(filter.Values[0], 10, 64)
			if err != nil || id <= 0 {
				return Normalized{}, badQuery("goal_id requires one positive numeric value")
			}
		}
		if filter.Dimension == "revenue_currency" {
			if filter.Operator != api.Is || len(filter.Values) != 1 || !validCurrency(filter.Values[0]) {
				return Normalized{}, badQuery("revenue_currency requires operator is and one uppercase 3-letter value")
			}
		}
	}
	revenueCurrency := ""
	if hasRevenueMetric(req.Metrics) {
		if site.RevenueCurrencyState != sites.RevenueCurrencyConfigured {
			if site.RevenueCurrencyState == sites.RevenueCurrencyConflict {
				return Normalized{}, badQuery("revenue totals are unavailable because this project has mixed historical currencies")
			}
			return Normalized{}, badQuery("set the project's permanent revenue currency before requesting revenue metrics")
		}
		revenueCurrency = site.RevenueCurrency
		foundCurrency := false
		for _, filter := range filters {
			if filter.Dimension != "revenue_currency" {
				continue
			}
			foundCurrency = true
			if filter.Values[0] != revenueCurrency {
				return Normalized{}, badQuery(fmt.Sprintf("revenue currency %s does not match the project's permanent currency %s", filter.Values[0], revenueCurrency))
			}
		}
		if !foundCurrency && onlyRevenueMetrics(req.Metrics) {
			filters = append(filters, currencyFilter(revenueCurrency))
		}
		if containsDimension(dimensions, "goal") && !onlyRevenueMetrics(req.Metrics) {
			return Normalized{}, badQuery("total_revenue and average_revenue by goal cannot be combined with other metrics; request them alone")
		}
		if dimension := revenueOnlyDimension(dimensions, filters); dimension != "" && !onlyRevenueMetrics(req.Metrics) {
			return Normalized{}, badQuery(fmt.Sprintf("total_revenue and average_revenue by %q cannot be combined with other metrics; request them alone, or add an event or goal filter", dimension))
		}
	} else if filterHasDimension(filters, "revenue_currency") {
		return Normalized{}, badQuery("revenue_currency requires a revenue metric")
	}

	limit := defaultLimit
	if len(dimensions) == 1 && dimensions[0] == "goal" {
		limit = maxLimit
	}
	if req.Limit != nil {
		limit = *req.Limit
	}
	if limit < 1 || limit > maxLimit {
		return Normalized{}, badQuery("limit must be between 1 and 1000")
	}
	if req.Compare != nil && !req.Compare.Valid() {
		return Normalized{}, badQuery(fmt.Sprintf("unknown comparison %q", *req.Compare))
	}

	if problem := compareUntilProblem(req, dimensions); problem != nil {
		return Normalized{}, problem
	}

	orderBy := copyValues(req.OrderBy)
	for _, order := range orderBy {
		if order.Direction != nil && !order.Direction.Valid() {
			return Normalized{}, badQuery(fmt.Sprintf("unknown order direction %q", *order.Direction))
		}
		if !containsDimension(dimensions, order.Column) && !containsMetric(req.Metrics, order.Column) {
			return Normalized{}, badQuery(fmt.Sprintf("order_by column %q is not requested", order.Column))
		}
	}

	includeImported := req.IncludeImported == nil || *req.IncludeImported
	return Normalized{
		skipDay:          skipDay,
		SiteID:           req.SiteId,
		From:             from,
		To:               to,
		Location:         location,
		Metrics:          append([]api.Metric(nil), req.Metrics...),
		Dimensions:       dimensions,
		Filters:          filters,
		OrderBy:          orderBy,
		Limit:            limit,
		Cursor:           clonePointer(req.Cursor),
		Compare:          clonePointer(req.Compare),
		CompareUntilNow:  req.CompareUntil != nil,
		IncludeImported:  includeImported,
		EventAttribution: needsEventAttribution(dimensions, filters, req.Metrics),
		RevenueCurrency:  revenueCurrency,
	}, nil
}

func needsEventAttribution(dimensions []string, filters []api.Filter, metrics []api.Metric) bool {
	if !hasCustomDimension(dimensions) && !hasRevenueMetric(metrics) {
		return false
	}
	for _, dimension := range dimensions {
		if isAttributionDimension(dimension) {
			return true
		}
	}
	for _, filter := range filters {
		if isAttributionDimension(filter.Dimension) {
			return true
		}
	}
	return false
}

func isAttributionDimension(dimension string) bool {
	switch dimension {
	case "source", "channel", "utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term":
		return true
	default:
		return false
	}
}

func pageMetricSupportsDimensions(metric api.Metric, dimensions []string) bool {
	if metric != api.Metric(ExitRate) && metric != api.Metric(TimeOnPage) {
		return true
	}
	if len(dimensions) != 1 {
		return false
	}
	if metric == api.Metric(TimeOnPage) {
		return dimensions[0] == "page" || dimensions[0] == "path"
	}
	return containsAny(dimensions, "page", "path", "entry", "exit")
}

// ValidateFilters applies the shared dashboard-query rules to a filter set.
// Saved segments call this directly so persisted filters cannot diverge from
// filters accepted by Normalize.
func ValidateFilters(filters []api.Filter) error {
	if len(filters) > maxFilters {
		return inputError("at most 10 filters are allowed")
	}
	likeClauses := 0
	for _, filter := range filters {
		if !knownFilterDimension(filter.Dimension) {
			return inputError(fmt.Sprintf("unknown filter dimension %q", filter.Dimension))
		}
		if !filter.Operator.Valid() {
			return inputError(fmt.Sprintf("unknown filter operator %q", filter.Operator))
		}
		if len(filter.Values) == 0 {
			return inputError(fmt.Sprintf("filter %q must contain at least one value", filter.Dimension))
		}
		if len(filter.Values) > maxFilterValues {
			return inputError(fmt.Sprintf("filter %q must not contain more than %d values", filter.Dimension, maxFilterValues))
		}
		if filter.Operator == api.Contains || filter.Operator == api.StartsWith {
			likeClauses += len(filter.Values)
			if likeClauses > maxLikeClauses {
				return inputError(fmt.Sprintf("filters must not produce more than %d LIKE clauses", maxLikeClauses))
			}
		}
		// Region and city accept the legacy place-only value as well as the
		// country-scoped [place, country_code] representation.
		if (filter.Dimension == "region" || filter.Dimension == "city") && len(filter.Values) > 2 {
			return inputError(fmt.Sprintf("filter %q accepts place or place and country values", filter.Dimension))
		}
	}
	return nil
}

func queryLocation(requested *string, siteLocation *time.Location) (*time.Location, *api.Problem) {
	if requested != nil {
		location, err := time.LoadLocation(*requested)
		if err != nil {
			return nil, badQuery(fmt.Sprintf("invalid timezone %q", *requested))
		}
		return location, nil
	}
	if siteLocation == nil {
		return nil, badQuery("site timezone is not configured")
	}
	return siteLocation, nil
}

func normalizeRange(req api.QueryRequest, location *time.Location, now time.Time) (time.Time, time.Time, *api.Problem) {
	if req.DateRange != nil && req.Period != nil {
		return time.Time{}, time.Time{}, badQuery("provide either date_range or period, not both")
	}
	if req.DateRange != nil {
		from := civilDate(req.DateRange.From.Time)
		to := civilDate(req.DateRange.To.Time)
		if from.IsZero() || to.IsZero() {
			return time.Time{}, time.Time{}, badQuery("date_range.from and date_range.to are required")
		}
		return from, to, nil
	}
	if req.Period == nil {
		return time.Time{}, time.Time{}, badQuery("date_range or period is required")
	}
	period := *req.Period
	statsPeriod := period == api.Period("day") || period == api.Period("6mo") || period == api.Period("all")
	if (!period.Valid() && !statsPeriod) || period == api.Custom {
		return time.Time{}, time.Time{}, badQuery(fmt.Sprintf("unknown period %q", *req.Period))
	}

	today := civilDate(now.In(location))
	switch period {
	case api.Today, api.Period("day"):
		return today, today, nil
	case api.Yesterday:
		yesterday := today.AddDate(0, 0, -1)
		return yesterday, yesterday, nil
	case api.N7d:
		return today.AddDate(0, 0, -6), today, nil
	case api.N30d:
		return today.AddDate(0, 0, -29), today, nil
	case api.Month:
		return time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC), today, nil
	case api.LastMonth:
		startThisMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
		return localday.MonthsBack(startThisMonth, 1), startThisMonth.AddDate(0, 0, -1), nil
	case api.Period("6mo"):
		return localday.MonthsBack(today, 6).AddDate(0, 0, 1), today, nil
	case api.N12mo:
		return localday.MonthsBack(today, 12).AddDate(0, 0, 1), today, nil
	case api.Year:
		return time.Date(today.Year(), time.January, 1, 0, 0, 0, 0, time.UTC), today, nil
	case api.Period("all"):
		// "all" is intentionally bounded to the maximum query window. Sites
		// with longer histories can retrieve older data with explicit ranges.
		return today.AddDate(0, 0, -(maxRangeDays - 1)), today, nil
	default:
		return time.Time{}, time.Time{}, badQuery(fmt.Sprintf("unknown period %q", *req.Period))
	}
}

func civilDate(value time.Time) time.Time {
	if value.IsZero() {
		return time.Time{}
	}
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
}

func daysInclusive(from, to time.Time) int {
	fromCivil := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	toCivil := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC)
	return int(toCivil.Sub(fromCivil)/(24*time.Hour)) + 1
}

func knownDimension(dimension string) bool {
	if _, ok := validDimensions[dimension]; ok {
		return true
	}
	return strings.HasPrefix(dimension, "prop:")
}

func knownFilterDimension(dimension string) bool {
	return dimension == "goal_id" || dimension == "cohort" || dimension == "revenue_currency" || dimension == "utm_content" || dimension == "utm_term" || knownDimension(dimension)
}

func validCurrency(value string) bool {
	if len(value) != 3 {
		return false
	}
	for _, character := range value {
		if character < 'A' || character > 'Z' {
			return false
		}
	}
	return true
}

func currencyFilter(currency string) api.Filter {
	return api.Filter{Dimension: "revenue_currency", Operator: api.Is, Values: []string{currency}}
}

// revenueOnlyDimension returns the first dimension for which revenue metrics have
// to be requested alone, unless the query has an event or goal scope.
func revenueOnlyDimension(dimensions []string, filters []api.Filter) string {
	if containsDimension(dimensions, "event") || filterHasDimension(filters, "event") || filterHasDimension(filters, "goal") || filterHasDimension(filters, "goal_id") {
		return ""
	}
	for _, dimension := range dimensions {
		switch dimension {
		case "time", "source", "channel", "utm_campaign":
		default:
			return dimension
		}
	}
	return ""
}

func onlyRevenueMetrics(metrics []api.Metric) bool {
	for _, metric := range metrics {
		if !isRevenueMetric(metric) {
			return false
		}
	}
	return true
}

func containsDimension(dimensions []string, value string) bool {
	for _, dimension := range dimensions {
		if dimension == value {
			return true
		}
	}
	return false
}

func containsMetric(metrics []api.Metric, value string) bool {
	for _, metric := range metrics {
		if string(metric) == value {
			return true
		}
	}
	return false
}

func copyValues[T any](values *[]T) []T {
	if values == nil {
		return nil
	}
	return append([]T(nil), (*values)...)
}

func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func badQuery(detail string) *api.Problem {
	return &api.Problem{
		Type:   "https://supermetry.com/problems/invalid-query",
		Title:  "Invalid query",
		Status: 400,
		Detail: &detail,
	}
}

// EscapeLike escapes PostgreSQL LIKE metacharacters for use with
// LIKE ... ESCAPE '\'.
func EscapeLike(value string) string {
	return strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(value)
}

// SetQueryTimeout configures the process query timeout before requests are served.
// Supermetry constructs one analytics engine per process.
func (e *Engine) SetQueryTimeout(timeout time.Duration) {
	if e != nil && timeout > 0 {
		queryTimeout = timeout
	}
}

// SetLimiter makes the engine share places with other reads. Without it, the
// engine has places of its own. Call it before serving requests.
func (e *Engine) SetLimiter(limit *querylimit.Limiter) { e.limit = limit }

// read runs one database read of a report, with a place and the time limit. A
// report may start several, but not one inside another.
func (e *Engine) read(ctx context.Context, fn func(pgx.Tx) error) error {
	return e.limit.Run(ctx, e.pool, queryTimeout, fn)
}

// Read is read for reports outside this package.
func (e *Engine) Read(ctx context.Context, fn func(pgx.Tx) error) error { return e.read(ctx, fn) }

// WithStatementTimeout runs fn in a transaction with a transaction-local
// PostgreSQL statement timeout. Any error rolls the transaction back. It takes
// no place: use it only for small reads.
func WithStatementTimeout(ctx context.Context, pool *pgxpool.Pool, timeout time.Duration, fn func(pgx.Tx) error) error {
	if timeout <= 0 {
		return errors.New("query timeout must be positive")
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := querylimit.SetTimeout(ctx, tx, timeout); err != nil {
			return err
		}
		return fn(tx)
	})
}

// QueryProblem maps a PostgreSQL or context query timeout to the public 503
// problem. Other errors are left for the API's general error handling.
func QueryProblem(err error) *api.Problem {
	var detail string
	switch {
	case querylimit.IsBusy(err):
		detail = querylimit.Detail(err)
	case querylimit.IsTimeout(err):
		detail = "the query exceeded its execution time limit"
	default:
		return nil
	}
	return &api.Problem{
		Type:   "https://supermetry.com/problems/query-timeout",
		Title:  "Query timed out",
		Status: 503,
		Detail: &detail,
	}
}

// SQLZone returns the time zone name to hand to PostgreSQL.
func (n Normalized) SQLZone() string {
	if n.PGZone != "" {
		return n.PGZone
	}
	if n.Location == nil {
		return "UTC"
	}
	return n.Location.String()
}

// ValidDimension reports whether name is a dimension the query engine accepts
// for breakdowns, including custom properties written prop:<key>. Saved
// dashboard layouts use it so they can only name dimensions the engine knows.
func ValidDimension(name string) bool { return knownDimension(name) }
