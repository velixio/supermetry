package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/config"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
)

// captureLog collects the server log. Callers must not run in parallel.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &out
}

type failingQueries struct {
	queryService
	pages int // pages answered before err
	err   error
}

func (q *failingQueries) Query(context.Context, QueryRequest) (QueryResponse, error) {
	if q.pages > 0 {
		q.pages--
		next := "next"
		return QueryResponse{Columns: []string{"visitors"}, Rows: []map[string]any{{"visitors": 1}}, NextCursor: &next}, nil
	}
	return QueryResponse{}, q.err
}

func serveQuery(service queryService, ctx context.Context, target string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	h := &handlers{query: service}
	mux.HandleFunc("POST /api/private/query", h.queryRequest)
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"site_id":1,"metrics":["total_revenue"],"period":"7d"}`))
	request = request.WithContext(context.WithValue(ctx, principalContextKey{}, Principal{AllSites: true, Scopes: []string{"stats:read", "data:export"}}))
	response := httptest.NewRecorder()
	requestID(recoverProblems(mux)).ServeHTTP(response, request)
	return response
}

func TestQueryErrorsAreAnsweredOrLogged(t *testing.T) {
	const missing = "set the project's permanent revenue currency before requesting revenue metrics"
	for _, tt := range []struct {
		name   string
		err    error
		status int
		body   string
		log    string // empty: nothing may be logged
	}{
		{"input error", &QueryInputError{Detail: missing}, http.StatusBadRequest, missing, ""},
		{"wrapped input error", fmt.Errorf("query: %w", &QueryInputError{Detail: "no"}), http.StatusBadRequest, "no", ""},
		{"unknown error", errors.New("column does not exist"), http.StatusInternalServerError, "the request could not be completed", "column does not exist"},
		{"timeout", fmt.Errorf("query: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, "execution time limit", "query timed out"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log := captureLog(t)
			response := serveQuery(&failingQueries{err: tt.err}, context.Background(), "/api/private/query?secret=visitor")
			if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.body) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if tt.log == "" {
				if log.Len() != 0 {
					t.Fatalf("logged %s", log)
				}
				return
			}
			line := log.String()
			for _, want := range []string{tt.log, `route="POST /api/private/query"`, "request_id=" + response.Header().Get("X-Request-ID")} {
				if !strings.Contains(line, want) {
					t.Errorf("log %q does not contain %q", line, want)
				}
			}
			if strings.Contains(line, "visitor") {
				t.Errorf("log contains the query string: %q", line)
			}
			if tt.status == http.StatusInternalServerError && strings.Contains(response.Body.String(), tt.err.Error()) {
				t.Errorf("the response shows the cause: %s", response.Body.String())
			}
		})
	}
}

func (q *failingQueries) Funnel(context.Context, FunnelRequest) (FunnelResponse, error) {
	return FunnelResponse{}, q.err
}

func (q *failingQueries) Journey(context.Context, JourneyRequest) (JourneyResponse, error) {
	return JourneyResponse{}, q.err
}

func (q *failingQueries) Retention(context.Context, RetentionRequest) (RetentionResponse, error) {
	return RetentionResponse{}, q.err
}

func (q *failingQueries) Vitals(context.Context, VitalsRequest) (VitalsResponse, error) {
	return VitalsResponse{}, q.err
}

type unencodableQueries struct{ queryService }

func (unencodableQueries) Query(context.Context, QueryRequest) (QueryResponse, error) {
	return QueryResponse{Columns: []string{"visitors"}, Rows: []map[string]any{{"visitors": math.NaN()}}}, nil
}

// An answer that cannot be encoded must not arrive as 200 with an empty body.
func TestAnswerThatCannotBeEncodedIsAnInternalError(t *testing.T) {
	log := captureLog(t)
	response := serveQuery(unencodableQueries{}, context.Background(), "/api/private/query?secret=visitor")
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(response.Body.String(), "the request could not be completed") {
		t.Fatalf("status=%d type=%q body=%q", response.Code, response.Header().Get("Content-Type"), response.Body)
	}
	line := log.String()
	for _, want := range []string{"unsupported value", `route="POST /api/private/query"`, "request_id=" + response.Header().Get("X-Request-ID")} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q does not contain %q", line, want)
		}
	}
	if strings.Contains(line, "visitor") {
		t.Errorf("log contains the query string: %q", line)
	}
}

type failingHeatmaps struct{ err error }

func (q failingHeatmaps) Query(context.Context, HeatmapRequest) (HeatmapResponse, error) {
	return HeatmapResponse{}, q.err
}

// The start of an error text says nothing about whose mistake it is.
func TestReportErrorsAreNotRecognizedByTheirText(t *testing.T) {
	const period = `"site_id":1,"date_range":{"from":"2026-10-01","to":"2026-10-07"}`
	refused := &pgconn.PgError{Code: "22021", Message: "invalid byte sequence for encoding"}
	for route, body := range map[string]string{
		"/funnels/query":   `{` + period + `,"steps":[{"type":"page","match":"exact","value":"/"},{"type":"page","match":"exact","value":"/a"}]}`,
		"/journeys/query":  `{` + period + `,"steps":3,"limit":5}`,
		"/retention/query": `{` + period + `,"interval":"week"}`,
		"/vitals/query":    `{` + period + `}`,
		"/heatmaps/query":  `{` + period + `,"path":"/","device":"desktop"}`,
	} {
		for _, tt := range []struct {
			err    error
			status int
			body   string
		}{
			{errors.New("funnel step 1: ERROR: column does not exist"), http.StatusInternalServerError, "could not be completed"},
			{errors.New("retention failed to connect"), http.StatusInternalServerError, "could not be completed"},
			{errors.New("journey failed to connect"), http.StatusInternalServerError, "could not be completed"},
			{errors.New("heatmap failed to connect"), http.StatusInternalServerError, "could not be completed"},
			{errors.New("filter failed to connect"), http.StatusInternalServerError, "could not be completed"},
			{errors.New("from db.internal: failed to connect"), http.StatusInternalServerError, "could not be completed"},
			{errors.New("limit of connections reached"), http.StatusInternalServerError, "could not be completed"},
			{fmt.Errorf("resolve funnel step 1: %w", context.DeadlineExceeded), http.StatusServiceUnavailable, "execution time limit"},
			{fmt.Errorf("query: %w", refused), http.StatusBadRequest, `"a value contains a character that is not allowed"`},
		} {
			log := captureLog(t)
			queries := &failingQueries{err: tt.err}
			h := &handlers{query: queries, heatmaps: failingHeatmaps{tt.err}}
			mux := http.NewServeMux()
			mux.HandleFunc("POST /funnels/query", h.funnelRequest)
			mux.HandleFunc("POST /journeys/query", h.journeyRequest)
			mux.HandleFunc("POST /retention/query", h.retentionRequest)
			mux.HandleFunc("POST /vitals/query", h.vitalsRequest)
			mux.HandleFunc("POST /heatmaps/query", h.heatmapRequest)
			request := httptest.NewRequest(http.MethodPost, route, strings.NewReader(body))
			request = request.WithContext(context.WithValue(request.Context(), principalContextKey{}, Principal{AllSites: true, Scopes: []string{"stats:read"}}))
			response := httptest.NewRecorder()
			requestID(mux).ServeHTTP(response, request)
			if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.body) {
				t.Errorf("%s, %v: status=%d body=%s", route, tt.err, response.Code, response.Body)
			}
			if logged := strings.Contains(log.String(), `route="POST `+route+`"`); logged != (tt.status != http.StatusBadRequest) {
				t.Errorf("%s, %v: log %q", route, tt.err, log)
			}
		}
	}
}

func TestClosedConnectionIsNotLoggedAsAFailure(t *testing.T) {
	log := captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	serveQuery(&failingQueries{err: fmt.Errorf("query: %w", context.Canceled)}, ctx, "/api/private/query")
	if log.Len() != 0 {
		t.Fatalf("logged %s", log)
	}
}

// An export that fails after its first rows must not look complete.
func TestIncompleteCSVExportBreaksOff(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		log  string
	}{
		{"failed query", errors.New("connection reset"), "connection reset"},
		{"time limit", fmt.Errorf("query: %w", context.DeadlineExceeded), "deadline exceeded"},
	} {
		for _, http2 := range []bool{false, true} {
			log := captureLog(t)
			router := NewRouter(Deps{
				Config: config.Config{AdminAPIKey: "test-key", HTTPWriteTimeout: time.Minute, Tracking: config.TrackingMode{Mode: privacy.Identified}},
				Query:  &failingQueries{pages: 2, err: tt.err},
			})
			server := httptest.NewUnstartedServer(router)
			serverLog := &bytes.Buffer{}
			server.Config.ErrorLog = stdlog.New(serverLog, "", 0)
			server.EnableHTTP2 = http2
			server.StartTLS()
			request, err := http.NewRequest(http.MethodPost, server.URL+"/api/public/v1/query?format=csv&limit=all", strings.NewReader(`{"site_id":1,"period":"7d","metrics":["visitors"]}`))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer test-key")
			request.Header.Set("Content-Type", "application/json")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			server.Close()
			if response.StatusCode != http.StatusOK || (response.ProtoMajor == 2) != http2 || string(body) != "visitors\r\n1\r\n1\r\n" || err == nil {
				t.Errorf("%s, HTTP/%d: status=%d body=%q read error=%v, want the rows and an error", tt.name, response.ProtoMajor, response.StatusCode, body, err)
			}
			if !strings.Contains(log.String(), "CSV export stopped early") || !strings.Contains(log.String(), tt.log) || strings.Contains(log.String(), "panic") || serverLog.Len() != 0 {
				t.Errorf("%s: log=%q server log=%q", tt.name, log, serverLog)
			}
		}
	}
}

func TestCSVExportOfAClientThatLeftIsNotLogged(t *testing.T) {
	log := captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer func() {
		if recover() != http.ErrAbortHandler || log.Len() != 0 {
			t.Errorf("want an abort without a log line, got %q", log)
		}
	}()
	serveQuery(&failingQueries{pages: 1, err: fmt.Errorf("query: %w", context.Canceled)}, ctx, "/api/private/query?format=csv&limit=all")
}

func TestPanicIsLogged(t *testing.T) {
	log := captureLog(t)
	response := httptest.NewRecorder()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /broken/{id}", func(http.ResponseWriter, *http.Request) { panic("broken invariant") })
	recoverProblems(mux).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/broken/7", nil))
	if response.Code != http.StatusInternalServerError || !strings.Contains(log.String(), `route="GET /broken/{id}"`) || !strings.Contains(log.String(), "broken invariant") || !strings.Contains(log.String(), "TestPanicIsLogged") {
		t.Fatalf("status=%d log=%q", response.Code, log)
	}

	log.Reset()
	defer func() {
		if recover() != http.ErrAbortHandler || log.Len() != 0 {
			t.Fatalf("a deliberate abort must pass without a log line: %q", log)
		}
	}()
	recoverProblems(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestMCPToolFailureIsLogged(t *testing.T) {
	for _, tt := range []struct {
		err       error
		body, log string
	}{
		{errors.New("filter: connection reset"), "query failed", "connection reset"},
		{&QueryInputError{Detail: "at most 10 filters are allowed"}, "at most 10 filters are allowed", ""},
	} {
		log := captureLog(t)
		mux := http.NewServeMux()
		mux.Handle("POST /mcp", NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: &failingQueries{err: tt.err}}))
		request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_summary","arguments":{"site":1,"period":"7d"}}}`))
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("Content-Type", "application/json")
		ctx := context.WithValue(request.Context(), principalContextKey{}, Principal{AllSites: true, Scopes: []string{"stats:read"}})
		ctx = context.WithValue(ctx, registryContextKey{}, sites.Registry(mcpRegistry{1: {ID: 1, TZ: time.UTC}}))
		response := httptest.NewRecorder()
		requestID(mux).ServeHTTP(response, request.WithContext(ctx))
		if !strings.Contains(response.Body.String(), tt.body) || strings.Contains(response.Body.String(), "connection reset") {
			t.Errorf("%v: body=%s", tt.err, response.Body)
		}
		if tt.log == "" {
			if log.Len() != 0 {
				t.Errorf("logged %s", log)
			}
			continue
		}
		for _, want := range []string{tt.log, `route="POST /mcp"`, "request_id=" + response.Header().Get("X-Request-ID"), "tool=get_summary"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("log %q does not contain %q", log, want)
			}
		}
	}
}

// A handler that writes the generic problem itself hides the cause; it must
// use writeInternal.
func TestInternalProblemIsWrittenOnlyWhereItIsLogged(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "problem.go" {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if file == "router.go" {
			want = 1 // recoverProblems logs the panic itself
		}
		if got := strings.Count(string(source), "internalProblem()"); got != want {
			t.Errorf("%s calls internalProblem() %d times, want %d: use writeInternal", file, got, want)
		}
	}
}
