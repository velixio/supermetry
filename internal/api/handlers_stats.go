package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/httpjson"
	"supermetry/internal/localday"
	"supermetry/internal/querylimit"
	"supermetry/internal/realtime"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

type statsRange struct {
	from, to time.Time
	fromText string
	toText   string
}

const maxHourlyTimeseriesDays = 30

// MaxStatsRangeDays is the inclusive query window used by period=all.
const MaxStatsRangeDays = 366

func (h *handlers) statsSummary(w http.ResponseWriter, r *http.Request) {
	h.runStats(w, r, "summary", []Metric{Visitors, Visits, Pageviews, BounceRate, VisitDuration}, nil, "")
}

func (h *handlers) statsTimeseries(w http.ResponseWriter, r *http.Request) {
	interval := r.URL.Query().Get("interval")
	if interval == "" {
		interval = "day"
	}
	if interval != "hour" && interval != "day" && interval != "week" && interval != "month" {
		writeProblem(w, badRequest("interval must be hour, day, week, or month"))
		return
	}
	dimension := "time"
	if interval == "hour" {
		dimension = "hour"
	}
	h.runStats(w, r, "timeseries", []Metric{Visitors, Visits, Pageviews}, []string{dimension}, interval)
}

func (h *handlers) statsBreakdown(w http.ResponseWriter, r *http.Request) {
	dimensions, problem := parseStatsDimensions(r.URL.Query()["dimension"])
	if problem != nil {
		writeProblem(w, *problem)
		return
	}
	if len(dimensions) == 0 {
		writeProblem(w, badRequest("dimension is required"))
		return
	}
	h.runStats(w, r, "breakdown", []Metric{Visitors, Pageviews}, dimensions, "")
}

func parseStatsDimensions(values []string) ([]string, *Problem) {
	dimensions := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			dimension := strings.TrimSpace(part)
			if dimension == "" {
				problem := badRequest("dimension must not contain empty values")
				return nil, &problem
			}
			if _, duplicate := seen[dimension]; duplicate {
				problem := badRequest("dimension must not contain duplicates")
				return nil, &problem
			}
			seen[dimension] = struct{}{}
			dimensions = append(dimensions, dimension)
		}
	}
	return dimensions, nil
}

type calendarSeriesKey struct{}

// CalendarSeries distinguishes calendar-matched time series from whole-range comparisons.
func CalendarSeries(ctx context.Context) bool {
	return ctx.Value(calendarSeriesKey{}) == true
}

func (h *handlers) runStats(w http.ResponseWriter, r *http.Request, endpoint string, defaults []Metric, dimensions []string, interval string) {
	if h.query == nil {
		writeInternal(w, r, errNotConfigured("query"))
		return
	}
	request, dateRange, all, problem := h.statsQuery(r, defaults, dimensions, interval != "")
	if problem != nil {
		writeProblem(w, *problem)
		return
	}
	if interval == "hour" && (dateRange.from.IsZero() || dateRange.to.Sub(dateRange.from) >= maxHourlyTimeseriesDays*24*time.Hour) {
		writeProblem(w, badRequest("hour interval is limited to 30 days"))
		return
	}
	if !authorizeRequest(w, r, request.SiteId, "stats:read") {
		return
	}
	filename := csvFilename(csvSite(r, request.SiteId), endpoint, dateRange.fromText, dateRange.toText)
	if all {
		if interval == "" {
			streamQueryCSV(w, r, h.query, request, filename)
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		r = r.WithContext(querylimit.Patient(r.Context()))
	}
	year := request.Compare != nil && *request.Compare == PreviousYear
	if year {
		r = r.WithContext(context.WithValue(r.Context(), calendarSeriesKey{}, true))
	}
	var response QueryResponse
	var err error
	if interval != "" {
		response, err = queryAllPages(r, h.query, request)
	} else {
		response, err = h.query.Query(r.Context(), request)
	}
	if err != nil {
		writeQueryError(w, r, err)
		return
	}
	exact := (interval == "week" || interval == "month") && needsExactBuckets(request.Metrics)
	if year && !exact && response.Comparison != nil {
		before := response.Comparison
		response.Comparison = nil
		alignCalendarDays(before, dateRange, interval)
		response = normalizeSeries(response, request.Metrics, dateRange, interval)
		before.Rows = normalizeSeries(QueryResponse{Rows: before.Rows}, request.Metrics, dateRange, interval).Rows
		response.Comparison = before
	} else if exact {
		response, err = exactBucketTimeseries(r, h.query, request, response, dateRange, interval)
		if err != nil {
			writeQueryError(w, r, err)
			return
		}
	} else if interval != "" {
		response = normalizeSeries(response, request.Metrics, dateRange, interval)
	}
	if interval != "" {
		now := time.Now
		if h.now != nil {
			now = h.now
		}
		// Only the current series reaches into the future; the comparison range is in the past.
		location := siteLocation(r, request.SiteId)
		if request.Timezone != nil {
			if requested, err := time.LoadLocation(*request.Timezone); err == nil {
				location = requested
			}
		}
		blankFutureBuckets(response.Rows, request.Metrics, interval, now(), location)
		if year {
			finishCalendarSeries(&response, request.Metrics, dateRange, interval, wantsCSV(r))
		}
	}
	if all {
		w.Header().Set("X-Supermetry-Row-Limit", strconv.Itoa(csvMaxRows))
	}
	writeQueryResponse(w, r, response, filename)
}

func normalizeSeries(response QueryResponse, metrics []Metric, dates statsRange, interval string) QueryResponse {
	if interval == "hour" {
		return normalizeHourlyTimeseries(response, metrics, dates)
	}
	return normalizeTimeseries(response, metrics, dates, interval)
}

// Move days before grouping so last year's weekdays cannot change this year's week boundaries.
func alignCalendarDays(comparison *ComparisonResult, dates statsRange, interval string) {
	key := "time"
	if interval == "hour" {
		key = "hour"
	}
	rows := comparison.Rows[:0]
	for _, row := range comparison.Rows {
		label, _ := row[key].(string)
		if label == "" {
			label, _ = row["time"].(string)
		}
		if len(label) < 10 {
			continue
		}
		day, err := time.Parse(time.DateOnly, label[:10])
		if err != nil || day.Month() == time.February && day.Day() == 29 {
			continue
		}
		day = day.AddDate(1, 0, 0)
		if day.Before(dates.from) || day.After(dates.to) {
			continue
		}
		row[key] = day.Format(time.DateOnly) + label[10:]
		rows = append(rows, row)
	}
	comparison.Rows = rows
}

func finishCalendarSeries(response *QueryResponse, metrics []Metric, dates statsRange, interval string, csv bool) {
	if csv {
		for _, metric := range metrics {
			response.Columns = append(response.Columns, "previous_year_"+string(metric))
		}
	}
	if response.Comparison == nil {
		return
	}
	// A partial week or month can consist solely of February 29.
	matched := make(map[string]bool)
	for day := dates.from; !day.After(dates.to); day = day.AddDate(0, 0, 1) {
		if day.Month() != time.February || day.Day() != 29 {
			matched[bucketLabel(day, interval)] = true
		}
	}
	for i, before := range response.Comparison.Rows {
		label := before["time"].(string)
		for _, metric := range metrics {
			if !matched[label[:10]] {
				before[string(metric)] = nil
			}
			if csv {
				response.Rows[i]["previous_year_"+string(metric)] = before[string(metric)]
			}
		}
	}
}

func needsExactBuckets(metrics []Metric) bool {
	for _, metric := range metrics {
		switch metric {
		case ViewsPerVisit, BounceRate, VisitDuration, EngagementTime, ScrollDepth, ConversionRate, AverageRevenue:
			return true
		}
	}
	return false
}

func exactBucketTimeseries(r *http.Request, service queryService, request QueryRequest, response QueryResponse, dateRange statsRange, interval string) (QueryResponse, error) {
	if CalendarSeries(r.Context()) && response.Comparison != nil {
		response.Comparison.Rows = nil
		rows, err := queryMetricBuckets(r, service, request, dateRange, interval, response.Comparison)
		response.Rows = rows
		return response, err
	}
	rows, err := queryMetricBuckets(r, service, request, dateRange, interval, nil)
	if err != nil {
		return QueryResponse{}, err
	}
	response.Rows = rows
	if response.Comparison != nil {
		comparisonRange := statsRange{
			from: response.Comparison.DateRange.From.Time,
			to:   response.Comparison.DateRange.To.Time,
		}
		comparisonRows, queryErr := queryMetricBuckets(r, service, request, comparisonRange, interval, nil)
		if queryErr != nil {
			return QueryResponse{}, queryErr
		}
		for index := range comparisonRows {
			if index < len(rows) {
				comparisonRows[index]["time"] = rows[index]["time"]
			}
		}
		response.Comparison.Rows = comparisonRows
	}
	return response, nil
}

func queryMetricBuckets(r *http.Request, service queryService, request QueryRequest, dateRange statsRange, interval string, calendar *ComparisonResult) ([]map[string]any, error) {
	emptyDimensions := []string{}
	request.Dimensions = &emptyDimensions
	request.Period = nil
	if calendar == nil {
		request.Compare = nil
	}
	request.Cursor = nil
	request.Limit = nil
	rows := make([]map[string]any, 0)
	for bucket := bucketDay(dateRange.from, interval); !bucket.After(dateRange.to); bucket = nextBucket(bucket, interval) {
		from := bucket
		if from.Before(dateRange.from) {
			from = dateRange.from
		}
		to := nextBucket(bucket, interval).AddDate(0, 0, -1)
		if to.After(dateRange.to) {
			to = dateRange.to
		}
		request.DateRange = &DateRange{
			From: openapi_types.Date{Time: from},
			To:   openapi_types.Date{Time: to},
		}
		result, err := service.Query(r.Context(), request)
		if err != nil {
			return nil, err
		}
		row := make(map[string]any, len(request.Metrics)+1)
		row["time"] = bucketLabel(bucket, interval)
		for _, metric := range request.Metrics {
			row[string(metric)] = result.Totals[string(metric)]
		}
		rows = append(rows, row)
		if calendar != nil {
			before := map[string]any{"time": row["time"]}
			for _, metric := range request.Metrics {
				if result.Comparison != nil {
					before[string(metric)] = result.Comparison.Totals[string(metric)]
				}
			}
			calendar.Rows = append(calendar.Rows, before)
		}
	}
	return rows, nil
}

func queryAllPages(r *http.Request, service queryService, request QueryRequest) (QueryResponse, error) {
	limit := csvPageSize
	request.Limit = &limit
	var combined QueryResponse
	first := true
	for len(combined.Rows) < csvMaxRows {
		response, err := service.Query(r.Context(), request)
		if err != nil {
			return QueryResponse{}, err
		}
		if first {
			combined = response
			combined.Rows = nil
			combined.NextCursor = nil
		}
		remaining := csvMaxRows - len(combined.Rows)
		if len(response.Rows) > remaining {
			response.Rows = response.Rows[:remaining]
		}
		combined.Rows = append(combined.Rows, response.Rows...)
		if !first && combined.Comparison != nil && response.Comparison != nil {
			combined.Comparison.Rows = append(combined.Comparison.Rows, response.Comparison.Rows...)
		}
		first = false
		if response.NextCursor == nil || len(response.Rows) == 0 {
			return combined, nil
		}
		request.Cursor = response.NextCursor
	}
	return combined, nil
}

func (h *handlers) statsQuery(r *http.Request, defaults []Metric, dimensions []string, series bool) (QueryRequest, statsRange, bool, *Problem) {
	if problem := validateFormat(r); problem != nil {
		return QueryRequest{}, statsRange{}, false, problem
	}
	siteID, problem := siteIDParam(r)
	if problem != nil {
		return QueryRequest{}, statsRange{}, false, problem
	}
	request := QueryRequest{SiteId: siteID, Metrics: defaults}
	if raw := r.URL.Query().Get("include_imported"); raw != "" {
		includeImported, err := strconv.ParseBool(raw)
		if err != nil {
			return QueryRequest{}, statsRange{}, false, problemPointer(badRequest("include_imported must be true or false"))
		}
		request.IncludeImported = &includeImported
	}
	dateRange, problem := h.parseStatsRange(r, siteID, &request)
	if problem != nil {
		return QueryRequest{}, statsRange{}, false, problem
	}
	if raw := r.URL.Query().Get("metrics"); raw != "" {
		parts := strings.Split(raw, ",")
		metrics := make([]Metric, len(parts))
		for index, part := range parts {
			metrics[index] = Metric(part)
			if part == "" || !metrics[index].Valid() {
				problem := badRequest(fmt.Sprintf("unknown metric %q", part))
				return QueryRequest{}, statsRange{}, false, &problem
			}
		}
		request.Metrics = metrics
	}
	if dimensions != nil {
		request.Dimensions = &dimensions
	}
	filters, filterProblem := parseStatsFilters(r.URL.Query()["filter"])
	if filterProblem != nil {
		return QueryRequest{}, statsRange{}, false, filterProblem
	}
	if len(filters) > 0 {
		request.Filters = &filters
	}
	if raw := r.URL.Query().Get("compare"); raw != "" {
		comparison := QueryRequestCompare(raw)
		if comparison != PreviousPeriod && !(series && comparison == PreviousYear) {
			detail := "compare must be previous_period"
			if series {
				detail += " or previous_year"
			}
			problem := badRequest(detail)
			return QueryRequest{}, statsRange{}, false, &problem
		}
		request.Compare = &comparison
	}
	all := false
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if raw == "all" {
			if !wantsCSV(r) {
				problem := badRequest("limit=all requires a CSV response")
				return QueryRequest{}, statsRange{}, false, &problem
			}
			all = true
		} else {
			limit, err := strconv.Atoi(raw)
			if err != nil || limit < 1 || limit > 1000 {
				problem := badRequest("limit must be between 1 and 1000, or all for CSV")
				return QueryRequest{}, statsRange{}, false, &problem
			}
			request.Limit = &limit
		}
	}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		request.Cursor = &cursor
	}
	return request, dateRange, all, nil
}

func (h *handlers) parseStatsRange(r *http.Request, siteID int32, request *QueryRequest) (statsRange, *Problem) {
	period := r.URL.Query().Get("period")
	if period == "" {
		problem := badRequest("period is required")
		return statsRange{}, &problem
	}
	timezone := r.URL.Query().Get("timezone")
	location := siteLocation(r, siteID)
	if timezone != "" {
		loaded, err := time.LoadLocation(timezone)
		if err != nil {
			problem := badRequest(fmt.Sprintf("invalid timezone %q", timezone))
			return statsRange{}, &problem
		}
		location = loaded
		request.Timezone = &timezone
	}
	now := h.currentTime().In(location)
	today := civilDay(now)
	fromText, toText := r.URL.Query().Get("date_from"), r.URL.Query().Get("date_to")
	if period == "custom" {
		from, errFrom := time.Parse("2006-01-02", fromText)
		to, errTo := time.Parse("2006-01-02", toText)
		if errFrom != nil || errTo != nil || fromText == "" || toText == "" || from.After(to) {
			problem := badRequest("custom period requires valid date_from and date_to dates")
			return statsRange{}, &problem
		}
		request.DateRange = &DateRange{From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to}}
		return statsRange{from: from, to: to, fromText: fromText, toText: toText}, nil
	}
	if fromText != "" || toText != "" {
		problem := badRequest("date_from and date_to require period=custom")
		return statsRange{}, &problem
	}
	var from time.Time
	enginePeriod := Period(period)
	switch period {
	case "day", "today":
		enginePeriod = Today
		from = today
	case "yesterday":
		enginePeriod = Yesterday
		from = today.AddDate(0, 0, -1)
		today = from
	case "7d":
		from = today.AddDate(0, 0, -6)
	case "30d":
		from = today.AddDate(0, 0, -29)
	case "month":
		from = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	case "last_month":
		enginePeriod = LastMonth
		thisMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
		from = localday.MonthsBack(thisMonth, 1)
		today = thisMonth.AddDate(0, 0, -1)
	case "6mo":
		from = localday.MonthsBack(today, 6).AddDate(0, 0, 1)
		request.DateRange = &DateRange{From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: today}}
	case "12mo":
		from = localday.MonthsBack(today, 12).AddDate(0, 0, 1)
	case "year":
		from = time.Date(today.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	case "all":
		from = today.AddDate(0, 0, -(MaxStatsRangeDays - 1))
	default:
		problem := badRequest(fmt.Sprintf("unknown period %q", period))
		return statsRange{}, &problem
	}
	if request.DateRange == nil {
		request.Period = &enginePeriod
	}
	return statsRange{from: from, to: today, fromText: from.Format("2006-01-02"), toText: today.Format("2006-01-02")}, nil
}

func parseStatsFilters(values []string) ([]Filter, *Problem) {
	if len(values) > 10 {
		problem := badRequest("at most 10 filters are allowed")
		return nil, &problem
	}
	filters := make([]Filter, 0, len(values))
	operators := []FilterOperator{StartsWith, Contains, IsNot, Is}
	for _, raw := range values {
		var filter Filter
		for _, operator := range operators {
			marker := ":" + string(operator) + ":"
			if index := strings.Index(raw, marker); index > 0 {
				filter.Dimension = raw[:index]
				filter.Operator = operator
				filter.Values = strings.Split(raw[index+len(marker):], ",")
				break
			}
		}
		if filter.Dimension == "" || len(filter.Values) == 0 {
			problem := badRequest("filter must be dimension:operator:value[,value]")
			return nil, &problem
		}
		for index, value := range filter.Values {
			if value == "" {
				problem := badRequest("filter values must not be empty")
				return nil, &problem
			}
			decoded, err := url.PathUnescape(value)
			if err == nil {
				filter.Values[index] = decoded
			}
		}
		filters = append(filters, filter)
	}
	return filters, nil
}

func normalizeTimeseries(response QueryResponse, metrics []Metric, dateRange statsRange, interval string) QueryResponse {
	if dateRange.from.IsZero() || dateRange.to.IsZero() {
		return response
	}
	rows := make(map[string]map[string]any, len(response.Rows))
	for _, row := range response.Rows {
		text, ok := row["time"].(string)
		if !ok {
			continue
		}
		day, err := time.Parse("2006-01-02", text)
		if err != nil {
			continue
		}
		key := bucketLabel(day, interval)
		target := rows[key]
		if target == nil {
			target = map[string]any{"time": key}
			rows[key] = target
		}
		for _, metric := range metrics {
			target[string(metric)] = number(target[string(metric)]) + number(row[string(metric)])
		}
	}
	start := bucketDay(dateRange.from, interval)
	result := make([]map[string]any, 0)
	for day := start; !day.After(dateRange.to); day = nextBucket(day, interval) {
		key := bucketLabel(day, interval)
		row := rows[key]
		if row == nil {
			row = map[string]any{"time": key}
			for _, metric := range metrics {
				row[string(metric)] = float64(0)
			}
		}
		result = append(result, row)
	}
	response.Rows = result
	if response.Comparison != nil {
		comparisonRange := statsRange{from: response.Comparison.DateRange.From.Time, to: response.Comparison.DateRange.To.Time}
		comparison := normalizeTimeseries(QueryResponse{Rows: response.Comparison.Rows}, metrics, comparisonRange, interval)
		response.Comparison.Rows = alignComparisonRows(result, comparison.Rows)
	}
	return response
}

func normalizeHourlyTimeseries(response QueryResponse, metrics []Metric, dateRange statsRange) QueryResponse {
	if dateRange.from.IsZero() || dateRange.to.IsZero() {
		return response
	}
	if len(response.Columns) > 0 && response.Columns[0] == "hour" {
		response.Columns[0] = "time"
	}
	rows := make(map[string]map[string]any, len(response.Rows))
	for _, row := range response.Rows {
		key, _ := row["hour"].(string)
		if key == "" {
			key, _ = row["time"].(string)
		}
		if key == "" {
			continue
		}
		row["time"] = key
		delete(row, "hour")
		rows[key] = row
	}
	start := time.Date(dateRange.from.Year(), dateRange.from.Month(), dateRange.from.Day(), 0, 0, 0, 0, time.UTC)
	end := time.Date(dateRange.to.Year(), dateRange.to.Month(), dateRange.to.Day(), 23, 0, 0, 0, time.UTC)
	result := make([]map[string]any, 0, int(end.Sub(start)/time.Hour)+1)
	for hour := start; !hour.After(end); hour = hour.Add(time.Hour) {
		key := hour.Format("2006-01-02T15:00:00")
		row := rows[key]
		if row == nil {
			row = map[string]any{"time": key}
			for _, metric := range metrics {
				row[string(metric)] = float64(0)
			}
		}
		result = append(result, row)
	}
	response.Rows = result
	if response.Comparison != nil {
		comparisonRange := statsRange{from: response.Comparison.DateRange.From.Time, to: response.Comparison.DateRange.To.Time}
		comparison := normalizeHourlyTimeseries(QueryResponse{Rows: response.Comparison.Rows}, metrics, comparisonRange)
		response.Comparison.Rows = alignComparisonRows(result, comparison.Rows)
	}
	return response
}

func alignComparisonRows(current, comparison []map[string]any) []map[string]any {
	for index := range comparison {
		if index < len(current) {
			comparison[index]["time"] = current[index]["time"]
		}
	}
	return comparison
}

func bucketDay(day time.Time, interval string) time.Time {
	if interval == "week" {
		return day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
	}
	if interval == "month" {
		return time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	}
	return day
}

func bucketLabel(day time.Time, interval string) string {
	return bucketDay(day, interval).Format("2006-01-02")
}

func nextBucket(day time.Time, interval string) time.Time {
	if interval == "week" {
		return day.AddDate(0, 0, 7)
	}
	if interval == "month" {
		return day.AddDate(0, 1, 0)
	}
	return day.AddDate(0, 0, 1)
}

func number(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	default:
		return 0
	}
}

func siteLocation(r *http.Request, siteID int32) *time.Location {
	registry, _ := r.Context().Value(registryContextKey{}).(sites.Registry)
	if registry != nil {
		if site, ok := registry.Site(siteID); ok && site.TZ != nil {
			return site.TZ
		}
	}
	return time.UTC
}

func csvSite(r *http.Request, siteID int32) string {
	registry, _ := r.Context().Value(registryContextKey{}).(sites.Registry)
	if registry != nil {
		if site, ok := registry.Site(siteID); ok && site.PublicID != "" {
			return site.PublicID
		}
	}
	return strconv.FormatInt(int64(siteID), 10)
}

func civilDay(value time.Time) time.Time {
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
}

func queryRangeLabels(r *http.Request, request QueryRequest, now time.Time) (string, string) {
	if request.DateRange != nil {
		return request.DateRange.From.Format("2006-01-02"), request.DateRange.To.Format("2006-01-02")
	}
	if request.Period == nil {
		return "custom", "custom"
	}
	today := civilDay(now.In(siteLocation(r, request.SiteId)))
	period := string(*request.Period)
	if period == "all" {
		return "1970-01-01", today.Format("2006-01-02")
	}
	from := today
	switch period {
	case "today", "day":
	case "yesterday":
		from, today = today.AddDate(0, 0, -1), today.AddDate(0, 0, -1)
	case "7d":
		from = today.AddDate(0, 0, -6)
	case "30d":
		from = today.AddDate(0, 0, -29)
	case "month":
		from = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	case "6mo":
		from = localday.MonthsBack(today, 6).AddDate(0, 0, 1)
	case "12mo":
		from = localday.MonthsBack(today, 12).AddDate(0, 0, 1)
	case "year":
		from = time.Date(today.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	default:
		return period, period
	}
	return from.Format("2006-01-02"), today.Format("2006-01-02")
}

func realtimeHandler(store session.Store, minutes realtime.MinuteSource, now func() time.Time, dictionary dictionaryResolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		siteID, problem := siteIDParam(r)
		if problem != nil {
			writeProblem(w, *problem)
			return
		}
		if !authorizeRequest(w, r, siteID, "stats:read") {
			return
		}
		current := time.Now()
		if now != nil {
			current = now()
		}
		w.Header().Set("X-Realtime-At", current.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano))
		writeJSON(w, r, http.StatusOK, realtimeResponse(r.Context(), store, minutes, dictionary, siteID, current))
	}
}

func realtimeSummaryHandler(store session.Store, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		siteID, problem := siteIDParam(r)
		if problem != nil {
			writeProblem(w, *problem)
			return
		}
		if !authorizeRequest(w, r, siteID, "stats:read") {
			return
		}
		current := time.Now()
		if now != nil {
			current = now()
		}
		w.Header().Set("X-Realtime-At", current.UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano))
		snapshot := realtime.RichSnapshot(store, siteID, current)
		writeJSON(w, r, http.StatusOK, RealtimeSummary{
			ActiveVisitors:  int64(snapshot.ActiveVisitors),
			VisitorsLast30m: int64(snapshot.VisitorsLast30m),
		})
	}
}

// realtimeResponse builds the realtime payload shared by the HTTP API and MCP.
func realtimeResponse(ctx context.Context, store session.Store, minutes realtime.MinuteSource, dictionary dictionaryResolver, siteID int32, now time.Time) RealtimeResponse {
	snapshot := realtime.RichSnapshotWithMinutes(ctx, store, minutes, siteID, now)
	response := RealtimeResponse{
		ActiveVisitors: int64(snapshot.ActiveVisitors), VisitorsLast30m: int64(snapshot.VisitorsLast30m), PageviewsLast30m: int64(snapshot.Pageviews),
		TopPages: make([]TopPage, len(snapshot.Pages)), TopSources: make([]TopSource, len(snapshot.Sources)),
		TopEntryPages: make([]TopPage, len(snapshot.EntryPages)), Countries: make([]RealtimeCountry, len(snapshot.Countries)),
		Regions: make([]RealtimeLocation, len(snapshot.Regions)), Cities: make([]RealtimeLocation, len(snapshot.Cities)),
		Devices: make([]RealtimeLabel, len(snapshot.Devices)), Browsers: make([]RealtimeLabel, len(snapshot.Browsers)),
		OperatingSystems: make([]RealtimeLabel, len(snapshot.OperatingSystems)), Events: make([]RealtimeEvent, len(snapshot.Events)),
		RecentActivity: make([]RecentActivity, len(snapshot.RecentActivity)), VisitorsPerMinute: make([]RealtimeMinute, len(snapshot.VisitorsPerMinute)),
	}
	for index, page := range snapshot.Pages {
		response.TopPages[index] = TopPage{Page: dictLabel(dictionary, dict.Path, page.ID), Visitors: int64(page.Visitors)}
	}
	for index, page := range snapshot.EntryPages {
		response.TopEntryPages[index] = TopPage{Page: dictLabel(dictionary, dict.Path, page.ID), Visitors: int64(page.Visitors)}
	}
	for index, source := range snapshot.Sources {
		response.TopSources[index] = TopSource{Source: dictLabel(dictionary, dict.Source, source.ID), Visitors: int64(source.Visitors)}
	}
	for index, value := range snapshot.Countries {
		response.Countries[index] = RealtimeCountry{CountryCode: value.CountryCode, Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.Regions {
		response.Regions[index] = RealtimeLocation{Label: dictLabel(dictionary, dict.Region, value.ID), CountryCode: value.CountryCode, Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.Cities {
		response.Cities[index] = RealtimeLocation{Label: dictLabel(dictionary, dict.City, value.ID), CountryCode: value.CountryCode, Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.Devices {
		response.Devices[index] = RealtimeLabel{Label: realtime.DeviceLabel(int16(value.ID)), Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.Browsers {
		response.Browsers[index] = RealtimeLabel{Label: dictLabel(dictionary, dict.Browser, value.ID), Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.OperatingSystems {
		response.OperatingSystems[index] = RealtimeLabel{Label: dictLabel(dictionary, dict.OS, value.ID), Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.Events {
		response.Events[index] = RealtimeEvent{Name: dictLabel(dictionary, dict.EventName, value.NameID), Count: int64(value.Count)}
	}
	for index, value := range snapshot.VisitorsPerMinute {
		response.VisitorsPerMinute[index] = RealtimeMinute{Minute: value.Minute, Visitors: int64(value.Visitors)}
	}
	for index, value := range snapshot.RecentActivity {
		kind := "custom"
		if value.Kind == 0 {
			kind = "pageview"
		}
		response.RecentActivity[index] = RecentActivity{
			Kind: kind, Page: dictLabel(dictionary, dict.Path, value.PathID), EventName: dictLabel(dictionary, dict.EventName, value.NameID),
			CountryCode: value.CountryCode, City: dictLabel(dictionary, dict.City, value.CityID), Device: realtime.DeviceLabel(value.Device),
			Browser: dictLabel(dictionary, dict.Browser, value.BrowserID), Source: dictLabel(dictionary, dict.Source, value.SourceID), Timestamp: value.Timestamp,
		}
	}
	return response
}

func dictLabel(dictionary dictionaryResolver, kind dict.Kind, id int32) string {
	if id == 0 {
		return ""
	}
	return realtimeLabel(dictionary, kind, strconv.FormatInt(int64(id), 10))
}

func realtimeLabel(dictionary dictionaryResolver, kind dict.Kind, encoded string) string {
	id, err := strconv.ParseInt(encoded, 10, 32)
	if err == nil && dictionary != nil {
		if value, ok := dictionary.Value(kind, int32(id)); ok {
			return value
		}
	}
	return encoded
}

func dataHealthHandler(progressProvider RollupBackfillProgressFunc, failedProfiles, failedAppUsers FailedErasuresFunc, dropReader DropStatsReader, registry sites.Registry, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := r.Context().Value(principalContextKey{}).(Principal)
		if !ok {
			writeProblem(w, unauthorized())
			return
		}
		// Instance-wide counters, queue depth and backfill state stay behind
		// admin:read. A caller that can only manage sites sees just the drop
		// counts of the sites it is allowed to access.
		instanceScope := principal.hasScope("admin:read")
		if !instanceScope && !principal.hasScope("sites:write") {
			writeProblem(w, forbidden("the credential does not grant the required scope"))
			return
		}
		if !instanceScope {
			siteDrops, err := authorizedSiteDrops(r, dropReader, registry, now())
			if err != nil {
				writeInternal(w, r, err)
				return
			}
			writeJSON(w, r, http.StatusOK, DataHealthResponse{
				RollupBackfill: RollupBackfillProgress{Status: "finished"},
				SiteDrops:      siteDrops,
				WriterProblem:  string(health.WriterFine),
			})
			return
		}
		snapshot := health.Snapshot()
		bots := int64(0)
		for key, value := range snapshot {
			if strings.HasPrefix(key, "bots_filtered_total{") {
				bots += int64(value)
			}
		}
		backfill := RollupBackfillProgress{Status: "finished"}
		if progressProvider != nil {
			running, done, total, err := progressProvider(r.Context())
			if err != nil {
				writeInternal(w, r, err)
				return
			}
			backfill.DaysDone, backfill.TotalDays = done, total
			if running {
				backfill.Status = "running"
			}
		}
		var failedErasures [2]int64
		for i, count := range []FailedErasuresFunc{failedProfiles, failedAppUsers} {
			if count == nil {
				continue
			}
			var err error
			if failedErasures[i], err = count(r.Context()); err != nil {
				writeInternal(w, r, err)
				return
			}
		}
		siteDrops, err := authorizedSiteDrops(r, dropReader, registry, now())
		if err != nil {
			writeInternal(w, r, err)
			return
		}
		writeJSON(w, r, http.StatusOK, DataHealthResponse{
			BotsFiltered:          bots,
			CloseLagSeconds:       snapshot["close_lag_seconds"],
			ClockSkewClamps:       int64(snapshot["ingest_clock_skew_total"]),
			Duplicates:            int64(snapshot["ingest_duplicates_total"]),
			Drops503:              int64(snapshot["ingest_dropped_total"]),
			IngestRate:            health.IngestAccepted.Rate(),
			LateDrops:             int64(snapshot["ingest_late_dropped_total"]),
			QueueDepth:            int64(snapshot["writer_queue_depth"]),
			FailedProfileErasures: failedErasures[0],
			FailedAppUserErasures: failedErasures[1],
			RollupBackfill:        backfill,
			SiteDrops:             siteDrops,
			InstanceScope:         true,
			WriterProblem:         string(health.WriterProblem()),
		})
	}
}

type DataHealthResponse struct {
	BotsFiltered          int64                  `json:"bots_filtered"`
	CloseLagSeconds       float64                `json:"close_lag_seconds"`
	ClockSkewClamps       int64                  `json:"clock_skew_clamps"`
	Duplicates            int64                  `json:"duplicates"`
	Drops503              int64                  `json:"drops_503"`
	IngestRate            float64                `json:"ingest_rate"`
	LateDrops             int64                  `json:"late_drops"`
	QueueDepth            int64                  `json:"queue_depth"`
	FailedProfileErasures int64                  `json:"failed_profile_erasures"`
	FailedAppUserErasures int64                  `json:"failed_app_user_erasures"`
	RollupBackfill        RollupBackfillProgress `json:"rollup_backfill"`
	SiteDrops             []SiteDropHealth       `json:"site_drops"`
	InstanceScope         bool                   `json:"instance_scope"`
	WriterProblem         string                 `json:"writer_problem"`
}

type SiteDropHealth struct {
	SiteID       int32                    `json:"site_id"`
	SitePublicID string                   `json:"site_public_id"`
	Reasons      []DropReasonHealth       `json:"reasons"`
	TopBotRules  []dropstats.BotRuleCount `json:"top_bot_rules"`
}

type DropReasonHealth struct {
	Reason              string  `json:"reason"`
	Today               int64   `json:"today"`
	Previous7Days       int64   `json:"previous_7_days"`
	Trailing7DayAverage float64 `json:"trailing_7_day_average"`
	Spike               bool    `json:"spike"`
}

func authorizedSiteDrops(r *http.Request, reader DropStatsReader, registry sites.Registry, now time.Time) ([]SiteDropHealth, error) {
	if reader == nil || registry == nil {
		return []SiteDropHealth{}, nil
	}
	principal, ok := r.Context().Value(principalContextKey{}).(Principal)
	if !ok {
		return nil, fmt.Errorf("missing principal")
	}
	requested := make([]dropstats.SiteDay, 0)
	publicIDs := make(map[int32]string)
	for _, site := range registry.All() {
		if site.TZ != nil && principal.allowsSite(site) {
			requested = append(requested, dropstats.SiteDay{SiteID: site.ID, Today: salts.LocalDay(now, site.TZ)})
			publicIDs[site.ID] = site.PublicID
		}
	}
	summaries, err := reader.Read(r.Context(), requested)
	if err != nil {
		return nil, err
	}
	result := make([]SiteDropHealth, 0, len(summaries))
	for _, summary := range summaries {
		publicID, allowed := publicIDs[summary.SiteID]
		if !allowed {
			continue
		}
		row := SiteDropHealth{SiteID: summary.SiteID, SitePublicID: publicID, TopBotRules: summary.TopBotRules, Reasons: make([]DropReasonHealth, 0, len(dropstats.Reasons()))}
		if row.TopBotRules == nil {
			row.TopBotRules = []dropstats.BotRuleCount{} // encode as [], the dashboard reads .length
		}
		for _, reason := range dropstats.Reasons() {
			today, previous := summary.Today[reason], summary.Previous7[reason]
			row.Reasons = append(row.Reasons, DropReasonHealth{Reason: reason.String(), Today: today, Previous7Days: previous, Trailing7DayAverage: float64(previous) / 7, Spike: dropstats.Spike(today, previous)})
		}
		result = append(result, row)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].SiteID < result[j].SiteID })
	return result, nil
}

type RollupBackfillProgress struct {
	Status    string `json:"status"`
	DaysDone  int    `json:"days_done"`
	TotalDays int    `json:"total_days"`
}

func siteIDParam(r *http.Request) (int32, *Problem) {
	value, err := strconv.ParseInt(r.URL.Query().Get("site_id"), 10, 32)
	if err != nil || value < 1 {
		problem := badRequest("site_id must be a positive integer")
		return 0, &problem
	}
	return int32(value), nil
}

// writeJSON answers with value, or with a logged 500 if it cannot be encoded.
func writeJSON(w http.ResponseWriter, r *http.Request, status int, value any) {
	if err := httpjson.Write(w, status, value); err != nil {
		writeInternal(w, r, err)
	}
}

// blankFutureBuckets sets the metrics of buckets that start after now, in the
// site's time zone, to null: their data has not arrived yet, so a chart line
// stops at the current, still-filling bucket instead of dropping to 0. Closed
// buckets without data keep their 0. A future bucket that somehow holds data
// (clock skew, imported rows) is left as it is: no recorded value is hidden.
func blankFutureBuckets(rows []map[string]any, metrics []Metric, interval string, now time.Time, loc *time.Location) {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	current := local.Format("2006-01-02")
	if interval == "hour" {
		current = local.Format("2006-01-02T15:00:00")
	}
	for _, row := range rows {
		key, _ := row["time"].(string)
		if key == "" || key <= current || bucketHasData(row, metrics) {
			continue
		}
		for _, metric := range metrics {
			row[string(metric)] = nil
		}
	}
}

func bucketHasData(row map[string]any, metrics []Metric) bool {
	for _, metric := range metrics {
		if number(row[string(metric)]) != 0 {
			return true
		}
	}
	return false
}
