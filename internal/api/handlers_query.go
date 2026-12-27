package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/querylimit"
	"supermetry/internal/reqlog"
)

const maxQueryBodyBytes = 1 << 20

type queryService interface {
	Query(context.Context, QueryRequest) (QueryResponse, error)
	Funnel(context.Context, FunnelRequest) (FunnelResponse, error)
	Journey(context.Context, JourneyRequest) (JourneyResponse, error)
	Retention(context.Context, RetentionRequest) (RetentionResponse, error)
}

type handlers struct {
	query    queryService
	sessions sessionExploreService
	revenue  revenueService
	cohorts  cohortService
	heatmaps heatmapService
	now      func() time.Time
}

func (h *handlers) queryRequest(w http.ResponseWriter, r *http.Request) {
	if h.query == nil {
		writeInternal(w, r, errNotConfigured("query"))
		return
	}
	var request QueryRequest
	if problem := decodeJSON(w, r, &request); problem != nil {
		writeProblem(w, *problem)
		return
	}
	if !authorizeRequest(w, r, request.SiteId, "stats:read") {
		return
	}
	if problem := validateFormat(r); problem != nil {
		writeProblem(w, *problem)
		return
	}
	if all, problem := csvAllRequested(r); problem != nil {
		writeProblem(w, *problem)
		return
	} else if all {
		from, to := queryRangeLabels(r, request, h.currentTime())
		streamQueryCSV(w, r, h.query, request, csvFilename(csvSite(r, request.SiteId), "query", from, to))
		return
	}
	response, err := h.query.Query(r.Context(), request)
	if err != nil {
		writeQueryError(w, r, err)
		return
	}
	from, to := queryRangeLabels(r, request, h.currentTime())
	writeQueryResponse(w, r, response, csvFilename(csvSite(r, request.SiteId), "query", from, to))
}

func (step FunnelStep) ValidateProperties() error {
	if (step.PropKey == nil) != (step.PropValue == nil) {
		return &QueryInputError{Detail: "prop_key and prop_value must be provided together"}
	}
	if step.PropKey != nil && step.Type != Event {
		return &QueryInputError{Detail: "property conditions require an event step"}
	}
	return nil
}

func (h *handlers) funnelRequest(w http.ResponseWriter, r *http.Request) {
	if h.query == nil {
		writeInternal(w, r, errNotConfigured("query"))
		return
	}
	var request FunnelRequest
	if problem := decodeJSON(w, r, &request); problem != nil {
		writeProblem(w, *problem)
		return
	}
	if !authorizeRequest(w, r, request.SiteId, "stats:read") {
		return
	}
	response, err := h.query.Funnel(r.Context(), request)
	if err != nil {
		writeQueryError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, response)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) *Problem {
	r.Body = http.MaxBytesReader(w, r.Body, maxQueryBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		problem := badRequest("request body must be a valid JSON object")
		return &problem
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		problem := badRequest("request body must contain exactly one JSON object")
		return &problem
	}
	return nil
}

func writeQueryResponse(w http.ResponseWriter, r *http.Request, response QueryResponse, filename string) {
	if wantsCSV(r) {
		writeCSV(w, response, filename)
		return
	}
	writeJSON(w, r, http.StatusOK, response)
}

func acceptsCSV(r *http.Request) bool {
	for _, value := range strings.Split(r.Header.Get("Accept"), ",") {
		media, _, _ := strings.Cut(value, ";")
		if strings.TrimSpace(media) != "text/csv" {
			continue
		}
		_, params, _ := mime.ParseMediaType(value)
		switch params["q"] {
		case "0", "0.", "0.0", "0.00", "0.000":
			continue
		}
		return true
	}
	return false
}

func wantsCSV(r *http.Request) bool {
	return acceptsCSV(r) || r.URL.Query().Get("format") == "csv"
}

func validateFormat(r *http.Request) *Problem {
	format := r.URL.Query().Get("format")
	if format == "" || format == "json" || format == "csv" {
		return nil
	}
	problem := badRequest("format must be json or csv")
	return &problem
}

func csvAllRequested(r *http.Request) (bool, *Problem) {
	if r.URL.Query().Get("limit") != "all" {
		return false, nil
	}
	if !wantsCSV(r) {
		problem := badRequest("limit=all requires a CSV response")
		return false, &problem
	}
	return true, nil
}

func (h *handlers) currentTime() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// writeQueryLimit answers a read that found no place in time or reached its time
// limit. It reports false, and writes nothing, for any other error.
func writeQueryLimit(w http.ResponseWriter, r *http.Request, err error) bool {
	detail, message := "the query exceeded its execution time limit", "query timed out"
	switch {
	case querylimit.IsBusy(err):
		detail, message = querylimit.Detail(err), "query found no place in time"
	case !querylimit.IsTimeout(err):
		return false
	}
	slog.Warn(message, append(reqlog.Attrs(w, r), "error", err)...)
	writeProblem(w, newProblem(http.StatusServiceUnavailable, "https://supermetry.com/problems/query-timeout", "Query timed out", detail))
	return true
}

func writeQueryError(w http.ResponseWriter, r *http.Request, err error) {
	if problem, ok := rawRangeProblem(err); ok {
		writeProblem(w, problem)
		return
	}
	if errors.Is(err, ErrCohortsUnavailable) || errors.Is(err, ErrCohortNotFound) || errors.Is(err, ErrCohortInput) {
		writeCohortError(w, r, err)
		return
	}
	if writeQueryLimit(w, r, err) {
		return
	}
	if errors.Is(err, ErrAnonymousHistory) {
		writeProblem(w, forbidden(ErrAnonymousHistory.Error()))
		return
	}
	if detail, ok := queryInputDetail(err); ok {
		writeProblem(w, badRequest(detail))
		return
	}
	writeInternal(w, r, err)
}

// WriteQueryError answers a failed query of an engine: 400 with the reason if the
// caller can correct it, 503 for a timeout, else a logged 500.
func WriteQueryError(w http.ResponseWriter, r *http.Request, err error) { writeQueryError(w, r, err) }

// QueryInputError is a query the caller can correct. Return it for every such
// case: any other error is answered with 500.
type QueryInputError struct{ Detail string }

func (e *QueryInputError) Error() string { return e.Detail }

// queryInputDetail returns what the caller has to correct, or false if the error
// is not the caller's. It never returns the text of an error of the database.
func queryInputDetail(err error) (string, bool) {
	var input *QueryInputError
	if errors.As(err, &input) {
		return input.Detail, true
	}
	var early *RawRangeError
	if errors.As(err, &early) {
		return early.Error(), true
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "22021" { // character_not_in_repertoire: a NUL byte or broken UTF-8
		return "a value contains a character that is not allowed", true
	}
	return "", false
}
