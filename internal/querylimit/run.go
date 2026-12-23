package querylimit

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type (
	backgroundKey struct{}
	patientKey    struct{}
)

// Background marks the website reads under ctx as work of the server itself,
// such as alert rules and scheduled reports. They come before the reads of
// people, and wait as long as ctx allows.
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundKey{}, true)
}

// Patient makes the website reads under ctx wait as long as ctx allows. It is
// for exports, which cannot report an error after their first rows.
func Patient(ctx context.Context) context.Context {
	return context.WithValue(ctx, patientKey{}, true)
}

// Run runs fn in a transaction whose statements may each take timeout; 0 means
// no limit. It waits up to 30 seconds for a place and a connection. fn must not
// start another read. A nil Limiter runs fn at once.
func (l *Limiter) Run(ctx context.Context, pool *pgxpool.Pool, timeout time.Duration, fn func(pgx.Tx) error) error {
	r, _ := ctx.Value(reportKey{}).(*report)
	conn, leave, err := l.connect(ctx, pool, r)
	if err != nil {
		return err
	}
	defer leave()
	if r != nil && timeout > 0 {
		if timeout = min(timeout, r.left()); timeout <= 0 {
			return errTimeout
		}
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if timeout > 0 {
			if err := SetTimeout(ctx, tx, timeout); err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

func (l *Limiter) connect(ctx context.Context, pool *pgxpool.Pool, r *report) (*pgxpool.Conn, func(), error) {
	r.wait(1)
	defer r.wait(-1)
	leave, wait := func() {}, ctx
	if l != nil {
		k := l.kind
		if ctx.Value(backgroundKey{}) != nil {
			k = background
		}
		if k != background && ctx.Value(patientKey{}) == nil {
			var cancel context.CancelFunc
			wait, cancel = context.WithTimeout(ctx, l.wait)
			defer cancel()
		}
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

type reportKey struct{}

// report is the time that all reads of one report may take together. The clock
// stands still while one of them waits for a place.
type report struct {
	parent  *report // the report that this one is a part of, if any
	mu      sync.Mutex
	limit   time.Duration
	since   time.Time
	waiting int
}

// WithReport gives all reads under ctx together limit, not counting the time
// they wait. The context itself ends when that and the longest wait are over.
func (l *Limiter) WithReport(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	wait := maxWait
	if l != nil {
		wait = l.wait
	}
	parent, _ := ctx.Value(reportKey{}).(*report)
	ctx, cancel := context.WithTimeout(ctx, limit+wait)
	return context.WithValue(ctx, reportKey{}, &report{parent: parent, limit: limit, since: time.Now()}), cancel
}

func (r *report) wait(change int) {
	if r == nil {
		return
	}
	r.parent.wait(change)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.waiting == 0 {
		r.limit -= now.Sub(r.since)
	}
	r.waiting += change
	r.since = now
}

func (r *report) left() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiting > 0 {
		return r.limit
	}
	return r.limit - time.Since(r.since)
}
