package appingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/dropstats"
)

// How the writer keeps accepted events while the database is away: it tries a
// batch again, with growing pauses, until it is stored. The events stay in their
// places of the intake meanwhile, so a long outage fills the queue and the front
// doors refuse new events instead of accepting ones that would be lost.
const (
	firstPause    = 100 * time.Millisecond
	longestPause  = 5 * time.Second
	firstAttempt  = 15 * time.Second
	longestTry    = 2 * time.Minute // a slow database gets more time per attempt
	retryLogEvery = time.Minute
)

// Run flushes on batch size and on an interval until ctx ends, then stores what
// is left. It returns within the shutdown limit; events it could not store by
// then are lost, counted and logged.
func (w *Writer) Run(ctx context.Context) error {
	// work outlives ctx by the shutdown limit, so a write under way at shutdown
	// is not cut short.
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() {
		w.in.close()
		time.AfterFunc(w.shutdownLimit, stop)
	})()

	ticker := time.NewTicker(w.flushEvery)
	defer ticker.Stop()
	var batch []Queued // grows with traffic, up to batchSize
	for work.Err() == nil {
		select {
		case q := <-w.in.ch:
			if batch = append(batch, q); len(batch) < w.batchSize {
				continue
			}
		case <-ticker.C:
		case <-ctx.Done():
			w.in.close()
			if batch = w.fill(batch); len(batch) == 0 {
				stop() // everything is written
			}
		}
		if len(batch) == 0 {
			batch = nil // a quiet interval: give a burst's buffer back
			continue
		}
		left := w.deliver(ctx, work, batch)
		clear(batch)                       // do not keep written events alive
		batch = append(batch[:0], left...) // some are left only when work ended
	}
	w.reportAbandoned(batch)
	return nil
}

// reportAbandoned gives up on batch and the rest of the queue at the end of the
// shutdown, and says how many events that were.
func (w *Writer) reportAbandoned(batch []Queued) {
	lost := 0
	for batch = w.fill(batch); len(batch) > 0; batch = w.fill(nil) {
		lost += len(batch)
		w.in.lose(batch, dropstats.AppRateLimited)
		w.in.settle(len(batch))
	}
	if lost > 0 || w.unclear > 0 {
		slog.Error("app event writer stopped before everything was stored", "lost", lost, "unclear", w.unclear)
	}
}

// fill tops batch up with queued events, without waiting for any.
func (w *Writer) fill(batch []Queued) []Queued {
	for len(batch) < w.batchSize {
		select {
		case q := <-w.in.ch:
			batch = append(batch, q)
		default:
			return batch
		}
	}
	return batch
}

// deliver tries a batch until every event is stored or refused for good. It
// returns events only when work ends first.
func (w *Writer) deliver(ctx, work context.Context, batch []Queued) []Queued {
	pause, limit := firstPause, w.attemptLimit
	stopping := ctx.Done()
	var since, logged time.Time
	for {
		left, err := w.store(work, limit, batch)
		if len(left) == 0 {
			if !since.IsZero() {
				slog.Info("app events are stored again", "after", time.Since(since).Round(time.Millisecond))
			}
			return nil
		}
		batch = left
		if work.Err() != nil {
			return batch
		}
		now := time.Now()
		if since.IsZero() {
			since = now
		}
		if now.Sub(logged) >= retryLogEvery {
			logged = now
			slog.Warn("app event write failed, the events are kept and tried again",
				"events", len(batch), "waiting", w.in.places.Load(), "error", describe(err))
		}
		if errors.Is(err, context.DeadlineExceeded) {
			limit = min(limit*2, longestTry)
		}
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
			pause = min(pause*2, longestPause)
		case <-stopping: // try at once, there is little time left
			stopping, pause = nil, firstPause
		case <-work.Done():
		}
		timer.Stop()
		// More events in the batch also tell a bad event from a database that
		// refuses everything.
		batch = w.fill(batch)
	}
}

// store writes a batch. When the database refuses it for something other than
// its own state, the batch is halved until the bad events stand alone, so they
// neither hold up nor take down the others. It returns the events to try again.
func (w *Writer) store(ctx context.Context, limit time.Duration, batch []Queued) ([]Queued, error) {
	parts := [][]Queued{batch}
	var bad, unsure []Queued
	var badErr, unsureErr error
	stored := false
	defer func() {
		if len(bad) > 0 {
			slog.Error("app events dropped, the database refuses them", "events", len(bad), "error", describe(badErr))
			w.in.lose(bad, dropstats.AppInvalid)
			w.in.settle(len(bad))
		}
	}()
	for len(parts) > 0 {
		part := parts[len(parts)-1]
		parts = parts[:len(parts)-1]
		err := w.attempt(ctx, limit, part)
		if err != nil && len(part) == 1 && blame(err) != faultDatabase {
			// The failure may come from something the writer remembered, such as a
			// partition that is gone. It forgot that, so a second try decides.
			err = w.attempt(ctx, limit, part)
		}
		fault := blame(err)
		switch {
		case err == nil:
			stored = true
			w.in.settle(len(part))
		case errors.Is(err, errUnclear):
			w.unclear += len(part)
			w.in.settle(len(part))
		case fault == faultDatabase:
			left := append(unsure, part...)
			for i := len(parts) - 1; i >= 0; i-- {
				left = append(left, parts[i]...)
			}
			return left, err
		case len(part) > 1:
			mid := len(part) / 2
			parts = append(parts, part[mid:], part[:mid])
		case fault == faultEvent:
			bad, badErr = append(bad, part[0]), err
		default:
			unsure, unsureErr = append(unsure, part[0]), err
		}
	}
	if stored && len(unsure) > 0 {
		// The database took others in the same pass, so these are at fault.
		bad, badErr = append(bad, unsure...), unsureErr
		return nil, nil
	}
	return unsure, unsureErr
}

// attempt writes one part in one transaction. An error means that nothing of it
// is stored, except errUnclear.
func (w *Writer) attempt(ctx context.Context, limit time.Duration, part []Queued) error {
	one, cancel := context.WithTimeout(ctx, limit)
	err := w.flush(one, part)
	cancel()
	var unclear *unclearCommit
	if !errors.As(err, &unclear) {
		return err
	}
	stored, err := w.committed(ctx, unclear)
	switch {
	case err != nil:
		return err
	case stored:
		return nil
	default:
		return unclear.cause
	}
}

// unclearCommit is a failure after the last statement of a batch: the commit was
// sent, or was about to be, and its answer is missing.
type unclearCommit struct {
	xid    string
	sample Queued // one event of the batch
	cause  error
}

func (e *unclearCommit) Error() string {
	return "commit of app events got no answer: " + describe(e.cause)
}

// errUnclear means that the writer had to stop before it knew the outcome of a
// commit.
var errUnclear = errors.New("commit outcome unknown")

// committed asks the database what became of a commit, for as long as it takes:
// writing the batch again without knowing could store every event twice.
func (w *Writer) committed(ctx context.Context, c *unclearCommit) (bool, error) {
	pause := firstPause
	var logged time.Time
	for {
		stored, known, err := w.askCommit(ctx, c)
		if known {
			return stored, nil
		}
		if now := time.Now(); now.Sub(logged) >= retryLogEvery {
			logged = now
			reason := "the commit is still in progress"
			if err != nil {
				reason = describe(err)
			}
			slog.Warn("app event commit got no answer, asking the database what became of it", "error", reason)
		}
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false, errUnclear
		}
		pause = min(pause*2, longestPause)
	}
}

func (w *Writer) askCommit(ctx context.Context, c *unclearCommit) (stored, known bool, err error) {
	one, cancel := context.WithTimeout(ctx, firstAttempt)
	defer cancel()
	// A server process can still be busy with a commit whose client is gone.
	// After a crash the id may be one the database never recorded; it reports
	// that as an invalid parameter, and the transaction is over in any case.
	var status *string
	err = w.pool.QueryRow(one, `select pg_xact_status($1::text::xid8)`, c.xid).Scan(&status)
	var pgErr *pgconn.PgError
	if err != nil && !(errors.As(err, &pgErr) && pgErr.Code == "22023") {
		return false, false, err
	}
	if status != nil && *status == "in progress" {
		return false, false, nil
	}
	// The transaction is over, so its rows answer the question. The status alone
	// would not: after a crash another transaction can have got the same id. This
	// needs a statement of its own, with a snapshot taken after the end.
	q := c.sample
	err = w.pool.QueryRow(one, `select exists(select 1 from app_events
where site_id = $1 and ts = $2 and event_id = $3 and received_at = $4)`, q.SiteID, q.Event.TS, q.Event.ID, q.ReceivedAt).Scan(&stored)
	return stored, err == nil, err
}

type fault int

const (
	faultUnsure   fault = iota // could be the event or the database
	faultDatabase              // unreachable, busy or shutting down: nothing is wrong with the events
	faultEvent                 // the database refuses the data
)

// blame says what a failed write tells about the events in it.
func blame(err error) fault {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) == 5 {
		switch pgErr.Code[:2] {
		case "22", "23": // bad data, broken constraint (also: the site is gone)
			return faultEvent
		case "57":
			if strings.HasPrefix(pgErr.Message, "COPY from stdin failed") {
				return faultUnsure // the client could not encode a row
			}
			return faultDatabase
		case "08", "25", "40", "53", "55", "58":
			return faultDatabase
		}
		return faultUnsure
	}
	var netErr net.Error
	var connectErr *pgconn.ConnectError
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, errUnclear) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr) || errors.As(err, &connectErr) || pgconn.SafeToRetry(err) {
		return faultDatabase
	}
	return faultUnsure
}

// describe names an error for the log. The text of an error about data can quote
// the data, so only its code or type is given.
func describe(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.TrimSpace(fmt.Sprintf("SQLSTATE %s %s %s", pgErr.Code, pgErr.TableName, pgErr.ConstraintName))
	}
	if err != nil && blame(err) == faultDatabase {
		return err.Error()
	}
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return fmt.Sprintf("%T", err)
}
