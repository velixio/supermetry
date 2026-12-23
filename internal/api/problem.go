package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
)

func newProblem(status int, problemType, title, detail string) Problem {
	return Problem{
		Type:   problemType,
		Title:  title,
		Status: status,
		Detail: &detail,
	}
}

func writeProblem(w http.ResponseWriter, problem Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(problem.Status)
	_ = json.NewEncoder(w).Encode(problem)
}

func badRequest(detail string) Problem {
	return newProblem(http.StatusBadRequest, "https://supermetry.com/problems/bad-request", "Bad request", detail)
}

func unauthorized() Problem {
	return newProblem(http.StatusUnauthorized, "https://supermetry.com/problems/unauthorized", "Unauthorized", "valid authentication is required")
}

func forbidden(detail string) Problem {
	return newProblem(http.StatusForbidden, "https://supermetry.com/problems/forbidden", "Forbidden", detail)
}

func rateLimited() Problem {
	return newProblem(http.StatusTooManyRequests, "https://supermetry.com/problems/rate-limited", "Rate limit exceeded", "retry after the indicated delay")
}

func internalProblem() Problem {
	return newProblem(http.StatusInternalServerError, "https://supermetry.com/problems/internal", "Internal server error", "the request could not be completed")
}

// writeInternal answers 500. The response stays generic on purpose, so the
// cause goes to the server log; without it an operator cannot tell why a
// request failed.
func writeInternal(w http.ResponseWriter, r *http.Request, cause error) {
	logFailure(w, r, "API request failed", cause)
	writeProblem(w, internalProblem())
}

// logFailure logs a failed request with its route pattern, never its path or
// query, which can hold visitor data. A client that went away is not a failure.
func logFailure(w http.ResponseWriter, r *http.Request, message string, cause error) {
	if errors.Is(cause, context.Canceled) && r.Context().Err() != nil {
		return
	}
	slog.Error(message, "route", r.Pattern, "request_id", w.Header().Get("X-Request-ID"), "error", cause)
}

func errNotConfigured(service string) error {
	return errors.New("the " + service + " service is not configured")
}

func notFound(detail string) Problem {
	return newProblem(http.StatusNotFound, "https://supermetry.com/problems/not-found", "Not found", detail)
}
