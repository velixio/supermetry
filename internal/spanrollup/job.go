package spanrollup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
)

const (
	// Every is how often the job looks for hours to roll.
	Every = time.Minute
	// closeSlack is how long after its end a local hour is rolled.
	closeSlack = 5 * time.Minute
	// For an hour after a local hour ends, spans of it still trickle in. During
	// that time it is rebuilt at most once per stragglerEvery, not every minute.
	stragglerFor   = time.Hour
	stragglerEvery = 10 * time.Minute
	// maxBackfill bounds the raw retention the job looks back over.
	maxBackfill = 15 * 24 * time.Hour
	// maxHoursPerSite bounds the work one run does for one site.
	maxHoursPerSite = 72
	// discoverEvery limits the raw scan for sites that have no rollup state.
	discoverEvery = 10 * time.Minute
	// recheckFor is how far back the check after a start looks. Older versions
	// went over an hour a second time for as long.
	recheckFor = 6 * time.Hour
	// recheckAfter is when it looks again: an older server can still have
	// written while this one started. By then its last hour is over.
	recheckAfter = time.Hour + 2*closeSlack
)

// Job returns the scheduler job that rolls closed local hours of every app
// project: hours that ended at least five minutes ago and have no done state
// within the raw retention, plus closed dirty hours of any age.
func Job(pool *pgxpool.Pool, registry sites.Registry, now func() time.Time) scheduler.Job {
	r := &runner{
		pool: pool, now: now, checked: map[int32]*recheck{},
		discovered: map[int32]time.Time{}, rolled: map[siteHour]time.Time{},
	}
	return scheduler.Job{Name: "span-rollups", Every: Every, Run: func(ctx context.Context) error {
		var errs []error
		for _, s := range registry.All() {
			if s.Kind != sites.KindApp || s.App == nil {
				continue
			}
			if err := r.site(ctx, s.ID, s.TZ); err != nil {
				slog.Error("span rollups", "site", s.ID, "error", err)
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}}
}

type runner struct {
	pool *pgxpool.Pool
	now  func() time.Time

	mu         sync.Mutex
	checked    map[int32]*recheck
	discovered map[int32]time.Time    // last raw scan for sites without state
	rolled     map[siteHour]time.Time // last rebuild of hours that closed a short time ago
}

// recheck says when the first check of a site was, and whether the second is done.
type recheck struct {
	first time.Time
	again bool
}

type siteHour struct {
	site int32
	hour time.Time
}

// justRolled reports whether this process rebuilt the hour a short time ago
// while spans of it still trickle in. It stays dirty and is due again later.
func (r *runner) justRolled(siteID int32, hour, end, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.rolled[siteHour{siteID, hour}]
	return ok && now.Before(end.Add(stragglerFor)) && now.Sub(at) < stragglerEvery
}

func (r *runner) noteRolled(siteID int32, hour, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, at := range r.rolled {
		if now.Sub(at) >= stragglerEvery {
			delete(r.rolled, k)
		}
	}
	r.rolled[siteHour{siteID, hour}] = now
}

// site rolls what is due for one site, oldest hour first, and stops at the
// first failure so later hours never get ahead of a failed one.
func (r *runner) site(ctx context.Context, siteID int32, loc *time.Location) error {
	if loc == nil {
		loc = time.UTC
	}
	now := r.now()
	r.mu.Lock()
	seen := r.checked[siteID]
	r.mu.Unlock()
	if seen == nil || !seen.again && now.Sub(seen.first) >= recheckAfter {
		if err := r.checkRecent(ctx, siteID, loc, now); err != nil {
			return err
		}
		next := &recheck{first: now}
		if seen != nil {
			next = &recheck{first: seen.first, again: true}
		}
		r.mu.Lock()
		r.checked[siteID] = next
		r.mu.Unlock()
	}
	due, err := r.due(ctx, siteID, loc, now)
	if err != nil {
		return err
	}
	for i, h := range due {
		if i >= maxHoursPerSite {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := recomputeHour(ctx, r.pool, siteID, loc, h, false); err != nil {
			return fmt.Errorf("hour %s: %w", h.Format("2006-01-02T15"), err)
		}
		r.noteRolled(siteID, h, r.now())
	}
	return nil
}

// Older writers left the previous hour done until a final pass, and rolled a
// dirty hour before it had ended. Check the last few hours, under the
// rebuild lock so another server sees any repair already made. Each app start
// contributes a second histogram row.
func (r *runner) checkRecent(ctx context.Context, siteID int32, loc *time.Location, now time.Time) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, int32(lockClass), siteID); err != nil {
			return fmt.Errorf("lock span rollups: %w", err)
		}
		rows, err := tx.Query(ctx, `
select local_hour from span_hour_state
where site_id = $1 and status = 'done' and local_hour between $2 and $3`,
			siteID, Wall(now.In(loc)).Add(-recheckFor), Wall(now.In(loc)))
		if err != nil {
			return err
		}
		hours, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
		if err != nil {
			return err
		}
		for _, h := range hours {
			end, ok := hourEnd(h, loc)
			if !ok {
				continue
			}
			if now.Before(end.Add(closeSlack)) {
				// Done before its end: the rest of the hour would never be added.
				if _, err := tx.Exec(ctx, `
update span_hour_state set status = 'dirty', updated_at = now()
where site_id = $1 and local_hour = $2 and status = 'done'`, siteID, h); err != nil {
					return fmt.Errorf("reopen span hour: %w", err)
				}
				continue
			}
			args, _ := RecomputeArgs(siteID, h, loc)
			if _, err := tx.Exec(ctx, `
update span_hour_state set status = 'dirty', updated_at = now()
where site_id = $1 and local_hour = $6 and status = 'done'
  and (select count(*) + count(*) filter (where is_segment and app_start_type is not null and app_start_bucket is not null)
       from spans where `+rangeFilter+`) >
      (select coalesce(sum(count), 0) from span_hourly where site_id = $1 and local_hour = $6)`, args...); err != nil {
				return fmt.Errorf("check recent span hour: %w", err)
			}
		}
		return nil
	})
}

// BeforeExpiry finishes pending hours before a span partition can be
// dropped, even if retention runs first after a long shutdown.
func BeforeExpiry(ctx context.Context, pool *pgxpool.Pool, siteID int32, loc *time.Location, cutoff time.Time) error {
	set, err := dirtyHours(ctx, pool, siteID, Wall(cutoff.In(loc)))
	if err != nil {
		return err
	}
	for _, h := range sorted(set) {
		if b := LocalHourBounds(h, loc); len(b) == 0 || b[0][0].Before(cutoff) {
			if err := recomputeHour(ctx, pool, siteID, loc, h, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func dirtyHours(ctx context.Context, pool *pgxpool.Pool, siteID int32, through time.Time) (map[time.Time]struct{}, error) {
	rows, err := pool.Query(ctx, `
select local_hour from span_hour_state
where site_id = $1 and status = 'dirty' and local_hour <= $2`, siteID, through)
	if err != nil {
		return nil, fmt.Errorf("read span hour state: %w", err)
	}
	set := map[time.Time]struct{}{}
	for rows.Next() {
		var h time.Time
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return nil, err
		}
		set[Wall(h)] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return set, nil
}

// due lists local hours to roll, ascending.
func (r *runner) due(ctx context.Context, siteID int32, loc *time.Location, now time.Time) ([]time.Time, error) {
	localNow := Wall(now.In(loc))
	set, err := dirtyHours(ctx, r.pool, siteID, localNow)
	if err != nil {
		return nil, err
	}

	for h := range set {
		if end, ok := hourEnd(h, loc); ok && (now.Before(end.Add(closeSlack)) || r.justRolled(siteID, h, end, now)) {
			delete(set, h)
		}
	}

	// New closed hours after the newest rolled hour.
	var last *time.Time
	if err := r.pool.QueryRow(ctx, `select max(local_hour) from span_hour_state where site_id = $1 and status = 'done'`, siteID).Scan(&last); err != nil {
		return nil, fmt.Errorf("read newest span hour: %w", err)
	}
	var first time.Time
	if last != nil {
		first = Wall(*last).Add(time.Hour)
		if floor := Wall(now.Add(-maxBackfill).In(loc)); first.Before(floor) {
			first = floor
		}
	} else {
		// Nothing rolled yet: find the oldest raw span, at most every
		// discoverEvery so a site without spans costs one cheap scan.
		r.mu.Lock()
		at, seen := r.discovered[siteID]
		if seen && now.Sub(at) < discoverEvery {
			r.mu.Unlock()
			return sorted(set), nil
		}
		r.discovered[siteID] = now
		r.mu.Unlock()
		var oldest *time.Time
		if err := r.pool.QueryRow(ctx, `select min(start_ts) from spans where site_id = $1 and start_ts >= $2`,
			siteID, now.Add(-maxBackfill)).Scan(&oldest); err != nil {
			return nil, fmt.Errorf("find oldest span: %w", err)
		}
		if oldest == nil {
			return sorted(set), nil
		}
		first = Wall(oldest.In(loc))
	}
	for h := first; len(set) < maxHoursPerSite*2; h = h.Add(time.Hour) {
		end, ok := hourEnd(h, loc)
		if ok && now.Before(end.Add(closeSlack)) {
			break
		}
		if !ok && h.After(localNow) {
			break
		}
		if ok && !r.justRolled(siteID, h, end, now) {
			set[h] = struct{}{}
		}
	}
	return sorted(set), nil
}

func sorted(set map[time.Time]struct{}) []time.Time {
	out := make([]time.Time, 0, len(set))
	for h := range set {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}
