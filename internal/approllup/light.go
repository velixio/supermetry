package approllup

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
)

const (
	lightBudget = 5 * time.Second        // no app starts after it
	appLimit    = 2 * time.Second        // of one app, so a turn ends after 7 seconds at the latest
	cheapDay    = 200 * time.Millisecond // room for 25 such projects per minute
)

// Light rebuilds today's totals of small apps about a minute after this server has stored errors
// or sessions of them. What other servers store, and large apps, wait for the full job. Product
// events do not count: their reports read the open day live.
type Light struct {
	Pause     time.Duration // from the first stored row to the turn
	pool      *pgxpool.Pool
	registry  sites.Registry
	now       func() time.Time
	rebuild   func(context.Context, int32, time.Time) error
	mu        sync.Mutex
	apps      map[int32]*activity
	queue     []int32
	wake      chan struct{}
	lastError time.Time
}

type activity struct {
	queued, dirty, full, expensive bool
	first, last                    time.Time
}

func NewLight(pool *pgxpool.Pool, registry sites.Registry, now func() time.Time) *Light {
	l := &Light{Pause: time.Minute, pool: pool, registry: registry, now: now, apps: make(map[int32]*activity), wake: make(chan struct{}, 1)}
	l.rebuild = func(ctx context.Context, id int32, now time.Time) error {
		s, ok := registry.Site(id)
		if !ok || s.Kind != sites.KindApp || s.App == nil {
			return nil
		}
		_, err := RecomputeRecent(ctx, pool, []Target{{SiteID: id, TZ: s.TZ}}, now)
		return err
	}
	return l
}

// FullJob records the cost of today during the usual ten-minute run.
func (l *Light) FullJob() scheduler.Job {
	return job(l.pool, l.registry, l.now, l)
}

// Stored is called after commit, so a run cannot consume a notification
// before its rows are visible.
func (l *Light) Stored(id int32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.apps[id]
	if a == nil {
		a = &activity{}
		l.apps[id] = a
	}
	if !a.expensive || a.full {
		a.dirty = true
		l.enqueue(id, a)
	}
}

func (l *Light) enqueue(id int32, a *activity) {
	if a.queued {
		return
	}
	a.queued = true
	l.queue = append(l.queue, id)
	l.signal()
}

func (l *Light) signal() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// fullDay observes only today's pass. Swapping the state also prevents an
// overlapping light pass from overwriting the full job's measurement.
func (l *Light) fullDay(id int32, run func() error) error {
	l.mu.Lock()
	a := &activity{}
	if old := l.apps[id]; old != nil {
		*a = *old
	}
	a.full = true
	a.dirty = false
	l.apps[id] = a
	l.mu.Unlock()
	start := l.now()
	err := run()
	elapsed := l.now().Sub(start)
	l.mu.Lock()
	a.full = false
	a.expensive = err != nil || elapsed > cheapDay
	l.mu.Unlock()
	return err
}

func (l *Light) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-l.wake:
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(l.Pause):
			l.Refresh(ctx)
		}
	}
}

// Refresh runs on a single worker and takes one turn per pending app. New arrivals go behind the
// unfinished part of this turn, including arrivals during a rewrite.
func (l *Light) Refresh(ctx context.Context) {
	l.mu.Lock()
	select {
	case <-l.wake:
	default:
	}
	n := len(l.queue)
	l.mu.Unlock()
	if n == 0 {
		return
	}
	end := l.now().Add(lightBudget)
	for ; n > 0 && ctx.Err() == nil; n-- {
		start := l.now()
		if !start.Before(end) {
			break
		}
		id, a := l.next(start)
		if a == nil {
			continue
		}
		one, cancel := context.WithTimeout(ctx, appLimit)
		err := l.rebuild(one, id, start)
		cancel()
		elapsed := l.now().Sub(start)
		l.mu.Lock()
		a.expensive = err != nil || elapsed > cheapDay
		l.mu.Unlock()
		if err != nil && ctx.Err() == nil && (l.lastError.IsZero() || start.Sub(l.lastError) >= Every) {
			l.lastError = start
			slog.Error("refresh app totals failed, waiting for full run", "site", id, "error", err)
		}
	}
	l.mu.Lock()
	if len(l.queue) > 0 {
		l.signal()
	}
	l.mu.Unlock()
}

func (l *Light) next(start time.Time) (int32, *activity) {
	l.mu.Lock()
	defer l.mu.Unlock()
	id := l.queue[0]
	l.queue = l.queue[1:]
	a := l.apps[id]
	a.queued = false
	if !a.dirty || (a.expensive && !a.full) {
		return 0, nil
	}
	// Limit repeated rewrites of active installs and historical issue tags
	// after an hour of sustained traffic.
	if a.last.IsZero() || start.Sub(a.last) > Every {
		a.first = start
	}
	if a.full || start.Sub(a.first) >= time.Hour && start.Sub(a.last) < 3*time.Minute {
		l.enqueue(id, a)
		return 0, nil
	}
	a.dirty = false
	a.last = start
	return id, a
}
