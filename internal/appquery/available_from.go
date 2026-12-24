package appquery

import (
	"context"
	"fmt"
	"time"
)

// firstRawDay is the first local day of which the raw rows are complete, or zero if the
// range starts after the retention cutoff. The day of the cutoff itself is complete only if
// the cutoff is its midnight.
func (w window) firstRawDay() time.Time {
	if !w.cutoff.After(w.dayStarts[0]) {
		return time.Time{}
	}
	if w.midnight(w.cutoffDay).Before(w.cutoff) {
		return w.cutoffDay.AddDate(0, 0, 1)
	}
	return w.cutoffDay
}

// firstStoredDay is the same for the stored daily totals, which exist for whole days only.
func (w window) firstStoredDay() time.Time {
	if !w.cutoffDay.After(w.fromDay) {
		return time.Time{}
	}
	return w.cutoffDay
}

func (w window) midnight(day time.Time) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, w.scope.loc())
}

// availableFrom returns day (see firstRawDay and firstStoredDay) as YYYY-MM-DD, or "" if it
// is zero or the project is so new that it never had older data.
func (q *Querier) availableFrom(ctx context.Context, w window, day time.Time) (string, error) {
	if day.IsZero() {
		return "", nil
	}
	lost := w.midnight(day)
	if w.cutoff.Before(lost) {
		lost = w.cutoff
	}
	var created time.Time
	if err := q.db.QueryRow(ctx, `select created_at from sites where id = $1`, w.scope.SiteID).Scan(&created); err != nil {
		if isNoRows(err) {
			return "", nil
		}
		return "", fmt.Errorf("read project start: %w", err)
	}
	if !created.Before(lost) {
		return "", nil
	}
	return day.Format(time.DateOnly), nil
}

// DataAvailableFrom returns the first full day (YYYY-MM-DD, in the site's time zone) of
// which a report has all events, or "" if the range starts no earlier. It is for the reads
// that return a list; the others have the day in their answer.
func (q *Querier) DataAvailableFrom(ctx context.Context, scope Scope, f Filter) (string, error) {
	w, err := q.window(scope, f)
	if err != nil {
		return "", err
	}
	return q.availableFrom(ctx, w, w.firstRawDay())
}

// AdoptionAvailableFrom is DataAvailableFrom for AdoptionReport, which reads stored days.
func (q *Querier) AdoptionAvailableFrom(ctx context.Context, scope Scope, f Filter) (string, error) {
	w, err := q.window(scope, f)
	if err != nil {
		return "", err
	}
	return q.availableFrom(ctx, w, w.firstStoredDay())
}
