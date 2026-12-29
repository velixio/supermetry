package query

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"golang.org/x/sync/errgroup"

	"supermetry/internal/api"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/rawclass"
	"supermetry/internal/sites"
)

// Route identifies the exact storage tier used for a query range.
type Route int

const (
	RouteRollup Route = iota
	RouteVisitorDay
	RouteCube
	RouteClosed
	RouteHot
	RouteDetailTotals
)

// Part is an inclusive civil-date range answered by one route.
type Part struct {
	Route    Route
	From, To time.Time
	Until    time.Time // if set, only what happened before it (raw rows only)
	Since    time.Time // if set, no event of these days is older; else a safe start is used
	// VisitsFrom is set for RouteDetailTotals: the first day whose single visits are kept.
	VisitsFrom time.Time
}

var (
	visitorDimensions = map[string]bool{"country": true, "browser": true, "os": true, "device": true, "time": true}
	cubeDimensions    = map[string]bool{"source": true, "country": true, "browser": true, "os": true, "device": true, "time": true}
	rollupDimensions  = map[string]bool{
		"page": true, "path": true, "source": true, "country": true, "browser": true,
		"os": true, "device": true, "entry": true, "exit": true, "region": true,
		"city": true, "utm_source": true, "utm_medium": true, "utm_campaign": true,
		"browser_version": true, "os_version": true,
		"screen_size": true, "language": true, "hostname": true, "time": true,
	}
)

// Plan splits an inclusive range at closedThrough and chooses the cheapest
// exact source capable of answering the closed part.
func Plan(req Normalized, closedThrough time.Time) []Part {
	return planParts(req, req.From, func(day time.Time) Route {
		if day.After(civilDate(closedThrough)) {
			return RouteHot
		}
		return closedRoute(req)
	})
}

func (m closeMetadata) plan(req Normalized) []Part {
	parts := planParts(req, m.dataStart(req.From), func(day time.Time) Route {
		if _, ok := m.closed[day]; !ok {
			return RouteHot
		}
		route := closedRoute(req)
		if route == RouteClosed && m.removed[day] {
			return RouteDetailTotals
		}
		return route
	})
	for index := range parts {
		if parts[index].Route == RouteDetailTotals {
			parts[index].VisitsFrom = m.visitsFrom
		}
	}
	return cutLastDay(req, parts)
}

func planParts(req Normalized, from time.Time, routeOf func(time.Time) Route) []Part {
	if req.From.After(req.To) {
		return nil
	}
	from = maxTime(req.From, civilDate(from))
	if from.After(req.To) {
		return nil
	}
	// Sub-day and weekday/hour grid buckets read retained raw sessions because
	// the closed tier stores civil days only.
	raw := containsAny(req.Dimensions, rawOnlyDimensions...)
	if req.skipDay.IsZero() && raw {
		return []Part{{Route: RouteHot, From: from, To: req.To}}
	}
	parts := make([]Part, 0, 3)
	for day := from; !day.After(req.To); day = day.AddDate(0, 0, 1) {
		if day.Equal(req.skipDay) {
			continue
		}
		route := RouteHot
		if !raw {
			route = routeOf(day)
		}
		if len(parts) > 0 && parts[len(parts)-1].Route == route && parts[len(parts)-1].To.AddDate(0, 0, 1).Equal(day) {
			parts[len(parts)-1].To = day
			continue
		}
		parts = append(parts, Part{Route: route, From: day, To: day})
	}
	return parts
}

// anonymousRevenueDimensions are few on purpose: with little traffic, a finer
// breakdown, such as country, device and hour, could show the amount of one order.
var anonymousRevenueDimensions = map[string]bool{"time": true, "channel": true}

func closedRoute(req Normalized) Route {
	if len(req.Filters) == 0 && len(req.Dimensions) <= 1 && allDimensions(req.Dimensions, rollupDimensions) && metricsSupported(req.Metrics, RouteRollup) {
		return RouteRollup
	}
	if allDimensions(req.Dimensions, visitorDimensions) && filterDimensions(req.Filters, visitorDimensions) && metricsSupported(req.Metrics, RouteVisitorDay) {
		return RouteVisitorDay
	}
	if allDimensions(req.Dimensions, cubeDimensions) && filterDimensions(req.Filters, cubeDimensions) && metricsSupported(req.Metrics, RouteCube) {
		return RouteCube
	}
	return RouteClosed
}

func allDimensions(dimensions []string, allowed map[string]bool) bool {
	for _, dimension := range dimensions {
		if !allowed[dimension] {
			return false
		}
	}
	return true
}

func filterDimensions(filters []api.Filter, allowed map[string]bool) bool {
	for _, filter := range filters {
		if !allowed[filter.Dimension] {
			return false
		}
	}
	return true
}

func metricsSupported(metrics []api.Metric, route Route) bool {
	for _, metric := range metrics {
		switch route {
		case RouteRollup, RouteCube:
			if metric == api.Events || metric == api.Conversions || metric == api.ConversionRate || isRevenueMetric(metric) {
				return false
			}
			if route == RouteCube && isPageMetric(metric) {
				return false
			}
		case RouteVisitorDay:
			if metric == api.ScrollDepth || metric == api.Events || metric == api.Conversions || metric == api.ConversionRate || isRevenueMetric(metric) || isPageMetric(metric) {
				return false
			}
		}
	}
	return true
}

// Engine executes normalized queries against the storage tiers.
type Engine struct {
	trackingMode privacy.Mode
	pathPolicy   privacy.PathPolicy
	pool         *pgxpool.Pool
	dict         *dict.Dict
	registry     sites.Registry
	goals        GoalLookup
	cache        *Cache
	closeMemo    *Cache
	forcedRoute  *Route
	now          func() time.Time
	rawMemo      *rawCoverageMemo
	limit        *querylimit.Limiter
	allClasses   bool                   // tests compare with a read of all retention classes
	asRemoved    time.Time              // see CompareReports
	asRemovedOwn bool                   // what the record of that day would have in own_day
	onPart       func(Normalized, Part) // counts reads in tests
	storedNames  bool                   // read the names of ids from the database, not from memory
}

// NewEngine constructs a query engine.
func NewEngine(pool *pgxpool.Pool, dictionary *dict.Dict, registry sites.Registry, definitions ...GoalLookup) *Engine {
	var lookup GoalLookup
	if len(definitions) > 0 {
		lookup = definitions[0]
	}
	engine := &Engine{pool: pool, dict: dictionary, registry: registry, goals: lookup, closeMemo: NewCache(1), now: time.Now, rawMemo: newRawCoverageMemo()}
	if pool != nil {
		engine.limit = querylimit.NewPlaces(pool.Config().MaxConns).Website(0)
	}
	return engine
}

// SetTrackingMode configures the restart-boundary policy before serving requests.
func (e *Engine) SetTrackingMode(mode privacy.Mode) { e.trackingMode = mode }

// SetClock replaces the wall clock used for "today", raw-retention windows and
// open-day boundaries. Call it before serving requests; nil restores time.Now.
func (e *Engine) SetClock(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	e.now = now
}

// SetPathPolicy configures immutable verified-path reads before serving.
func (e *Engine) SetPathPolicy(policy privacy.PathPolicy) { e.pathPolicy = policy }

// SetCache attaches the shared closed-range result cache. NewEngine keeps its
// existing signature so tests and embedders may opt in explicitly.
func (e *Engine) SetCache(cache *Cache) {
	if e == nil {
		return
	}
	e.cache = cache
	if cache != nil {
		e.closeMemo = cache
	}
}

// InvalidateSite forces the next request for siteID to reload close metadata.
func (e *Engine) InvalidateSite(siteID int32) {
	if e == nil {
		return
	}
	e.closeMemo.InvalidateSite(siteID)
	e.rawMemo.invalidate(siteID)
	rawclass.For(e.pool).ForgetSite(siteID)
}

// WithForcedRoute returns a shallow test engine that reads the entire range
// from route. Production callers should use automatic planning.
func (e *Engine) WithForcedRoute(route Route) *Engine {
	clone := *e
	clone.forcedRoute = &route
	return &clone
}

type resultRow struct {
	dimensions []string
	sums       Sums
	imported   Sums
}

// Query runs a typed analytics query and returns finalized metric values.
func (e *Engine) Query(ctx context.Context, req api.QueryRequest) (api.QueryResponse, error) {
	if e != nil && e.trackingMode != privacy.Identified {
		if err := api.ValidateAnonymousQuery(req); err != nil {
			return api.QueryResponse{}, err
		}
	}
	if e == nil || e.pool == nil || e.registry == nil {
		return api.QueryResponse{}, errors.New("query engine is not configured")
	}
	site, ok := e.registry.Site(req.SiteId)
	if !ok {
		return api.QueryResponse{}, inputError(fmt.Sprintf("unknown site %d", req.SiteId))
	}
	// Before Normalize, whose advice for revenue does not help in this mode.
	if e.trackingMode != privacy.Identified && hasRevenueMetric(req.Metrics) && !allDimensions(copyValues(req.Dimensions), anonymousRevenueDimensions) {
		return api.QueryResponse{}, inputError("in anonymous tracking mode, total_revenue and average_revenue can be grouped only by time and channel")
	}
	now := time.Now()
	if e.now != nil {
		now = e.now()
	}
	if hasCohortFilter(filtersFrom(req.Filters)) {
		resolved, err := e.resolveCohortFilters(ctx, req.SiteId, filtersFrom(req.Filters))
		if err != nil {
			return api.QueryResponse{}, err
		}
		req.Filters = &resolved
	}
	normalized, problem := Normalize(req, site, now)
	if problem != nil {
		return api.QueryResponse{}, inputError(problemDetail(problem))
	}
	normalized.calendarSeries = api.CalendarSeries(ctx)
	if err := guardAppVisitors(normalized, site); err != nil {
		return api.QueryResponse{}, err
	}
	normalized.PGZone = postgresZone(ctx, e.pool, normalized.Location)
	if err := e.resolveGoalFilters(&normalized); err != nil {
		return api.QueryResponse{}, err
	}
	if containsDimension(normalized.Dimensions, "goal") {
		if err := e.resolveGoalBreakdown(&normalized); err != nil {
			return api.QueryResponse{}, err
		}
	}
	metadata, err := e.closeMetadata(ctx, normalized.SiteID)
	if err != nil {
		return api.QueryResponse{}, err
	}
	response, _, err := e.queryNormalized(ctx, req, site, normalized, now, metadata)
	if err != nil {
		return api.QueryResponse{}, err
	}
	response.Meta.CohortAvailableFrom, err = e.cohortStart(ctx, site, normalized.Filters)
	return response, err
}

// queryNormalized also says whether the answer is provisional: its notice about
// left-out events, or that of its comparison, is there only because the check
// did not finish.
func (e *Engine) queryNormalized(ctx context.Context, req api.QueryRequest, site sites.Site, normalized Normalized, now time.Time, metadata closeMetadata) (api.QueryResponse, bool, error) {
	if err := e.validateTrafficRange(ctx, normalized, site, now); err != nil {
		return api.QueryResponse{}, false, err
	}
	closedThrough := metadata.closedThrough(normalized.From, normalized.To)
	parts := metadata.plan(normalized)
	if e.forcedRoute != nil {
		parts = []Part{{Route: *e.forcedRoute, From: normalized.From, To: normalized.To}}
	}

	var cacheKey Key
	cacheable := e.cache != nil && e.forcedRoute == nil && cacheEligible(normalized, site, now, metadata) && metadata.settled(parts)
	if cacheable {
		cacheKey = e.resultKey(normalized, metadata, closedThrough, "response")
		if response, provisional, ok := e.cache.get(cacheKey); ok {
			response.Meta.Cached = true
			return response, provisional, nil
		}
	}
	if !cacheable {
		return e.executeNormalized(ctx, req, site, normalized, now, metadata, parts)
	}

	completed, err := e.cache.results.Do(ctx, e.limit, fmt.Sprintf("%x", cacheKey), queryTimeout, func(ctx context.Context) (any, error) {
		if response, provisional, ok := e.cache.get(cacheKey); ok {
			return cachedQueryResult{response: response, provisional: provisional, cached: true}, nil
		}
		response, provisional, queryErr := e.executeNormalized(ctx, req, site, normalized, now, metadata, parts)
		if queryErr != nil {
			return cachedQueryResult{}, queryErr
		}
		// The further pages of an export are read once and would push out the cards.
		if normalized.Cursor == nil {
			e.cache.put(cacheKey, response, provisional)
		}
		return cachedQueryResult{response: response, provisional: provisional}, nil
	})
	if err != nil {
		return api.QueryResponse{}, false, err
	}
	cached := completed.(cachedQueryResult)
	response := cloneResponse(cached.response)
	response.Meta.Cached = cached.cached
	return response, cached.provisional, nil
}

type cachedQueryResult struct {
	response    api.QueryResponse
	provisional bool
	cached      bool
}

// An explicit currency scopes every metric to matching events. Only the
// project's implicit currency needs a separate event query.
func splitRevenue(req Normalized) (traffic, revenue Normalized, split bool) {
	if !hasRevenueMetric(req.Metrics) || onlyRevenueMetrics(req.Metrics) || filterHasDimension(req.Filters, "revenue_currency") {
		return req, Normalized{}, false
	}
	traffic, revenue = req, req
	traffic.Metrics, revenue.Metrics = nil, nil
	for _, metric := range req.Metrics {
		if isRevenueMetric(metric) {
			revenue.Metrics = append(revenue.Metrics, metric)
		} else {
			traffic.Metrics = append(traffic.Metrics, metric)
		}
	}
	traffic.RevenueCurrency = ""
	traffic.EventAttribution = needsEventAttribution(traffic.Dimensions, traffic.Filters, traffic.Metrics)
	revenue.Filters = append(slices.Clip(req.Filters), currencyFilter(req.RevenueCurrency))
	return traffic, revenue, true
}

type aggregates struct {
	rows             []resultRow
	total, imported  Sums
	sources          []string
	importedIncluded bool
}

func (a *aggregates) includeRevenue(amounts aggregates) {
	// Custom event queries populate both sets of counters, even when only
	// one was requested. Keep each set from its own query before mergeRows.
	for i := range a.rows {
		a.rows[i].sums.RevenueMicros = 0
		a.rows[i].sums.RevenueEvents = 0
	}
	for i, row := range amounts.rows {
		amounts.rows[i].sums = Sums{RevenueMicros: row.sums.RevenueMicros, RevenueEvents: row.sums.RevenueEvents}
	}
	a.rows = append(a.rows, amounts.rows...)
	a.total.RevenueMicros = amounts.total.RevenueMicros
	a.total.RevenueEvents = amounts.total.RevenueEvents
	for _, source := range amounts.sources {
		if !containsStringValue(a.sources, source) {
			a.sources = append(a.sources, source)
		}
	}
}

func (e *Engine) queryAggregates(ctx context.Context, normalized Normalized, parts []Part, reads *partReads) (aggregates, error) {
	rows, sources, err := e.queryParts(ctx, normalized, parts, reads)
	if err != nil {
		return aggregates{}, err
	}
	importsAvailable := false
	var firstNative *time.Time
	if importedQueryEligible(normalized) {
		importsAvailable, err = e.importedDaysExist(ctx, normalized)
		if err != nil {
			return aggregates{}, err
		}
		if importsAvailable {
			firstNative, err = e.firstNativeDay(ctx, normalized.SiteID, normalized.classes)
			if err != nil {
				return aggregates{}, err
			}
		}
	}
	importedRows, importedIncluded, err := e.queryImported(ctx, normalized, firstNative, importsAvailable)
	if err != nil {
		return aggregates{}, err
	}
	rows = append(rows, importedRows...)
	if importedIncluded {
		sources = append(sources, "imported")
	}
	goalConversionTotal := int64(0)
	if len(normalized.Dimensions) == 1 && normalized.Dimensions[0] == "goal" {
		visible := rows[:0]
		for _, row := range rows {
			if len(row.dimensions) == 1 && row.dimensions[0] == goalConversionTotalRow {
				goalConversionTotal += row.sums.Converted
				continue
			}
			visible = append(visible, row)
		}
		rows = visible
	}
	totalSums, totalImported := Sums{}, Sums{}
	if len(normalized.Dimensions) == 0 || hasPageMetric(normalized.Metrics) {
		for _, row := range rows {
			totalSums.add(row.sums)
			totalImported.add(row.imported)
		}
	} else {
		totalReq := normalized
		totalReq.Dimensions = nil
		if len(normalized.Dimensions) == 1 && normalized.Dimensions[0] == "goal" {
			// Goal rows are event-derived, but their dashboard denominator is the
			// filtered session population rather than event-attributed sessions.
			totalReq.EventAttribution = false
		}
		totalRows, _, queryErr := e.queryParts(ctx, totalReq, parts, reads)
		if queryErr != nil {
			return aggregates{}, queryErr
		}
		for _, row := range totalRows {
			totalSums.add(row.sums)
		}
		importedTotals, totalsIncluded, queryErr := e.queryImported(ctx, totalReq, firstNative, importsAvailable)
		if queryErr != nil {
			return aggregates{}, queryErr
		}
		for _, row := range importedTotals {
			totalImported.add(row.imported)
		}
		importedIncluded = importedIncluded || totalsIncluded
	}
	if len(normalized.Dimensions) == 1 && normalized.Dimensions[0] == "goal" {
		// Visits and visitors remain the whole-site denominators returned by the
		// dimensionless totals query. Conversions count each matching session
		// once even when it satisfies several saved goals.
		totalSums.Converted = goalConversionTotal
	}
	if importedIncluded && !containsStringValue(sources, "imported") {
		sources = append(sources, "imported")
	}

	return aggregates{rows: rows, total: totalSums, imported: totalImported, sources: sources, importedIncluded: importedIncluded}, nil
}

func (e *Engine) executeNormalized(ctx context.Context, req api.QueryRequest, site sites.Site, normalized Normalized, now time.Time, metadata closeMetadata, parts []Part) (api.QueryResponse, bool, error) {
	var err error
	if normalized.classes, err = e.rawClasses(ctx, site); err != nil {
		return api.QueryResponse{}, false, err
	}
	if e.trackingMode != privacy.Identified && api.IsVerifiedPathQuery(req) {
		response, err := e.queryVerifiedPaths(ctx, req, site, normalized, now, metadata)
		return response, false, err
	}
	traffic, revenue, split := splitRevenue(normalized)
	trafficParts := parts
	if split && e.forcedRoute == nil {
		trafficParts = metadata.plan(traffic)
	}
	reads := partReads{metadata: metadata, checkNotice: normalized.EventAttribution}
	result, err := e.queryAggregates(ctx, traffic, trafficParts, &reads)
	if err != nil {
		return api.QueryResponse{}, false, err
	}
	attribution := traffic
	if split {
		amounts, err := e.queryAggregates(ctx, revenue, parts, &reads)
		if err != nil {
			return api.QueryResponse{}, false, err
		}
		result.includeRevenue(amounts)
		if !traffic.EventAttribution {
			attribution = revenue
		}
	}
	rows := result.rows
	if e.trackingMode != privacy.Identified {
		for i := range rows {
			for j, dimension := range normalized.Dimensions {
				rows[i].dimensions[j], _ = api.CanonicalAnonymousDimension(dimension, rows[i].dimensions[j])
			}
		}
	}
	rows = mergeRows(rows)
	sortResultRows(rows, normalized)
	offset, err := cursorOffset(normalized.Cursor)
	if err != nil {
		return api.QueryResponse{}, false, err
	}
	if offset > len(rows) {
		offset = len(rows)
	}
	rows = rows[offset:]
	var nextCursor *string
	if len(rows) > normalized.Limit {
		next := base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset + normalized.Limit)))
		nextCursor = &next
		rows = rows[:normalized.Limit]
	}
	response := api.QueryResponse{
		Columns:    append(append([]string(nil), normalized.Dimensions...), metricNames(normalized.Metrics)...),
		Rows:       make([]map[string]interface{}, 0, len(rows)),
		Totals:     finalMetrics(normalized.Metrics, result.total, result.imported, nil),
		Meta:       api.QueryMeta{SourcesUsed: result.sources, Cached: false, ImportedIncluded: result.importedIncluded},
		NextCursor: nextCursor,
	}
	for _, row := range rows {
		item := make(map[string]interface{}, len(normalized.Dimensions)+len(normalized.Metrics))
		for i, dimension := range normalized.Dimensions {
			item[dimension] = row.dimensions[i]
		}
		for metric, value := range finalMetrics(normalized.Metrics, row.sums, row.imported, normalized.Dimensions) {
			item[metric] = value
		}
		response.Rows = append(response.Rows, item)
	}
	grouped, err := e.namesGrouped(ctx, traffic, trafficParts)
	if err == nil && split && !grouped {
		grouped, err = e.namesGrouped(ctx, revenue, parts)
	}
	if err != nil {
		return api.QueryResponse{}, false, err
	}
	if grouped {
		response.Meta.NamesGrouped = &grouped
	}
	comparisonProvisional := false
	if normalized.Compare != nil {
		if comparisonProvisional, err = e.addComparison(ctx, req, site, normalized, now, metadata, &response); err != nil {
			return api.QueryResponse{}, false, err
		}
	}
	// The check for the notice comes last: the report can do without it, but not
	// without the reads above.
	var provisional bool
	response.Meta.EventAttribution, provisional, err = e.eventAttributionMeta(ctx, attribution, parts)
	if err != nil {
		return api.QueryResponse{}, false, err
	}
	if !provisional && !comparisonProvisional {
		for _, entry := range reads.pending {
			e.cache.storePart(entry, metadata.generation)
		}
	}
	return response, provisional || comparisonProvisional, nil
}

// addComparison answers the request for the period to compare with. It also says
// whether that answer is provisional (see queryNormalized).
func (e *Engine) addComparison(ctx context.Context, req api.QueryRequest, site sites.Site, normalized Normalized, now time.Time, metadata closeMetadata, response *api.QueryResponse) (bool, error) {
	comparisonFrom, comparisonTo := comparisonRange(normalized.From, normalized.To, *normalized.Compare)
	var skipDay time.Time
	if normalized.calendarSeries {
		if normalized.From.Month() == time.February && normalized.From.Day() == 29 {
			if normalized.From.Equal(normalized.To) {
				response.Comparison = &api.ComparisonResult{
					DateRange: api.DateRange{From: openapi_types.Date{Time: comparisonFrom}, To: openapi_types.Date{Time: comparisonTo}},
					Totals:    map[string]float64{},
				}
				return false, nil
			}
			comparisonFrom = comparisonFrom.AddDate(0, 0, 1)
		}
		for year := comparisonFrom.Year(); year <= comparisonTo.Year(); year++ {
			leap := time.Date(year, time.February, 29, 0, 0, 0, 0, time.UTC)
			if leap.Day() == 29 && !leap.Before(comparisonFrom) && !leap.After(comparisonTo) {
				skipDay = leap
			}
		}
	}
	comparisonRequest := req
	comparisonRequest.Period = nil
	comparisonRequest.Compare = nil
	comparisonRequest.CompareUntil = nil
	comparisonRequest.DateRange = &api.DateRange{
		From: openapi_types.Date{Time: comparisonFrom},
		To:   openapi_types.Date{Time: comparisonTo},
	}
	comparisonNormalized, problem := normalizeQuery(comparisonRequest, site, now, skipDay)
	if problem != nil {
		return false, inputError(problemDetail(problem))
	}
	if err := e.resolveGoalFilters(&comparisonNormalized); err != nil {
		return false, err
	}
	if containsDimension(comparisonNormalized.Dimensions, "goal") {
		if err := e.resolveGoalBreakdown(&comparisonNormalized); err != nil {
			return false, err
		}
	}
	comparisonNormalized.classes = normalized.classes
	comparisonNormalized.cut = comparisonCut(normalized, site, comparisonTo, now)
	var comparisonErr error
	if !comparisonNormalized.cut.IsZero() {
		comparisonErr = e.requireCutDay(ctx, comparisonNormalized, site)
		if comparisonErr == nil {
			comparisonNormalized.cutSince, comparisonErr = e.firstEventOf(ctx, comparisonNormalized)
		}
	}
	var comparisonResponse api.QueryResponse
	var provisional bool
	if comparisonErr == nil {
		comparisonResponse, provisional, comparisonErr = e.queryNormalized(ctx, comparisonRequest, site, comparisonNormalized, now, metadata)
	}
	var refused *api.RawRangeError
	if errors.As(comparisonErr, &refused) {
		// The requested range itself is complete: answer it, and say why
		// there is nothing to compare it with.
		response.Meta.ComparisonAvailableFrom = &openapi_types.Date{Time: refused.AvailableFrom}
		return false, nil
	}
	if comparisonErr != nil {
		return false, comparisonErr
	}
	response.Comparison = &api.ComparisonResult{
		EventAttribution: comparisonResponse.Meta.EventAttribution,
		DateRange:        *comparisonRequest.DateRange,
		Rows:             comparisonResponse.Rows,
		Totals:           comparisonResponse.Totals,
	}
	if comparisonResponse.Meta.NamesGrouped != nil {
		response.Meta.NamesGrouped = comparisonResponse.Meta.NamesGrouped
	}
	if !comparisonNormalized.cut.IsZero() {
		response.Comparison.Until = &comparisonNormalized.cut
	}
	return provisional, nil
}

// rawOnlyDimensions need the time of day, which only raw rows have.
var rawOnlyDimensions = []string{"hour", "weekday", "hour_of_day"}

func (e *Engine) validateTrafficRange(ctx context.Context, req Normalized, site sites.Site, now time.Time) error {
	if !containsAny(req.Dimensions, rawOnlyDimensions...) {
		return nil
	}
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	if containsAny(req.Dimensions, "weekday", "hour_of_day") && req.To.After(civilDate(now.In(location))) {
		return inputError("date_range.to must not be after today in the site's timezone")
	}
	return e.requireRawRange(ctx, site, req.From)
}

// noticeTimeout is what each statement of the check for the notice about left-out
// events may take. The wait for a place does not count: it says how busy the
// server is, not how long the check takes. The wait ends shortly before the
// request would be refused, so that the finished report is answered.
var noticeTimeout = 2 * time.Second

// eventAttributionMeta says whether the answer leaves out events of closed days
// that were stored before events kept their own source. When the check cannot
// tell in time, it says so to be on the safe side: the report itself is done and
// must not fail for a notice. Such an answer is provisional. Only the end of ctx
// is an error.
func (e *Engine) eventAttributionMeta(ctx context.Context, req Normalized, parts []Part) (meta *api.QueryEventAttribution, provisional bool, err error) {
	if !req.EventAttribution {
		return nil, false, nil
	}
	meta = &api.QueryEventAttribution{
		Basis:    api.QueryEventAttributionBasisEvent,
		Coverage: api.QueryEventAttributionCoverageExact,
	}
	complete, err := e.nothingLeftOut(querylimit.Optional(ctx), req, parts)
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if err != nil {
		slog.WarnContext(ctx, "check for events without attribution did not finish", "site_id", req.SiteID, "err", err)
	}
	if err != nil || !complete {
		meta.Coverage = api.QueryEventAttributionCoverageAvailableOnly
		meta.LegacyExcluded = true
	}
	return meta, err != nil, nil
}

var errLeftOut = errors.New("an event is left out")

// nothingLeftOut reads the closed days in pieces, as the report does, and stops
// at the first event that the report leaves out.
func (e *Engine) nothingLeftOut(ctx context.Context, req Normalized, parts []Part) (bool, error) {
	var chunks []Part
	for _, part := range parts {
		if part.Route == RouteHot {
			continue
		}
		for _, dates := range splitDateRange(part.From, part.To, 8) {
			chunks = append(chunks, Part{Route: part.Route, From: dates[0], To: dates[1]})
		}
	}
	if len(chunks) == 0 {
		return true, nil
	}
	check := func(ctx context.Context, chunk Part) error {
		build := buildUnattributedSQL
		if chunk.Route == RouteDetailTotals {
			build = buildLeftOutSQL
		}
		querySQL, args, err := build(req, chunk)
		if err != nil {
			return err
		}
		leftOut := false
		if err := e.limit.Run(ctx, e.pool, min(queryTimeout, noticeTimeout), func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, querySQL, args...).Scan(&leftOut)
		}); err != nil {
			return fmt.Errorf("query events without attribution: %w", err)
		}
		if leftOut {
			return errLeftOut
		}
		return nil
	}
	// Such events are from before an update, so the oldest days nearly always have
	// one if there is any. Read alone, they save the start and stop of the others.
	err := check(ctx, chunks[0])
	if err == nil {
		group, groupCtx := errgroup.WithContext(ctx)
		for _, chunk := range chunks[1:] {
			group.Go(func() error { return check(groupCtx, chunk) })
		}
		err = group.Wait()
	}
	if errors.Is(err, errLeftOut) {
		return false, nil
	}
	return err == nil, err
}

func cacheEligible(req Normalized, site sites.Site, now time.Time, metadata closeMetadata) bool {
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	today := civilDate(now.In(location))
	if hasCohortFilter(req.Filters) {
		// Membership moves with the clock and with edits to the saved cohort.
		return false
	}
	if !req.To.Before(today) || !metadata.settled(metadata.plan(req)) {
		return false
	}
	if req.Compare == nil {
		return true
	}
	from, to := comparisonRange(req.From, req.To, *req.Compare)
	comparison := req
	comparison.From, comparison.To = from, to
	return to.Before(today) && metadata.settled(metadata.plan(comparison))
}

// A cut reconstructs visits from events up to a fixed instant. Whole raw
// sessions can still grow after their starting day closes.
func (m closeMetadata) settled(parts []Part) bool {
	for _, part := range parts {
		if part.Route != RouteHot {
			continue
		}
		if _, closed := m.closed[part.To]; part.Until.IsZero() || !closed {
			return false
		}
	}
	return len(parts) > 0
}

func normalizedCacheQuery(req Normalized) string {
	encoded, _ := json.Marshal(struct {
		Classes            []int16
		EventAttribution   bool
		SQLZone            string
		OwnRows            []string
		CalendarSeries     bool
		SkipDay            time.Time
		From, To, Timezone string
		Cut                time.Time
		Metrics            []api.Metric
		Dimensions         []string
		Filters            []api.Filter
		OrderBy            []api.OrderBy
		Limit              int
		Cursor             *string
		Compare            *api.QueryRequestCompare
		IncludeImported    bool
		GoalDefinitions    any
		RevenueCurrency    string
	}{
		Classes: req.classes, EventAttribution: req.EventAttribution, SQLZone: req.SQLZone(), OwnRows: req.ownRows,
		CalendarSeries: req.calendarSeries, SkipDay: req.skipDay,
		From: req.From.Format(time.DateOnly), To: req.To.Format(time.DateOnly), Timezone: req.Location.String(),
		Cut:     req.cut,
		Metrics: req.Metrics, Dimensions: req.Dimensions, Filters: req.Filters, OrderBy: req.OrderBy,
		Limit: req.Limit, Cursor: req.Cursor, Compare: req.Compare, IncludeImported: req.IncludeImported,
		GoalDefinitions: req.GoalDefinitions,
		RevenueCurrency: req.RevenueCurrency,
	})
	return string(encoded)
}

func comparisonRange(from, to time.Time, compare api.QueryRequestCompare) (time.Time, time.Time) {
	if compare == api.PreviousYear {
		return previousYearDay(from), previousYearDay(to)
	}
	days := daysInclusive(from, to)
	previousTo := from.AddDate(0, 0, -1)
	return previousTo.AddDate(0, 0, 1-days), previousTo
}

func previousYearDay(day time.Time) time.Time {
	year := day.Year() - 1
	lastDay := time.Date(year, day.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(year, day.Month(), min(day.Day(), lastDay), 0, 0, 0, 0, time.UTC)
}

func containsStringValue(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func (e *Engine) queryParts(ctx context.Context, req Normalized, parts []Part, reads *partReads) ([]resultRow, []string, error) {
	var rows []resultRow
	var sources []string
	seen := make(map[string]bool)
	for _, part := range parts {
		partRows, err := e.cachedPart(ctx, req, part, reads)
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, partRows...)
		source := part.Route.String()
		if !seen[source] {
			seen[source] = true
			sources = append(sources, source)
		}
	}
	return rows, sources, nil
}

func (e *Engine) queryPart(ctx context.Context, req Normalized, part Part) ([]resultRow, error) {
	if e.onPart != nil {
		e.onPart(req, part)
	}
	if part.Route == RouteDetailTotals {
		return e.queryDetailTotals(ctx, req, part)
	}
	if hasRevenueMetric(req.Metrics) && containsDimension(req.Dimensions, "goal") {
		return e.queryGoalRevenue(ctx, req, part)
	}
	switch part.Route {
	case RouteRollup:
		return e.queryRollup(ctx, req, part)
	case RouteVisitorDay:
		return e.queryVisitorDay(ctx, req, part)
	case RouteCube:
		return e.queryCube(ctx, req, part)
	case RouteClosed:
		return e.queryClosed(ctx, req, part)
	case RouteHot:
		return e.queryHot(ctx, req, part)
	default:
		return nil, fmt.Errorf("unknown query route %d", part.Route)
	}
}

func (e *Engine) closedThrough(ctx context.Context, siteID int32, from, to time.Time) (time.Time, error) {
	metadata, err := e.closeMetadata(ctx, siteID)
	if err != nil {
		return time.Time{}, fmt.Errorf("query closed-through day: %w", err)
	}
	return metadata.closedThrough(from, to), nil
}

func mergeRows(rows []resultRow) []resultRow {
	merged := make(map[string]*resultRow, len(rows))
	order := make([]string, 0, len(rows))
	for _, row := range rows {
		key := strings.Join(row.dimensions, "\x00")
		current := merged[key]
		if current == nil {
			copyRow := resultRow{dimensions: append([]string(nil), row.dimensions...)}
			current = &copyRow
			merged[key] = current
			order = append(order, key)
		}
		current.sums.add(row.sums)
		current.imported.add(row.imported)
	}
	result := make([]resultRow, 0, len(merged))
	for _, key := range order {
		result = append(result, *merged[key])
	}
	return result
}

func sortResultRows(rows []resultRow, req Normalized) {
	sort.SliceStable(rows, func(i, j int) bool {
		for _, order := range req.OrderBy {
			left, right, numeric := orderValues(rows[i], rows[j], req, order.Column)
			ascending := order.Direction != nil && *order.Direction == api.Asc
			if left != right {
				if !numeric {
					if ascending {
						return left < right
					}
					return left > right
				}
				leftNumber, _ := strconv.ParseFloat(left, 64)
				rightNumber, _ := strconv.ParseFloat(right, 64)
				if ascending {
					return leftNumber < rightNumber
				}
				return leftNumber > rightNumber
			}
		}
		if len(req.Metrics) > 0 {
			left := finalMetric(req.Metrics[0], rows[i].sums, rows[i].imported, req.Dimensions)
			right := finalMetric(req.Metrics[0], rows[j].sums, rows[j].imported, req.Dimensions)
			if left != right {
				return left > right
			}
		}
		return strings.Join(rows[i].dimensions, "\x00") < strings.Join(rows[j].dimensions, "\x00")
	})
}

func orderValues(left, right resultRow, req Normalized, column string) (string, string, bool) {
	for _, metric := range req.Metrics {
		if string(metric) == column {
			return strconv.FormatFloat(finalMetric(metric, left.sums, left.imported, req.Dimensions), 'g', -1, 64), strconv.FormatFloat(finalMetric(metric, right.sums, right.imported, req.Dimensions), 'g', -1, 64), true
		}
	}
	for i, dimension := range req.Dimensions {
		if dimension == column && i < len(left.dimensions) && i < len(right.dimensions) {
			return left.dimensions[i], right.dimensions[i], false
		}
	}
	return "", "", false
}

func cursorOffset(cursor *string) (int, error) {
	if cursor == nil || *cursor == "" {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(*cursor)
	if err != nil {
		return 0, inputError("invalid query cursor")
	}
	offset, err := strconv.Atoi(string(decoded))
	if err != nil || offset < 0 {
		return 0, inputError("invalid query cursor")
	}
	return offset, nil
}

func finalMetrics(metrics []api.Metric, sums, imported Sums, dimensions []string) map[string]float64 {
	result := make(map[string]float64, len(metrics))
	for _, metric := range metrics {
		result[string(metric)] = finalMetric(metric, sums, imported, dimensions)
	}
	return result
}

func finalMetric(metric api.Metric, sums, imported Sums, dimensions []string) float64 {
	if metricSupportsImported(metric, dimensions) {
		sums.add(imported)
	}
	return Metric(metric).Final(sums)
}

func metricSupportsImported(metric api.Metric, dimensions []string) bool {
	switch metric {
	case api.Visitors, api.Visits, api.Pageviews, api.ViewsPerVisit, api.BounceRate, api.VisitDuration:
		return true
	case api.Events:
		return len(dimensions) == 1 && dimensions[0] != "time"
	default:
		return false
	}
}

func metricNames(metrics []api.Metric) []string {
	result := make([]string, len(metrics))
	for i, metric := range metrics {
		result[i] = string(metric)
	}
	return result
}

// addMicros adds two amounts of at least zero, up to the largest number that
// fits. The SQL limits its sums in the same way.
func addMicros(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (s *Sums) add(other Sums) {
	s.Visitors += other.Visitors
	s.Visits += other.Visits
	s.Pageviews += other.Pageviews
	s.Bounces += other.Bounces
	s.DurationMS += other.DurationMS
	s.EngagementMS += other.EngagementMS
	s.Exits += other.Exits
	s.EngagedN += other.EngagedN
	s.ScrollSum += other.ScrollSum
	s.ScrollN += other.ScrollN
	s.Events += other.Events
	s.Converted += other.Converted
	s.RevenueMicros = addMicros(s.RevenueMicros, other.RevenueMicros)
	s.RevenueEvents += other.RevenueEvents
}

func isPageMetric(metric api.Metric) bool {
	return metric == api.Metric(ExitRate) || metric == api.Metric(TimeOnPage)
}

func hasPageMetric(metrics []api.Metric) bool {
	for _, metric := range metrics {
		if isPageMetric(metric) {
			return true
		}
	}
	return false
}

func isRevenueMetric(metric api.Metric) bool {
	return metric == api.TotalRevenue || metric == api.AverageRevenue
}

func hasRevenueMetric(metrics []api.Metric) bool {
	for _, metric := range metrics {
		if isRevenueMetric(metric) {
			return true
		}
	}
	return false
}

// inputError is an error the caller can fix by changing the request.
func inputError(detail string) error { return &api.QueryInputError{Detail: detail} }

// dimensionUnavailable rejects a dimension or filter that the stored rows of the
// requested days cannot answer, such as an hour filter for completed days.
func dimensionUnavailable(dimension string) error {
	return inputError(fmt.Sprintf("dimension %q is not available for this combination of metrics, filters and dates", dimension))
}

func problemDetail(problem *api.Problem) string {
	if problem.Detail != nil {
		return *problem.Detail
	}
	return problem.Title
}

func (route Route) String() string {
	switch route {
	case RouteRollup:
		return "rollup"
	case RouteVisitorDay:
		return "visitor_day"
	case RouteCube:
		return "cube_day"
	case RouteClosed:
		return "closed"
	case RouteHot:
		return "hot"
	case RouteDetailTotals:
		return "detail_totals"
	default:
		return "unknown"
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// guardAppVisitors rejects range visitors on app sites: the web engine sums
// daily identities, which is not a unique-install count across days.
func guardAppVisitors(req Normalized, site sites.Site) error {
	if site.Kind != sites.KindApp || !req.From.Before(req.To) {
		return nil
	}
	for _, metric := range req.Metrics {
		if metric == api.Visitors {
			return inputError("visitors over a range is not unique for apps; use /app/product/active-users")
		}
	}
	return nil
}
