package api

import (
	"context"
	"errors"
	"time"
)

// Timeseries answers request, which has a date range, as the chart of the dashboard shows it: every
// hour, day, week or month of the range in order, also those without data. The length of the
// range chooses which, as autoInterval does in web/src/lib/chart.ts, so an answer has at most 92
// rows. It takes one query, for metrics that can be added up over days.
func Timeseries(ctx context.Context, service interface {
	Query(context.Context, QueryRequest) (QueryResponse, error)
}, request QueryRequest, now time.Time, location *time.Location) (QueryResponse, error) {
	dateRange := statsRange{from: request.DateRange.From.Time, to: request.DateRange.To.Time}
	interval, dimension := chartInterval(dateRange), "time"
	if interval == "hour" {
		dimension = "hour"
	}
	limit := csvPageSize // more than the days of the longest range
	request.Limit = &limit
	request.Dimensions = &[]string{dimension}
	response, err := service.Query(ctx, request)
	var early *RawRangeError
	if interval == "hour" && errors.As(err, &early) {
		// Hours need raw data, which is gone for this range. The days are still there.
		interval = "day"
		request.Dimensions = &[]string{"time"}
		response, err = service.Query(ctx, request)
	}
	if err != nil {
		return QueryResponse{}, err
	}
	if interval == "hour" {
		response = normalizeHourlyTimeseries(response, request.Metrics, dateRange)
	} else {
		response = normalizeTimeseries(response, request.Metrics, dateRange, interval)
	}
	blankFutureBuckets(response.Rows, request.Metrics, interval, now, location)
	return response, nil
}

func chartInterval(dateRange statsRange) string {
	switch days := int(dateRange.to.Sub(dateRange.from)/(24*time.Hour)) + 1; {
	case days <= 2:
		return "hour"
	case days <= 92:
		return "day"
	case days <= 183:
		return "week"
	default:
		return "month"
	}
}
