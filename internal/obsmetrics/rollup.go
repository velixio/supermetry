package obsmetrics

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

	"supermetry/internal/db"
	"supermetry/internal/rawcoverage"
	"supermetry/internal/rowbatch"
	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
	"supermetry/internal/spanrollup"
)

const (
	// RollupEvery is how often the rollup job runs.
	RollupEvery = 5 * time.Minute
	// maxDirty bounds the in-memory set of late (site, time) marks; beyond it
	// overflow starts another check of the accepted lateness window.
	maxDirty = 10_000
	// Allow for crossing an hour boundary before the next scheduled run.
	lateAfter = time.Hour - RollupEvery
	// dirtyGrain groups late marks; every zone offset is a multiple of it, so
	// one grain never straddles two local hours.
	dirtyGrain = 15 * time.Minute
	// activeWindow is how far back a point makes a site worth recomputing.
	activeWindow = 2*time.Hour + 15*time.Minute
	// catchUp is the lookback of the first run after a start and of an
	// overflow.
	catchUp      = 24 * time.Hour
	recoveryStep = 6 * time.Hour

	rollupLockClass = 0x4d5248 // "MRH"
)

// rollupSQL replaces one site-local hour. $1 site, $2 the wall hour, $3/$4 the
// UTC bounds. Histogram buckets are summed element-wise per series in the
// same statement, so no row is updated after its insert. Sums stop at a limit: a
// project with absurd values must not make the statement fail. least and greatest
// skip NULL, hence the case: a gauge has no count, a histogram no value.
const rollupSQL = `
with pts as (
    select series_id,
           count(*)                                                   as samples,
           sum(case when value is not null then greatest(least(value, 1e300), -1e300) end) as value_sum,
           min(coalesce(value, min))                                  as value_min,
           max(coalesce(value, max))                                  as value_max,
           (array_agg(value order by ts desc) filter (where value is not null))[1] as value_last,
           case when sum(count) is not null then least(sum(count), 9223372036854775807) end as count,
           sum(case when sum is not null then greatest(least(sum, 1e300), -1e300) end) as sum
    from metric_points
    where site_id = $1 and ts >= $3 and ts < $4
    group by series_id
), buckets as (
    select series_id, array_agg(total order by i) as bucket_counts
    from (
        select p.series_id, u.i, least(sum(u.c), 9223372036854775807)::bigint as total
        from metric_points p, unnest(p.bucket_counts) with ordinality as u(c, i)
        where p.site_id = $1 and p.ts >= $3 and p.ts < $4 and p.bucket_counts is not null
        group by p.series_id, u.i
    ) t
    group by series_id
)
insert into metric_hourly (site_id, series_id, hour, samples, value_sum, value_min, value_max, value_last, count, sum, bucket_counts)
select $1, pts.series_id, $2, pts.samples, pts.value_sum, pts.value_min, pts.value_max, pts.value_last, pts.count, pts.sum, buckets.bucket_counts
from pts left join buckets using (series_id)`

// RecomputeHour replaces the site's metric_hourly rows for one site-local hour
// (a wall-clock timestamp, see spanrollup.Wall) in one transaction: delete,
// then insert from the raw points. Running it again changes nothing, and it
// picks up late points. An hour without complete raw coverage keeps its totals.
// A local hour that does not exist (a spring-forward gap) just clears.
func RecomputeHour(ctx context.Context, pool *pgxpool.Pool, siteID int32, loc *time.Location, hour time.Time) error {
	hour = spanrollup.Wall(hour)
	if loc == nil {
		loc = time.UTC
	}
	bounds := spanrollup.LocalHourBounds(hour, loc)
	if err := db.EnsureMonthlyPartitions(ctx, pool, "metric_hourly", hour, hour.Add(time.Hour)); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, int32(rollupLockClass), siteID); err != nil {
			return fmt.Errorf("lock metric rollups: %w", err)
		}
		if len(bounds) == 0 {
			_, err := tx.Exec(ctx, `delete from metric_hourly where site_id = $1 and hour = $2`, siteID, hour)
			return err
		}
		lo, hi := bounds[0][0], bounds[len(bounds)-1][1]
		complete, err := rawcoverage.Complete(ctx, tx, "metric_points", lo)
		if err != nil {
			return err
		}
		if !complete {
			var saved bool
			if err := tx.QueryRow(ctx, `select exists(select from metric_hourly where site_id = $1 and hour = $2)`, siteID, hour).Scan(&saved); err != nil || saved {
				return err
			}
		} else if _, err := tx.Exec(ctx, `delete from metric_hourly where site_id = $1 and hour = $2`, siteID, hour); err != nil {
			return fmt.Errorf("clear metric hour: %w", err)
		}
		if _, err := tx.Exec(ctx, rollupSQL, siteID, hour, lo, hi); err != nil {
			return fmt.Errorf("rebuild metric hour: %w", err)
		}
		return nil
	})
}

// RollupSQL exposes the rollup statement for EXPLAIN in tests and tooling.
func RollupSQL() string { return rollupSQL }

// Rollup recomputes metric_hourly. Late points written by the Writer are noted
// in memory (NoteLate) and rebuilt on the next run.
type Rollup struct {
	pool *pgxpool.Pool
	now  func() time.Time

	runMu                  sync.Mutex
	recoverFrom, recoverTo time.Time

	mu       sync.Mutex
	dirty    map[int32]map[time.Time]struct{} // site -> UTC time grain
	size     int
	overflow bool
	booted   bool
}

// NewRollup returns a Rollup reading raw points from pool.
func NewRollup(pool *pgxpool.Pool, now func() time.Time) *Rollup {
	if now == nil {
		now = time.Now
	}
	return &Rollup{pool: pool, now: now, dirty: map[int32]map[time.Time]struct{}{}}
}

// NoteLate marks points that may fall outside the next run's regular hours.
func (r *Rollup) NoteLate(batch []Point) {
	cutoff := r.now().Add(-lateAfter)
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range batch {
		p := &batch[i]
		if !p.TS.Before(cutoff) {
			continue
		}
		if !r.mark(p.SiteID, p.TS.UTC().Truncate(dirtyGrain)) {
			return
		}
	}
}

// mark is called with mu held, including when retrying a failed pass.
func (r *Rollup) mark(site int32, grain time.Time) bool {
	set := r.dirty[site]
	if _, ok := set[grain]; ok {
		return true
	}
	if r.size >= maxDirty {
		r.overflow = true
		r.dirty = map[int32]map[time.Time]struct{}{}
		r.size = 0
		return false
	}
	if set == nil {
		set = map[time.Time]struct{}{}
		r.dirty[site] = set
	}
	set[grain] = struct{}{}
	r.size++
	return true
}

// takeDirty returns and clears the pending marks and the catch-up flag.
func (r *Rollup) takeDirty() (map[int32]map[time.Time]struct{}, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, catch := r.dirty, r.overflow || !r.booted
	r.dirty, r.size, r.overflow, r.booted = map[int32]map[time.Time]struct{}{}, 0, false, true
	return d, catch
}

// missingHours counts append-only points through the (series_id, ts) index.
// A partial hour left by retention must never replace a larger stored total.
func (r *Rollup) missingHours(ctx context.Context, siteID int32, loc *time.Location, from, to time.Time) ([]time.Time, error) {
	var hours, starts, ends []time.Time
	last := spanrollup.Wall(to.In(loc))
	for h := spanrollup.Wall(from.In(loc)); !h.After(last); h = h.Add(time.Hour) {
		b := spanrollup.LocalHourBounds(h, loc)
		if len(b) == 0 {
			continue
		}
		hours = append(hours, h)
		starts = append(starts, b[0][0])
		ends = append(ends, b[len(b)-1][1])
	}
	rows, err := r.pool.Query(ctx, `
select h.hour from unnest($2::timestamp[], $3::timestamptz[], $4::timestamptz[]) h(hour, lo, hi)
where (select sum((select count(*) from metric_points p
                   where p.series_id = s.id and p.ts >= h.lo and p.ts < h.hi))
       from metric_series s where s.site_id = $1) >
      (select coalesce(sum(samples), 0) from metric_hourly where site_id = $1 and hour = h.hour)
order by h.hour`,
		siteID, hours, starts, ends)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[time.Time])
}

// Job returns the scheduler job "obs-metric-rollup": every run recomputes the
// current and previous local hour of every app site with recent points, plus
// the hours of late points. After startup or overflow it checks the last day
// first, then older hours in batches, oldest first before raw points expire.
func (r *Rollup) Job(registry sites.Registry) scheduler.Job {
	return scheduler.Job{Name: "obs-metric-rollup", Every: RollupEvery, Run: func(ctx context.Context) error {
		return r.Run(ctx, registry)
	}}
}

// Run does one pass of the job.
func (r *Rollup) Run(ctx context.Context, registry sites.Registry) (err error) {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	now := r.now()
	dirty, catch := r.takeDirty()
	defer func() {
		if err != nil {
			r.restore(dirty, catch)
		}
	}()

	from, to := r.recoverFrom, r.recoverTo
	recoveryEnd := now.Add(-catchUp)
	if catch {
		from, to = recoveryEnd, now
	} else if to.Sub(from) > recoveryStep {
		to = from.Add(recoveryStep)
	}
	active := map[int32]bool{}
	rows, err := r.pool.Query(ctx, `select distinct site_id from metric_points where ts >= $1`, now.Add(-activeWindow))
	if err != nil {
		return fmt.Errorf("find active metric sites: %w", err)
	}
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		active[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	stopped := false // a failure that is not about the data of one hour
	for _, s := range registry.All() {
		if s.Kind != sites.KindApp {
			continue
		}
		if !active[s.ID] && len(dirty[s.ID]) == 0 && !from.Before(to) {
			continue
		}
		loc := s.TZ
		if loc == nil {
			loc = time.UTC
		}
		hours := map[time.Time]struct{}{}
		if active[s.ID] {
			hours[spanrollup.Wall(now.In(loc))] = struct{}{}
			hours[spanrollup.Wall(now.Add(-time.Hour).In(loc))] = struct{}{}
		}
		if from.Before(to) {
			missing, err := r.missingHours(ctx, s.ID, loc, from, to)
			if err != nil {
				return fmt.Errorf("check metric hours: %w", err)
			}
			// Bound startup work even if an entire day is missing. The
			// older-hours sweep will also cover any hours left over.
			if catch && len(missing) > int(recoveryStep/time.Hour) {
				missing = missing[:int(recoveryStep/time.Hour)]
				recoveryEnd = now
			}
			for _, h := range missing {
				hours[spanrollup.Wall(h)] = struct{}{}
			}
		}
		for grain := range dirty[s.ID] {
			hours[spanrollup.Wall(grain.In(loc))] = struct{}{}
		}
		ordered := make([]time.Time, 0, len(hours))
		for h := range hours {
			ordered = append(ordered, h)
		}
		sort.Slice(ordered, func(i, j int) bool { return ordered[i].Before(ordered[j]) })
		for _, h := range ordered {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := RecomputeHour(ctx, r.pool, s.ID, loc, h); err != nil {
				slog.Error("metric rollup", "site", s.ID, "hour", h.Format("2006-01-02T15"), "error", err)
				errs = append(errs, err)
				if !rowbatch.Refused(err) { // the data of one hour says nothing about the next
					stopped = true
					break
				}
				continue
			}
			// Only hours that still wait are marked again after an error.
			for grain := range dirty[s.ID] {
				if spanrollup.Wall(grain.In(loc)).Equal(h) {
					delete(dirty[s.ID], grain)
				}
			}
		}
	}
	if stopped {
		return errors.Join(errs...)
	}
	// An hour that the database refuses must not hold up the older ones.
	if catch {
		// Include the extra day of raw retention for readings accepted
		// just before a shutdown at the edge of maxAge.
		r.recoverFrom = now.Add(-maxAge - 24*time.Hour)
		r.recoverTo = recoveryEnd
		catch = false
	} else {
		r.recoverFrom = to
	}
	return errors.Join(errs...)
}

// restore puts marks back after a failed pass so they are not lost. Marks older
// than the raw points are dropped.
func (r *Rollup) restore(d map[int32]map[time.Time]struct{}, catch bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.overflow = r.overflow || catch
	oldest := r.now().Add(-maxAge - 24*time.Hour)
	for site, set := range d {
		for g := range set {
			if g.Before(oldest) {
				continue
			}
			if !r.mark(site, g) {
				return
			}
		}
	}
}
