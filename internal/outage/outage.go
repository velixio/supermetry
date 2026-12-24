// Package outage writes to the server log how long a background job cannot reach
// the database, without a line for each attempt.
package outage

import (
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const logEvery = time.Minute

// Log is for one job; only its loop uses it.
type Log struct {
	Start, Still, End string // the lines at its start, about once a minute, and at its end

	since, logged time.Time
}

// Failed notes a failed attempt.
func (l *Log) Failed(err error, more ...any) {
	attributes := append([]any{"error", text(err)}, more...)
	now := time.Now()
	switch {
	case l.since.IsZero():
		l.since = now
		slog.Warn(l.Start, attributes...)
	case now.Sub(l.logged) >= logEvery:
		slog.Warn(l.Still, append(attributes, "for", now.Sub(l.since).Round(time.Second))...)
	default:
		return
	}
	l.logged = now
}

// Ended notes an attempt that worked.
func (l *Log) Ended() {
	if !l.since.IsZero() {
		slog.Info(l.End, "after", time.Since(l.since).Round(time.Second))
	}
	l.since, l.logged = time.Time{}, time.Time{}
}

// text leaves out the details of PostgreSQL, which can quote a row.
func text(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Message + " (SQLSTATE " + refused.Code + ")"
	}
	return err.Error()
}
