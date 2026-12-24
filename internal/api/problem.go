package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"supermetry/internal/problemcode"
	"supermetry/internal/reqlog"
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
	if problem.Code == nil && problem.Detail != nil {
		if code, params := problemcode.Of(*problem.Detail); code != "" {
			problem.Code = &code
			if params != nil {
				problem.Params = &params
			}
		}
	}
	_ = json.NewEncoder(w).Encode(problem)
}

func badRequest(detail string) Problem {
	return newProblem(http.StatusBadRequest, "https://supermetry.com/problems/bad-request", "Bad request", detail)
}

func unauthorized() Problem {
	return newProblem(http.StatusUnauthorized, "https://supermetry.com/problems/unauthorized", "Unauthorized", "valid authentication is required")
}

// writeCheckFailed answers a request whose credential could not be checked. The
// authenticator has logged the cause.
func writeCheckFailed(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeProblem(w, newProblem(http.StatusServiceUnavailable, "https://supermetry.com/problems/sign-in-check-failed", "Service unavailable", "the sign-in, key or shared link could not be checked; try again"))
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
	reqlog.Failure(w, r, "API request failed", cause)
	writeProblem(w, internalProblem())
}

func errNotConfigured(service string) error {
	return errors.New("the " + service + " service is not configured")
}

func notFound(detail string) Problem {
	return newProblem(http.StatusNotFound, "https://supermetry.com/problems/not-found", "Not found", detail)
}
