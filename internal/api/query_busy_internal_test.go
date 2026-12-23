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
		write  func(http.ResponseWriter, error)
		err    error
		status int
		detail string
	}{
		"report":           {writeQueryError, busy, 503, "too many other queries are running"},
		"funnel step":      {writeQueryError, fmt.Errorf("funnel step 1: %w", busy), 503, "too many other queries are running"},
		"cohort":           {writeCohortError, busy, 503, "too many other queries are running"},
		"revenue":          {writeRevenueError, busy, 503, "too many other queries are running"},
		"time limit":       {writeQueryError, timeout, 503, "the query exceeded its execution time limit"},
		"client's mistake": {writeQueryError, errors.New("limit must be positive"), 400, "limit must be positive"},
		"other":            {writeRevenueError, errors.New("broken"), 500, ""},
	} {
		w := httptest.NewRecorder()
		c.write(w, c.err)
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
