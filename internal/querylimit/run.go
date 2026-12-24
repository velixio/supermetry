package querylimit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type (
	backgroundKey struct{}
	patientKey    struct{}
	optionalKey   struct{}
)

// Background marks the website reads under ctx as work of the server itself,
// such as alert rules and scheduled reports. They come before the reads of
// people, and wait as long as ctx allows, or until the request that they are a
// part of must be answered.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// Patient makes the website reads under ctx wait as long as ctx allows, also in
// a request. It is for exports, which can only break off after their first rows,
// and whose connection has no write timeout.
func Patient(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, scopeKey{}, scope(&request{}))
	return context.WithValue(ctx, patientKey{}, true)
}

// optionalMargin is what an optional read leaves of the wait, so that the report
// can still be answered without it.
const optionalMargin = time.Second

// optionalLeast is how long an optional read may wait even if that uses up the
// margin, so that it takes a place that is free right now.
const optionalLeast = 250 * time.Millisecond

// optionalEnd is when an optional read that starts to wait now gives up, if the
// report is refused at refusal. It is before refusal as long as that is ahead.
func optionalEnd(now, refusal time.Time) time.Time {
	least := now.Add(min(optionalLeast, refusal.Sub(now)/2))
	if end := refusal.Add(-optionalMargin); end.After(least) {
		return end
	}
	return least
}

// Optional marks the reads under ctx as ones that a finished report can do
// without. They stop waiting shortly before the first of the people who wait for
// the report would be refused, but take a place that is free at once even when
// little of the wait is left. The caller gets the error of a wait that took too
// long (see IsBusy) and answers without the read. Start them after all reads that
// the report needs.
func Optional(ctx context.Context) context.Context {
	return context.WithValue(ctx, optionalKey{}, true)
}

// Run runs fn in a transaction whose statements may each take timeout; 0 means
// no limit. It waits up to 30 seconds for a place and a connection, together
// with the other reads of the request (see PerRequest). fn must not start
// another read. A nil Limiter runs fn at once.
func (l *Limiter) Run(ctx context.Context, pool *pgxpool.Pool, timeout time.Duration, fn func(pgx.Tx) error) error {
	conn, leave, err := l.connect(ctx, pool)
	if err != nil {
		return err
	}
	defer leave()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		return fn(&boundedTx{Tx: tx, timeout: timeout, scope: scopeOf(ctx)})
	})
}

// connect waits for a place of the limiter's kind and a connection.
func (l *Limiter) connect(ctx context.Context, pool *pgxpool.Pool) (*pgxpool.Conn, func(), error) {
	s := scopeOf(ctx)
	s.wait(1)
	defer s.wait(-1)
	wait, cancel := waitContext(ctx, s, l)
	defer cancel()
	leave := func() {}
	if l != nil {
		k := l.kindOf(ctx)
		if err := l.places.acquire(wait, k); err != nil {
			return nil, nil, waitError(ctx, err)
		}
		leave = func() { l.places.release(k) }
	}
	conn, err := pool.Acquire(wait)
	if err != nil {
		leave()
		return nil, nil, waitError(ctx, err)
	}
	return conn, func() { conn.Release(); leave() }, nil
}

// waitContext ends when a read of s that starts to wait now is refused.
func waitContext(ctx context.Context, s scope, l *Limiter) (context.Context, context.CancelFunc) {
	until := s.until(ctx, l)
	if ctx.Value(optionalKey{}) != nil {
		if until = s.refusal(ctx, l); !until.IsZero() {
			until = optionalEnd(time.Now(), until)
		}
	}
	if !until.IsZero() {
		return context.WithDeadline(ctx, until)
	}
	return ctx, func() {}
}

// kindOf is the queue in which a read under ctx waits.
func (l *Limiter) kindOf(ctx context.Context) kind {
	if ctx.Value(backgroundKey{}) != nil {
		return background
	}
	if l == nil {
		return website
	}
	return l.kind
}

// boundedTx gives each statement the time limit, and less when the report or
// the request has less time left.
type boundedTx struct {
	pgx.Tx
	timeout time.Duration // of each statement; 0 for none
	scope   scope
	set     time.Duration // the statement_timeout in force; 0 for none
}

func (t *boundedTx) arm(ctx context.Context) error {
	timeout := t.timeout
	if left, limited := t.scope.left(); limited && (timeout == 0 || left < timeout) {
		if left <= 0 {
			return errTimeout
		}
		timeout = left
	}
	// The round trip is saved while the limit in force is at most a tenth too long.
	if timeout == 0 || t.set != 0 && t.set-timeout <= t.set/10 {
		return nil
	}
	if err := SetTimeout(ctx, t.Tx, timeout); err != nil {
		return err
	}
	t.set = timeout
	return nil
}

// Begin starts a savepoint. Its transaction keeps its own note of the limit in
// force, because going back to the savepoint also undoes a limit set after it.
func (t *boundedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := t.arm(ctx); err != nil {
		return nil, err
	}
	inner, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &boundedTx{Tx: inner, timeout: t.timeout, scope: t.scope, set: t.set}, nil
}

func (t *boundedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := t.arm(ctx); err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, sql, args...)
}

func (t *boundedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := t.arm(ctx); err != nil {
		return failedRow{err}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *boundedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := t.arm(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, sql, args...)
}
