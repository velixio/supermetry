// Package scheduler runs periodic in-process jobs with PostgreSQL advisory-lock
// coordination between Supermetry instances.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

const (
	initialBackoff = time.Second
	maximumBackoff = 5 * time.Minute
	minimumPause   = time.Second
	longestFirst   = time.Hour
	unlockTimeout  = 5 * time.Second
)

// errUnlock marks an error of a run that was fine in itself.
var errUnlock = errors.New("unlock job")

// Clock creates tickers used to schedule jobs. It is replaceable in tests.
type Clock interface {
	NewTicker(time.Duration) Ticker
}

// Ticker delivers scheduled times and can be reset or stopped.
type Ticker interface {
	C() <-chan time.Time
	Reset(time.Duration)
	Stop()
}

// Job is a named periodic operation. It runs first after Every, but after an hour at
// most, because nothing remembers the last run: a server that starts again each day would
// never run a daily job.
type Job struct {
	Name       string
	Every      time.Duration
	RunOnStart bool
	Run        func(ctx context.Context) error
}

// Again is what Run of a job returns to have its next run after that time instead of
// Every. err is what went wrong in this run, or nil; it does not lengthen the pause.
// The lock is free in between.
func Again(after time.Duration, err error) error {
	return &again{after: max(after, minimumPause), err: err}
}

type again struct {
	after time.Duration
	err   error
}

func (a *again) Error() string {
	if a.err == nil {
		return "run again"
	}
	return a.err.Error()
}

func (a *again) Unwrap() error { return a.err }

// Scheduler runs jobs against a shared PostgreSQL pool.
type Scheduler struct {
	pool  *pgxpool.Pool
	clock Clock
	jobs  []Job
}

// New returns a scheduler for jobs. A nil clock uses the wall clock.
func New(pool *pgxpool.Pool, clk Clock, jobs ...Job) *Scheduler {
	if clk == nil {
		clk = wallClock{}
	}
	return &Scheduler{
		pool:  pool,
		clock: clk,
		jobs:  append([]Job(nil), jobs...),
	}
}

// Run starts one goroutine per job and blocks until ctx is cancelled.
// Advisory locks use a private coordination pool: retaining application-pool
// connections while callbacks acquire from that same pool can exhaust it.
// At most min(number of jobs, db.SecondPoolConns) extra connections are used.
// PostgreSQL must have capacity for both pools. Callbacks must honor cancellation.
func (s *Scheduler) Run(ctx context.Context) error {
	if len(s.jobs) == 0 || ctx.Err() != nil {
		<-ctx.Done()
		return nil
	}
	config := s.pool.Config()
	config.MaxConns = min(db.SecondPoolConns(config), int32(len(s.jobs)))
	config.MinConns, config.MinIdleConns = 0, 0
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["application_name"] += "/scheduler"
	locks, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("open scheduler coordination pool: %w", err)
	}
	// Workers release their lock sessions before this pool is closed. Closing
	// first could let another instance enter a still-running callback.
	defer locks.Close()
	var workers sync.WaitGroup
	for _, job := range s.jobs {
		job := job
		workers.Go(func() {
			s.runJob(ctx, locks, job)
		})
	}

	<-ctx.Done()
	workers.Wait()
	return nil
}

func (s *Scheduler) runJob(ctx context.Context, locks *pgxpool.Pool, job Job) {
	first := job.Every
	if !job.RunOnStart {
		first = min(first, longestFirst)
	}
	ticker := s.clock.NewTicker(first)
	defer ticker.Stop()

	backoff := initialBackoff
	run := func(first bool) {
		ran, err := s.tryRun(ctx, locks, job)
		pause := job.Every
		var soon *again
		switch {
		case errors.As(err, &soon):
			pause, backoff = soon.after, initialBackoff
		case err != nil:
			pause = backoff
			backoff = min(backoff*2, maximumBackoff)
		case ran:
			backoff = initialBackoff
		}
		if err != nil && (soon == nil || soon.err != nil || errors.Is(err, errUnlock)) && ctx.Err() == nil {
			slog.ErrorContext(ctx, "scheduled job failed", "job", job.Name, "error", err)
		}
		if !first || err != nil { // the ticker is new
			ticker.Reset(pause)
		}
	}
	if job.RunOnStart {
		select {
		case <-ctx.Done():
			return
		default:
		}
		run(true)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			run(false)
		}
	}
}

func (s *Scheduler) tryRun(ctx context.Context, locks *pgxpool.Pool, job Job) (ran bool, resultErr error) {
	conn, err := locks.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire connection for job %q: %w", job.Name, err)
	}
	defer conn.Release()

	var acquired bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtext('supermetry:job:' || $1))`, job.Name).Scan(&acquired); err != nil {
		// The server may have acquired the session lock before a cancellation
		// or transport error hid the result. Never return an uncertain session.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), unlockTimeout)
		defer cancel()
		closeErr := conn.Conn().Close(cleanupCtx)
		return false, errors.Join(fmt.Errorf("lock job %q: %w", job.Name, err), closeErr)
	}
	if !acquired {
		return false, nil
	}

	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), unlockTimeout)
		defer cancel()

		var unlocked bool
		unlockErr := conn.QueryRow(cleanupCtx, `select pg_advisory_unlock(hashtext('supermetry:job:' || $1))`, job.Name).Scan(&unlocked)
		if unlockErr == nil && unlocked {
			return
		}
		if unlockErr == nil {
			unlockErr = errors.New("advisory lock was not held")
		}
		closeErr := conn.Conn().Close(cleanupCtx)
		resultErr = errors.Join(resultErr, fmt.Errorf("%w %q: %w", errUnlock, job.Name, unlockErr), closeErr)
	}()

	if err := job.Run(ctx); err != nil {
		return true, fmt.Errorf("run job %q: %w", job.Name, err)
	}
	return true, nil
}

type wallClock struct{}

func (wallClock) NewTicker(d time.Duration) Ticker {
	return wallTicker{Ticker: time.NewTicker(d)}
}

type wallTicker struct {
	*time.Ticker
}

func (t wallTicker) C() <-chan time.Time { return t.Ticker.C }
