package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
)

// RawRangeError refuses a report that reads raw data for a range that starts
// before the raw data still kept for the site. Every such report returns it,
// so the answer always has the same words and names the first usable date.
type RawRangeError struct {
	// AvailableFrom is the first civil date, in the site's time zone, a range may start on.
	AvailableFrom time.Time
	RetentionDays int
	// Cause is set when the refusal has its own sentinel, such as ErrSessionRawExpired.
	Cause error
}

func (e *RawRangeError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: raw data is available from %s", e.Cause, e.AvailableFrom.Format(time.DateOnly))
	}
	return fmt.Sprintf("date range must start on %s or later: this report reads raw data, which is available only within the site's %d-day raw retention window",
		e.AvailableFrom.Format(time.DateOnly), e.RetentionDays)
}

func (e *RawRangeError) Unwrap() error { return e.Cause }

// rawRangeProblem turns a RawRangeError anywhere in err's chain into the 400
// that carries the date in available_from.
func rawRangeProblem(err error) (Problem, bool) {
	var refused *RawRangeError
	if !errors.As(err, &refused) {
		return Problem{}, false
	}
	problem := newProblem(http.StatusBadRequest, "https://supermetry.com/problems/bad-request", "Bad request", refused.Error())
	problem.AvailableFrom = &openapi_types.Date{Time: refused.AvailableFrom}
	return problem, true
}
