package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type csvDeadlineRecorder struct {
	*httptest.ResponseRecorder
	writeDeadlineCleared bool
}

func (r *csvDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.writeDeadlineCleared = deadline.IsZero()
	return nil
}

type csvQueryStub struct {
	queryService
	response QueryResponse
	err      error
}

func (q csvQueryStub) Query(context.Context, QueryRequest) (QueryResponse, error) {
	return q.response, q.err
}

func TestCSVVerifiedScopeHeaders(t *testing.T) {
	for _, tc := range []struct {
		name                string
		streaming, verified bool
	}{
		{"verified direct", false, true}, {"verified streaming", true, true},
		{"ordinary direct", false, false}, {"ordinary streaming", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := QueryResponse{Columns: []string{"page", "visitors"}, Rows: []map[string]any{{"page": "/public", "visitors": 2}}}
			if tc.verified {
				response.Meta.Privacy = &QueryPrivacy{View: "verified_paths", Coverage: "verified_only", PathSanitizerVersion: 1, PolicyId: "verified-policy", UnverifiedExcluded: true, ImportsExcluded: true}
			}
			w := httptest.NewRecorder()
			if tc.streaming {
				streamQueryCSV(w, httptest.NewRequest("GET", "/query", nil), csvQueryStub{response: response}, QueryRequest{}, "site-query.csv")
			} else {
				writeCSV(w, response, "site-query.csv")
			}
			result := w.Result() // Snapshot headers at the first body write/flush.
			defer result.Body.Close()
			wantFilename := `attachment; filename="site-query.csv"`
			if tc.verified {
				wantFilename = `attachment; filename="site-query-verified-only.csv"`
				for key, want := range map[string]string{
					"X-Supermetry-Privacy-Scope":                  "verified-only",
					"X-Supermetry-Privacy-Path-Sanitizer-Version": "1",
					"X-Supermetry-Privacy-Policy-Id":              "verified-policy",
					"X-Supermetry-Privacy-Unverified-Excluded":    "true",
					"X-Supermetry-Privacy-Imports-Excluded":       "true",
				} {
					if got := result.Header.Get(key); got != want {
						t.Errorf("%s=%q want %q", key, got, want)
					}
				}
			} else if result.Header.Get("X-Supermetry-Privacy-Scope") != "" {
				t.Fatal("ordinary CSV marked verified")
			}
			if got := result.Header.Get("Content-Disposition"); got != wantFilename {
				t.Errorf("filename=%q want %q", got, wantFilename)
			}
			if got := w.Body.String(); got != "page,visitors\r\n/public,2\r\n" {
				t.Errorf("CSV body=%q", got)
			}
		})
	}
}

func TestCSVFailedQueryHasNoSuccessScope(t *testing.T) {
	w := httptest.NewRecorder()
	streamQueryCSV(w, httptest.NewRequest("GET", "/query", nil), csvQueryStub{err: ErrAnonymousHistory}, QueryRequest{}, "site-query.csv")
	if w.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Supermetry-Privacy-Scope") != "" || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("failed query has export headers: %v", w.Header())
	}
}

func TestStreamQueryCSVClearsWriteDeadline(t *testing.T) {
	w := &csvDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	streamQueryCSV(w, httptest.NewRequest("GET", "/query", nil), csvQueryStub{response: QueryResponse{
		Columns: []string{"page"}, Rows: []map[string]any{{"page": "/"}},
	}}, QueryRequest{}, "site-query.csv")
	if !w.writeDeadlineCleared {
		t.Fatal("streaming CSV did not clear the server write deadline")
	}
}

// endlessQueries has another full page after each one.
type endlessQueries struct {
	queryService
	pages int
}

func (q *endlessQueries) Query(context.Context, QueryRequest) (QueryResponse, error) {
	q.pages++
	next, rows := "next", make([]map[string]any, csvPageSize)
	for i := range rows {
		rows[i] = map[string]any{"visitors": 1}
	}
	return QueryResponse{Columns: []string{"visitors"}, Rows: rows, NextCursor: &next}, nil
}

func TestCSVExportNamesItsRowLimit(t *testing.T) {
	service, w := &endlessQueries{}, httptest.NewRecorder()
	streamQueryCSV(w, httptest.NewRequest("GET", "/query", nil), service, QueryRequest{}, "site-query.csv")
	if limit := w.Result().Header.Get("X-Supermetry-Row-Limit"); limit != "100000" {
		t.Errorf("X-Supermetry-Row-Limit = %q, want 100000", limit)
	}
	if lines := strings.Count(w.Body.String(), "\r\n"); lines != 100001 || service.pages != 100 {
		t.Errorf("%d lines from %d pages, want a header and 100000 rows from 100", lines, service.pages)
	}
}
