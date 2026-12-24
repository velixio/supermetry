// Package querylimit bounds database reads that a person can make expensive: a
// time limit that PostgreSQL enforces, and the number of reads that run at
// once. Website analytics and App Monitoring share the places (see Places).
package querylimit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/semaphore"
)

const (
	// DefaultTimeout is the time limit when none is configured.
	DefaultTimeout = 10 * time.Second
	// maxWait bounds the wait for a place; see also Within.
	maxWait = 30 * time.Second
	// answerTime is what Within keeps for writing the answer.
	answerTime = 5 * time.Second
	// rollbackTimeout bounds the end of a read whose client is gone.
	rollbackTimeout = 5 * time.Second
)

var (
	errTimeout = errors.New("the query exceeded its execution time limit")
	errBusy    = errors.New("no place for the query came free in time")
)

// Detail is the text for the client when err means that a read reached its time
// limit or got no place in time. It is empty for other errors.
func Detail(err error) string {
	switch {
	case IsBusy(err):
		return "too many other queries are running; try again in a moment"
	case IsTimeout(err):
		return "the query exceeded its execution time limit; choose a shorter period or add a filter"
	}
	return ""
}

// IsBusy reports whether err means that a query got no place in time.
func IsBusy(err error) bool { return errors.Is(err, errBusy) }

// IsTimeout reports whether err means that a query reached its time limit.
func IsTimeout(err error) bool {
	if errors.Is(err, errTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && pgError.Code == "57014"
}

// customPlans makes PostgreSQL plan each statement for its own values. By
// default it changes to one plan for all values after a statement has run five
// times on a connection. That plan does not know the site, the period or which
// filters are empty, and is much slower for the App Monitoring reads. For a
// table of raw rows it also opens the partitions of all retention classes and
// days, and the connection keeps what it learned about them in memory.
const customPlans = "; set local plan_cache_mode = force_custom_plan"

// SetTimeout limits each later statement of tx to timeout, and has each planned
// for its own values.
func SetTimeout(ctx context.Context, tx pgx.Tx, timeout time.Duration) error {
	// Rounded up: the time of a report must be used up when its last statement
	// ends at the limit, and 0 would mean no limit.
	ms := max((timeout + time.Millisecond - 1).Milliseconds(), 1)
	if _, err := tx.Exec(ctx, "set local statement_timeout = '"+strconv.FormatInt(ms, 10)+"ms'"+customPlans); err != nil {
		return fmt.Errorf("set query statement timeout: %w", err)
	}
	return nil
}

// DB is what a read needs. The pool itself is one, without any limit.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Limiter bounds one kind of reads of one process. A read holds one place and
// one connection from its first statement to its last.
type Limiter struct {
	places  *Places
	kind    kind
	timeout time.Duration
	wait    time.Duration
	share   int64 // places one caller can hold; 0 means no share of its own

	mu      sync.Mutex
	callers map[string]*caller
}

type caller struct {
	slots *semaphore.Weighted
	reads int // running and waiting
}

// New returns the App limiter of places of its own, for a pool of maxConns
// connections.
func New(maxConns int32, timeout time.Duration) *Limiter {
	return NewPlaces(maxConns).App(timeout)
}

// App returns the limiter of the App Monitoring reads. One caller gets at most
// half of the places, rounded up.
func (p *Places) App(timeout time.Duration) *Limiter {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Limiter{places: p, kind: app, timeout: timeout, wait: min(3*timeout, maxWait),
		share: (min(p.total, maxPerKind) + 1) / 2, callers: map[string]*caller{}}
}

// Website returns the limiter of the website analytics reads. Its reads bring
// their own time limit, usually timeout; see Run.
func (p *Places) Website(timeout time.Duration) *Limiter {
	return &Limiter{places: p, kind: website, timeout: timeout, wait: maxWait}
}

// Within makes the wait, the time limit and the answer fit into the time the
// server gives a response, so that a client gets the 503 and not a closed
// connection. The wait is at least a second, also when the time limit alone
// does not fit.
func (l *Limiter) Within(response time.Duration) *Limiter {
	l.wait = max(min(l.wait, response-l.timeout-answerTime), time.Second)
	return l
}

type callerKey struct{}

// WithCaller names who the reads under ctx are for. Reads without a caller
// count as one caller.
func WithCaller(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, callerKey{}, name)
}

// Begin starts a read. It waits up to three times the time limit, at most 30
// seconds, for a place and a connection: a page of the dashboard sends several
// reads at once, and on a small server they run one after the other. The reads of
// one request wait that long together (see PerRequest). After that,
// all statements of the read together may take the time limit. The caller must
// call done, which may be called more than once, and must close the rows of one
// statement before the next. A nil Limiter returns the pool, for background
// jobs and tests.
func (l *Limiter) Begin(ctx context.Context, pool *pgxpool.Pool) (db DB, done func(), err error) {
	if l == nil {
		return pool, func() {}, nil
	}
	s := scopeOf(ctx)
	s.wait(1)
	waiting := true
	stopWaiting := func() {
		if waiting {
			waiting = false
			s.wait(-1)
		}
	}
	defer stopWaiting()
	wait, cancel := waitContext(ctx, s, l)
	defer cancel()
	name, _ := ctx.Value(callerKey{}).(string)
	leave, err := l.enter(wait, name)
	if err != nil {
		return nil, nil, waitError(ctx, err)
	}
	conn, err := pool.Acquire(wait)
	if err != nil {
		leave()
		return nil, nil, waitError(ctx, err)
	}
	stopWaiting()
	timeout := l.timeout
	if left, limited := s.left(); limited {
		timeout = min(timeout, left)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		leave()
		return nil, nil, fmt.Errorf("begin query: %w", err)
	}
	var once sync.Once
	return &read{tx: tx, end: time.Now().Add(timeout), slack: l.timeout / 10}, func() {
		once.Do(func() {
			// Also when ctx has ended, so that the connection can be used again.
			// If ctx ended during a statement, pgx has cancelled the statement and
			// closed the connection, and the pool replaces it.
			end, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
			defer cancel()
			_ = tx.Rollback(end)
			conn.Release()
			leave()
		})
	}, nil
}

// waitError tells a wait that took too long from a client that is gone.
func waitError(ctx context.Context, err error) error {
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return errBusy
	}
	return fmt.Errorf("wait to query: %w", err)
}

// enter takes a place. The caller's own share comes first, so that the reads of
// one caller wait for each other and not in front of everyone else's.
func (l *Limiter) enter(ctx context.Context, name string) (leave func(), err error) {
	if l.share == 0 {
		if err := l.places.acquire(ctx, l.kind); err != nil {
			return nil, err
		}
		return func() { l.places.release(l.kind) }, nil
	}
	l.mu.Lock()
	c := l.callers[name]
	if c == nil {
		c = &caller{slots: semaphore.NewWeighted(l.share)}
		l.callers[name] = c
	}
	c.reads++
	l.mu.Unlock()
	forget := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if c.reads--; c.reads == 0 {
			delete(l.callers, name)
		}
	}
	if err := c.slots.Acquire(ctx, 1); err != nil {
		forget()
		return nil, err
	}
	if err := l.places.acquire(ctx, l.kind); err != nil {
		c.slots.Release(1)
		forget()
		return nil, err
	}
	return func() {
		l.places.release(l.kind)
		c.slots.Release(1)
		forget()
	}, nil
}

// read is the DB of one limited read.
type read struct {
	tx    pgx.Tx
	end   time.Time
	set   time.Duration // the statement_timeout in force; 0 before the first statement
	slack time.Duration
}

// arm sets the statement timeout to the time that is left. It saves the round
// trip while the one in force is at most slack too long.
func (r *read) arm(ctx context.Context) error {
	left := time.Until(r.end)
	if left <= 0 {
		return errTimeout
	}
	if r.set != 0 && r.set-left <= r.slack {
		return nil
	}
	if err := SetTimeout(ctx, r.tx, left); err != nil {
		return err
	}
	r.set = left
	return nil
}

func (r *read) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := r.arm(ctx); err != nil {
		return nil, err
	}
	return r.tx.Query(ctx, sql, args...)
}

func (r *read) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := r.arm(ctx); err != nil {
		return failedRow{err}
	}
	return r.tx.QueryRow(ctx, sql, args...)
}

type failedRow struct{ err error }

func (r failedRow) Scan(...any) error { return r.err }
