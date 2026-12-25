// Package dbretry holds what the writers of received data share: what a failed write
// says about its rows, and how to keep them until the database takes them.
package dbretry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/outage"
)

const (
	FirstPause   = 100 * time.Millisecond // doubles after each attempt
	LongestPause = 5 * time.Second
	FirstAttempt = 15 * time.Second // how long one attempt may take
	LongestTry   = 2 * time.Minute  // for a large write, when the database is slow
	StopAttempt  = 5 * time.Second  // the same during a stop, until one attempt was cut off by it

	rollbackLimit = 3 * time.Second
	slowAttempts  = 3 // that ran out of time with the longest limit, before DoOrSplit gives up
)

// Fault is what a failed write tells about the rows in it.
type Fault int

const (
	Unsure   Fault = iota // could be the rows or the database
	Database              // unreachable, busy or shutting down: nothing is wrong with the rows
	Rows                  // the database refuses the data
)

// Blame says whose fault a failed write is.
func Blame(err error) Fault {
	// First, because it can carry a code of the database too, such as that of a
	// refused login. Nothing was sent yet.
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return Database
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) == 5 {
		switch pgErr.Code[:2] {
		case "22", "23": // bad data, broken constraint (also: the site is gone)
			return Rows
		case "57":
			if strings.HasPrefix(pgErr.Message, "COPY from stdin failed") {
				return Unsure // the client could not encode a row
			}
			return Database
		case "08", "25", "40", "53", "55", "58":
			return Database
		case "42":
			// A table or a right is missing; the statements never vary with a row. By
			// decision this is tried again for as long as it takes: the rows wait until an
			// administrator has put it right, and the log says so each minute.
			return Database
		}
		return Unsure
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr) || pgconn.SafeToRetry(err) {
		return Database
	}
	return Unsure
}

// Describe names an error for the log. The text of an error about data can quote
// the data, so only its code or type is given.
func Describe(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.TrimSpace(fmt.Sprintf("SQLSTATE %s %s %s", pgErr.Code, pgErr.TableName, pgErr.ConstraintName))
	}
	if err != nil && Blame(err) == Database {
		return err.Error()
	}
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return fmt.Sprintf("%T", err)
}

// Rollback ends a transaction, also after its context has ended. A connection that does
// not answer in time is closed, and then the database ends the transaction. It does
// nothing after a commit.
func Rollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), rollbackLimit)
	defer cancel()
	_ = tx.Rollback(ctx)
}

// Keeper repeats a write until the database takes it. Only one goroutine uses it.
type Keeper struct {
	Log      outage.Log
	Stopping <-chan struct{}  // when closed, there is little time left: try at once
	Again    func(error) bool // whether to try again after an error; nil means Away
	First    time.Duration    // how long the first attempt may take; 0 means FirstAttempt
	Growing  bool             // an attempt that runs out of time gets twice as long the next time

	stopping bool // Stopping was seen
	cut      bool // an attempt was cut off during a stop
	// What DoOrSplit has learned: how long the first attempt gets, and how many rows a write
	// may have. 0 means what it is by default, and any number.
	limit time.Duration
	rows  int
}

// Away reports whether the database could not work, so that any rows would have failed.
func Away(err error) bool { return Blame(err) == Database }

// attempt runs write once. A connection that has gone silent must not use up the little time
// that a stop has, so from then on the attempt has StopAttempt left. The next one gets all
// the time there is: perhaps the write only takes longer than that.
func (k *Keeper) attempt(work context.Context, limit time.Duration, write func(context.Context) error) error {
	if k.cut {
		return write(work)
	}
	attempt, cancel := context.WithTimeout(work, limit)
	defer cancel()
	ended, over := make(chan struct{}), make(chan bool, 1)
	defer func() {
		close(ended)
		k.cut = <-over
	}()
	go func() {
		cut := false
		defer func() { over <- cut }()
		select {
		case <-k.Stopping:
		case <-ended:
			return
		}
		timer := time.NewTimer(StopAttempt)
		defer timer.Stop()
		select {
		case <-timer.C:
			cut = true
			cancel()
		case <-ended:
		}
	}()
	return write(attempt)
}

// slowError says that a write does not get done in the time it can have.
type slowError struct{ error }

func (e slowError) Unwrap() error { return e.error }

// Slow reports whether DoOrSplit gave up a write that could succeed with fewer rows.
func Slow(err error) bool {
	var slow slowError
	return errors.As(err, &slow)
}

// timedOut reports whether an attempt used up its time, or that of a statement_timeout
// which the administrator has set.
func timedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pgErr) && pgErr.Code == "57014"
}

// Do runs write until it returns nil or an error that is not to be tried again, with
// growing pauses. When work ends first, it returns the last error.
func (k *Keeper) Do(work context.Context, write func(context.Context) error) error {
	return k.do(work, write, 0)
}

// DoOrSplit is Do for a write of n rows. After some attempts in a row that ran out of time,
// although they had the most there is, it returns an error for which Slow is true, if the
// rows can be split. It remembers what time and what number of rows worked, see Rows.
func (k *Keeper) DoOrSplit(work context.Context, n int, write func(context.Context) error) error {
	return k.do(work, write, n)
}

// Rows is how many rows the next write should have at most; 0 means any number. It is less
// than what was too slow, and grows again while the writes are quick.
func (k *Keeper) Rows() int { return k.rows }

// learn takes in how long a write of n rows took of its limit.
func (k *Keeper) learn(n int, took, limit time.Duration) {
	quick := took < limit/4
	if k.Growing {
		k.limit = limit
		if quick {
			k.limit = limit / 2 // not below the default, see do
		}
	}
	if quick && k.rows > 0 && n >= k.rows {
		k.rows += (k.rows + 1) / 2
	}
}

// do is Do when n is 0.
func (k *Keeper) do(work context.Context, write func(context.Context) error, n int) error {
	slow := 0
	pause, limit := FirstPause, cmp.Or(k.First, FirstAttempt)
	if n > 0 {
		limit = max(limit, k.limit)
	}
	again := k.Again
	if again == nil {
		again = Away
	}
	for {
		began := time.Now()
		err := k.attempt(work, limit, write)
		if err == nil && n > 0 {
			k.learn(n, time.Since(began), limit)
		}
		if err == nil || !again(err) {
			k.Log.Ended()
			return err
		}
		if work.Err() != nil {
			return err
		}
		switch {
		case !timedOut(err):
			slow = 0
		case k.Growing && limit < LongestTry && errors.Is(err, context.DeadlineExceeded):
			limit = min(limit*2, LongestTry)
		default:
			slow++
		}
		k.Log.Failed(err)
		if n > 1 && slow >= slowAttempts {
			k.rows = n / 2
			return slowError{err}
		}
		stopping := k.Stopping
		if k.stopping {
			stopping = nil
		}
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
			pause = min(pause*2, LongestPause)
		case <-stopping:
			k.stopping, pause = true, FirstPause
		case <-work.Done():
		}
		timer.Stop()
		if work.Err() != nil {
			return err
		}
	}
}
