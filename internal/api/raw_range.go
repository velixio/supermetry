package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/querylimit"
	"supermetry/internal/visitdays"
)

// RawRangeError refuses a report that reads single visits or events for a range that
// starts before those still kept for the site. Every such report returns it,
// so the answer always has the same words and names the first usable date.
type RawRangeError struct {
	// AvailableFrom is the first civil date, in the site's time zone, a range may start on.
	AvailableFrom time.Time
	// Cause is set when the refusal has its own sentinel, such as ErrSessionRawExpired.
	Cause error
}

func (e *RawRangeError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: details are available from %s", e.Cause, e.AvailableFrom.Format(time.DateOnly))
	}
	return fmt.Sprintf("date range must start on %s or later: this report needs the details of single visits, and those of earlier visits are no longer kept",
		e.AvailableFrom.Format(time.DateOnly))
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

// RequireVisits refuses a range with a day that has only totals, and names the first day from
// which on every visit is there. A report calls it after it has read the visits, in the same
// transaction; see visitdays.From.
func RequireVisits(ctx context.Context, db querylimit.DB, siteID int32, from, to time.Time) error {
	available, err := visitdays.From(ctx, db, siteID, from, to)
	if err != nil || available.IsZero() {
		return err
	}
	return &RawRangeError{AvailableFrom: available}
}
