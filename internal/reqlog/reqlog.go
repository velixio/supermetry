// Package reqlog logs requests that failed inside the server.
package reqlog

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
)

// Failure logs the cause of a failed request with its route pattern and request
// ID. It leaves out the path and the query, which can hold visitor data. A
// client that went away is not a failure.
func Failure(w http.ResponseWriter, r *http.Request, message string, cause error, attrs ...any) {
	if errors.Is(cause, context.Canceled) && r.Context().Err() != nil {
		return
	}
	slog.Error(message, append(Attrs(w, r), append(attrs, "error", cause)...)...)
}

// Attrs names the request in a log line.
func Attrs(w http.ResponseWriter, r *http.Request) []any {
	return []any{"route", r.Pattern, "request_id", w.Header().Get("X-Request-ID")}
}
