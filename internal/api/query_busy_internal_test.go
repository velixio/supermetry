package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/config"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/testpg"
)

func TestBusyReportsAnswer503(t *testing.T) {
	pool, _ := testpg.New(t)
	limit := querylimit.New(1, 10*time.Millisecond)
	_, done, err := limit.Begin(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	_, _, busy := limit.Begin(context.Background(), pool)
	timeout := fmt.Errorf("query sessions: %w", context.DeadlineExceeded)
	for name, c := range map[string]struct {
		write  func(http.ResponseWriter, *http.Request, error)
		err    error
		status int
		detail string
	}{
		"report":           {writeQueryError, busy, 503, "too many other queries are running"},
		"funnel step":      {writeQueryError, fmt.Errorf("funnel step 1: %w", busy), 503, "too many other queries are running"},
		"cohort":           {writeCohortError, busy, 503, "too many other queries are running"},
		"revenue":          {writeRevenueError, busy, 503, "too many other queries are running"},
		"time limit":       {writeQueryError, timeout, 503, "the query exceeded its execution time limit"},
		"client's mistake": {writeQueryError, &QueryInputError{Detail: "limit must be positive"}, 400, "limit must be positive"},
		"other":            {writeRevenueError, errors.New("broken"), 500, ""},
	} {
		w := httptest.NewRecorder()
		c.write(w, httptest.NewRequest(http.MethodGet, "/", nil), c.err)
		var p Problem
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if w.Code != c.status || c.detail != "" && (p.Detail == nil || !strings.HasPrefix(*p.Detail, c.detail)) ||
			(c.status == 503) != (p.Type == "https://supermetry.com/problems/query-timeout") {
			t.Errorf("%s = %d %s", name, w.Code, w.Body)
		}
	}
}

type refusedQueries struct {
	queryService
	err error
}

func (q refusedQueries) Query(context.Context, QueryRequest) (QueryResponse, error) {
	return QueryResponse{}, q.err
}

func TestMCPNamesTheTimeLimitOfAWebsiteReport(t *testing.T) {
	handler := NewMCPHandler(MCPDeps{TrackingMode: privacy.Identified, Query: refusedQueries{err: fmt.Errorf("query: %w", context.DeadlineExceeded)}})
	body := callMCPApp(handler, "get_breakdown", `{"site":1,"period":"7d","dimension":"page","metrics":["visitors"]}`).Body.String()
	if !strings.Contains(body, "exceeded its execution time limit") || !strings.Contains(body, `"isError":true`) {
		t.Errorf("answer = %s", body)
	}
}

type placeQueries struct {
	queryService
	read func(context.Context) error
}

func (q placeQueries) Query(ctx context.Context, _ QueryRequest) (QueryResponse, error) {
	return QueryResponse{}, q.read(ctx)
}

// The answer must come before the server closes the connection.
func TestReportWithoutAPlaceAnswersWithinTheWriteTimeout(t *testing.T) {
	pool, _ := testpg.New(t)
	places := querylimit.NewPlaces(1)
	_, done, err := places.App(time.Minute).Begin(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	router := NewRouter(Deps{
		Config: config.Config{AdminAPIKey: "test-key", HTTPWriteTimeout: time.Second, Tracking: config.TrackingMode{Mode: privacy.Identified}},
		Query: placeQueries{read: func(ctx context.Context) error {
			return places.Website(0).Run(ctx, pool, time.Second, func(pgx.Tx) error { return nil })
		}},
	})
	r := httptest.NewRequest(http.MethodPost, "/api/public/v1/query", strings.NewReader(`{"site_id":1,"period":"7d","metrics":["visitors"]}`))
	r.Header.Set("Authorization", "Bearer test-key")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	start := time.Now()
	router.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || time.Since(start) > time.Second {
		t.Fatalf("after %v: %d %s", time.Since(start), w.Code, w.Body)
	}
}
