package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestClosedConnectionIsNotLoggedAsAFailure(t *testing.T) {
	log := captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	serveQuery(&failingQueries{err: fmt.Errorf("query: %w", context.Canceled)}, ctx, "/api/private/query")
	if log.Len() != 0 {
		t.Fatalf("logged %s", log)
	}
}

func TestIncompleteCSVExportIsLogged(t *testing.T) {
	log := captureLog(t)
	response := serveQuery(&failingQueries{pages: 1, err: errors.New("connection reset")}, context.Background(), "/api/private/query?format=csv&limit=all")
	if response.Code != http.StatusOK || !strings.Contains(log.String(), "CSV export stopped early") || !strings.Contains(log.String(), "connection reset") {
		t.Fatalf("status=%d log=%q", response.Code, log)
	}
}

func TestPanicIsLogged(t *testing.T) {
	log := captureLog(t)
	response := httptest.NewRecorder()
	recoverProblems(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("broken invariant") })).
		ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusInternalServerError || !strings.Contains(log.String(), "broken invariant") || !strings.Contains(log.String(), "TestPanicIsLogged") {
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
	log := captureLog(t)
	if err := mcpInternalError("query failed", errors.New("connection reset")); err.Error() != "query failed" || !strings.Contains(log.String(), "connection reset") {
		t.Fatalf("error=%v log=%q", err, log)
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
