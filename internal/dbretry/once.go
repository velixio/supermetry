package dbretry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

const (
	askLimit    = 5 * time.Second // for one question; a stop has little time
	askLogEvery = time.Minute
)

var errInProgress = errors.New("the commit is still in progress")

// Once is a transaction that must not run a second time after it was committed, because
// nothing in its table would stop the same rows from being stored twice.
type Once struct {
	Pool    *pgxpool.Pool
	Options pgx.TxOptions
	What    string // the rows, for the log
	// Asking is told when a commit got no answer, and again after each question to the
	// database that did not settle it. Nil is fine.
	Asking func(error)
}

// Sample is a query for one of the rows that a transaction has written. It returns a
// boolean: whether the row is there. It is only asked after a restart, a crash or a failover,
// because a deletion can have taken the row since.
//
// A client can have sent the same span or point before, and then the row is there although
// the transaction is lost. Both have to come together with a crash, so this is left as it is.
type Sample struct {
	SQL  string
	Args []any
}

// Do runs write and commits. When the answer to the commit is missing, it asks the database
// what became of it, for as long as it takes until work ends. So an error means that nothing
// is stored, except when work has ended. write returns nil if it has written nothing. A stop
// that ctx knows from Tries or Outlast makes it ask at once, and then with short pauses.
func (o Once) Do(ctx, work context.Context, write func(context.Context, pgx.Tx) (*Sample, error)) error {
	tx, err := o.Pool.BeginTx(ctx, o.Options)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer Rollback(tx)
	var began transaction
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text, pg_postmaster_start_time(), now(), `+db.SilenceSettings).Scan(&began.id, &began.server, &began.at, nil, nil, nil, nil, nil); err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	sample, err := write(ctx, tx)
	if err != nil {
		return err
	}
	err = tx.Commit(ctx)
	if err == nil || sample == nil {
		return err
	}
	asking := o.Asking
	if asking == nil {
		asking = func(error) {}
	}
	asking(err)
	var logged time.Time
	stopping, pause := stoppingOf(ctx), FirstPause
	begun := stopping // nil once the stop is seen
	for {
		stored, known, askErr := o.ask(work, began, sample)
		var refused *pgconn.PgError
		switch {
		case stored:
			return nil
		case known && errors.As(err, &refused):
			return err
		case known:
			return &commitError{cause: err}
		}
		reason := errInProgress.Error()
		if askErr == nil {
			askErr = errInProgress
		} else {
			reason = Describe(askErr)
		}
		asking(askErr)
		if now := time.Now(); now.Sub(logged) >= askLogEvery {
			logged = now
			slog.Warn("a commit got no answer, asking the database what became of it", "rows", o.What, "error", reason)
		}
		select {
		case <-time.After(pause):
			pause = LongerPause(pause, stopping)
		case <-begun:
			begun, pause = nil, FirstPause
		case <-work.Done():
			return &commitError{cause: err, open: true}
		}
	}
}

// transaction names one. After a crash the database gives the ids that it had not written
// down again, usually at once.
type transaction struct {
	id     string
	server time.Time // when it was started
	at     time.Time // when the transaction began
}

func (o Once) ask(work context.Context, began transaction, sample *Sample) (stored, known bool, err error) {
	ctx, cancel := context.WithTimeout(work, askLimit)
	defer cancel()
	conn, err := o.Pool.Acquire(ctx) // one connection, because the pool can have several servers
	if err != nil {
		return false, false, err
	}
	defer conn.Release()
	var server time.Time
	var standby, recovered bool
	// The start time stays the same when PostgreSQL recovers from the crash of one of its
	// processes, but it then starts its statistics again.
	if err := conn.QueryRow(ctx, `select pg_postmaster_start_time(), pg_is_in_recovery(), coalesce(stats_reset >= $1, true) from pg_stat_bgwriter`, began.at).Scan(&server, &standby, &recovered); err != nil {
		return false, false, err
	}
	if standby {
		conn.Conn().Close(ctx) // the next one may be of the primary
		return false, false, errors.New("the database that answers is a standby, which can be behind")
	}
	// A server process can still be busy with a commit whose client is gone. After a crash the
	// id may be one that the database never recorded, which is an invalid parameter; the
	// transaction is over then too.
	var status *string
	err = conn.QueryRow(ctx, `select pg_xact_status($1::text::xid8)`, began.id).Scan(&status)
	var pgErr *pgconn.PgError
	if err != nil && !(errors.As(err, &pgErr) && pgErr.Code == "22023") {
		return false, false, err
	}
	switch {
	case status != nil && *status == "in progress":
		return false, false, nil
	case status != nil && *status == "aborted":
		return false, true, nil
	case status != nil && server.Equal(began.server) && !recovered:
		return true, true, nil
	}
	// This is a statement of its own, whose snapshot is taken after the end.
	err = conn.QueryRow(ctx, sample.SQL, sample.Args...).Scan(&stored)
	return stored, err == nil, err
}

// commitError is a commit that the connection broke. It is not about the rows.
type commitError struct {
	cause error
	open  bool // the outcome is not known
}

func (e *commitError) Error() string {
	if e.open {
		return "commit without an answer, the rows may be stored: " + e.cause.Error()
	}
	return "commit: " + e.cause.Error()
}

// Unanswered reports whether err leaves open if a transaction was committed, so that
// its rows may be stored.
func Unanswered(err error) bool {
	var commit *commitError
	return errors.As(err, &commit) && commit.open
}

// Unwrap adds what Blame takes for the fault of the database, whatever the cause is.
func (e *commitError) Unwrap() []error { return []error{e.cause, context.Canceled} }
