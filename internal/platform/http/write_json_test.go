package platformhttp

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An answer that cannot be encoded must not arrive as 200 with an empty body.
func TestAnswerThatCannotBeEncodedIsAnInternalError(t *testing.T) {
	log := captureLogs(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/private/orgs/{org}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"value": math.Inf(1)})
	})
	response := httptest.NewRecorder()
	response.Header().Set("X-Request-ID", "abc123")
	keepRequest(mux).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/private/orgs/7", nil))
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(response.Body.String(), "the request could not be completed") {
		t.Fatalf("status=%d type=%q body=%q", response.Code, response.Header().Get("Content-Type"), response.Body)
	}
	if line := log.String(); !strings.Contains(line, "unsupported value") || !strings.Contains(line, `route="GET /api/private/orgs/{org}" request_id=abc123`) {
		t.Fatalf("log = %q", line)
	}
}
