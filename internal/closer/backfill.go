package closer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/scheduler"
)

const rollupBackfillInterval = 5 * time.Minute

// RollupBackfillProgress is the durable progress of the automatic historical
// breakdown update. A day means one closed site-local day.
type RollupBackfillProgress struct {
	Running   bool
	DaysDone  int
	TotalDays int
}

// RollupBackfill rebuilds closed days after an upgrade changed the rollup
// layout. A pure dimension addition rebuilds only the new dimensions; any other
// change runs the full per-day recompute. Work is resumable via rollup_state.
type RollupBackfill struct {
	pool   *pgxpool.Pool
	layout RollupLayout
	pause  func(context.Context) error
	notify func(int32)
}

// NewRollupBackfill constructs a resumable backfill towards layout. pause runs
// between site-days; nil disables throttling and is intended for tests.
func NewRollupBackfill(pool *pgxpool.Pool, layout RollupLayout, pause func(context.Context) error, notify ...func(int32)) *RollupBackfill {
	backfill := &RollupBackfill{pool: pool, layout: NewRollupLayout(layout.Dimensions, layout.Counters), pause: pause}
	if len(notify) > 0 {
		backfill.notify = notify[0]
	}
	return backfill
}

// Job returns the scheduler definition that starts the upgrade work without
// delaying process readiness and retries transient failures.
func (b *RollupBackfill) Job() scheduler.Job {
	return scheduler.Job{
		Name:       "rollup-backfill",
		Every:      rollupBackfillInterval,
		RunOnStart: true,
		Run: func(ctx context.Context) error {
			_, err := b.Run(ctx)
			return err
		},
	}
}

// Run initializes or resumes the backfill and processes site-days oldest
// first. Cancellation (shutdown) returns nil and leaves a resumable cursor.
func (b *RollupBackfill) Run(ctx context.Context) (RollupBackfillProgress, error) {
	progress, plan, err := b.initialize(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return progress, nil
		}
		return progress, err
	}
	if !progress.Running {
		return progress, nil
	}
	items, err := b.remaining(ctx)
	for _, item := range items {
		var advanced RollupBackfillProgress
		if advanced, err = b.recompute(ctx, item, plan); err != nil {
			break
		}
		progress = advanced
		if b.pause != nil {
			if err = b.pause(ctx); err != nil {
				err = fmt.Errorf("pause rollup backfill: %w", err)
				break
			}
		}
	}
	if err == nil {
		var finished RollupBackfillProgress
		if finished, err = b.finish(ctx); err == nil {
			return finished, nil
		}
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return progress, nil
	}
	return progress, err
}

type rollupBackfillPlan struct {
	mode       rollupBackfillMode
	dimensions []int16
}

func (b *RollupBackfill) initialize(ctx context.Context) (RollupBackfillProgress, rollupBackfillPlan, error) {
	var progress RollupBackfillProgress
	var plan rollupBackfillPlan
	version := b.layout.Version()
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		var storedVersion, pendingVersion, mode *string
		var storedDimensions []int16
		var storedCounters []string
		var finishedAt *time.Time
		err := tx.QueryRow(ctx, `
			select layout_version, dimension_set, counter_set, pending_layout_version,
			       backfill_mode, days_done, total_days, finished_at
			from rollup_state where singleton for update`).Scan(
			&storedVersion, &storedDimensions, &storedCounters, &pendingVersion,
			&mode, &progress.DaysDone, &progress.TotalDays, &finishedAt)
		exists := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var stored *RollupLayout
		if exists && storedVersion != nil {
			layout := NewRollupLayout(storedDimensions, storedCounters)
			stored = &layout
		}
		if exists && pendingVersion != nil && *pendingVersion == version && finishedAt == nil {
			plan.mode = rollupBackfillMode(*mode)
			if plan.mode == rollupBackfillDimensions && stored != nil {
				plan.dimensions = dimensionDifference(b.layout.Dimensions, stored.Dimensions)
			}
			progress.Running = true
			return nil
		}
		if exists && pendingVersion == nil && storedVersion != nil && *storedVersion == version {
			return nil
		}

		plan.mode, plan.dimensions = planRollupBackfill(stored, b.layout)
		var through *siteDay
		if plan.mode != rollupBackfillNone {
			days, err := visitedDays(ctx, tx, nil, nil)
			if err != nil {
				return err
			}
			if len(days) > 0 {
				through, progress.TotalDays = &days[len(days)-1], len(days)
			}
		}
		if through == nil {
			// Fresh install, nothing closed yet, or nothing to change: the
			// current layout describes every closed day.
			progress = RollupBackfillProgress{}
			_, err = tx.Exec(ctx, `
				insert into rollup_state(singleton, layout_version, dimension_set, counter_set,
				  days_done, total_days, started_at, finished_at)
				values (true, $1, $2, $3, 0, 0, now(), now())
				on conflict (singleton) do update set
				  layout_version=excluded.layout_version, dimension_set=excluded.dimension_set,
				  counter_set=excluded.counter_set, pending_layout_version=null,
				  pending_dimension_set=null, pending_counter_set=null, backfill_mode=null,
				  last_processed_site_id=null, last_processed_day=null,
				  through_site_id=null, through_day=null, days_done=0, total_days=0,
				  started_at=excluded.started_at, finished_at=excluded.finished_at`,
				version, b.layout.Dimensions, b.layout.Counters)
			return err
		}

		progress.DaysDone = 0
		var oldVersion *string
		oldDimensions, oldCounters := []int16{}, []string{}
		if stored != nil {
			oldVersion, oldDimensions, oldCounters = storedVersion, stored.Dimensions, stored.Counters
		}
		_, err = tx.Exec(ctx, `
			insert into rollup_state(
			  singleton, layout_version, dimension_set, counter_set,
			  pending_layout_version, pending_dimension_set, pending_counter_set, backfill_mode,
			  through_site_id, through_day, days_done, total_days, started_at, finished_at)
			values (true, $1, $2, $3, $4, $5, $6, $7, $8, $9, 0, $10, now(), null)
			on conflict (singleton) do update set
			  pending_layout_version=excluded.pending_layout_version,
			  pending_dimension_set=excluded.pending_dimension_set,
			  pending_counter_set=excluded.pending_counter_set,
			  backfill_mode=excluded.backfill_mode,
			  last_processed_site_id=null, last_processed_day=null,
			  through_site_id=excluded.through_site_id, through_day=excluded.through_day,
			  days_done=0, total_days=excluded.total_days, started_at=now(), finished_at=null`,
			oldVersion, oldDimensions, oldCounters, version, b.layout.Dimensions, b.layout.Counters,
			string(plan.mode), through.siteID, through.day, progress.TotalDays)
		if err == nil {
			progress.Running = true
		}
		return err
	})
	if err != nil {
		return RollupBackfillProgress{}, rollupBackfillPlan{}, fmt.Errorf("initialize rollup backfill: %w", err)
	}
	return progress, plan, nil
}

// remaining returns the days that the backfill still has to rebuild.
func (b *RollupBackfill) remaining(ctx context.Context) ([]siteDay, error) {
	var lastDay, throughDay *time.Time
	var lastSite, throughSite *int32
	if err := b.pool.QueryRow(ctx, `
		select last_processed_day, last_processed_site_id, through_day, through_site_id
		from rollup_state where singleton`).Scan(&lastDay, &lastSite, &throughDay, &throughSite); err != nil {
		return nil, fmt.Errorf("load rollup backfill position: %w", err)
	}
	var after *siteDay
	if lastDay != nil && lastSite != nil {
		after = &siteDay{siteID: *lastSite, day: *lastDay}
	}
	if throughDay == nil || throughSite == nil {
		return nil, nil
	}
	return visitedDays(ctx, b.pool, after, &siteDay{siteID: *throughSite, day: *throughDay})
}

func (b *RollupBackfill) recompute(ctx context.Context, item siteDay, plan rollupBackfillPlan) (RollupBackfillProgress, error) {
	progress := RollupBackfillProgress{Running: true}
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		siteIDs, err := lockClosed(ctx, tx, item.day, []int32{item.siteID})
		switch {
		case err != nil:
			return err
		case len(siteIDs) == 0: // final or erased since remaining found it
		case plan.mode == rollupBackfillFull:
			if err := recomputeCustomProjection(ctx, tx, item.day, siteIDs); err != nil {
				return err
			}
			if err := recomputeDayRollups(ctx, tx, item.day, siteIDs); err != nil {
				return err
			}
		default:
			if err := recomputeDayDimensions(ctx, tx, item.day, siteIDs, plan.dimensions); err != nil {
				return err
			}
		}
		if err := bumpCloseVersions(ctx, tx, item.day, siteIDs); err != nil {
			return err
		}
		// days_done is capped: a day re-closed behind the cursor during the
		// run may add one more item than counted at the start.
		return tx.QueryRow(ctx, `
			update rollup_state set last_processed_day=$1, last_processed_site_id=$2,
			  days_done=least(days_done+1, total_days)
			where singleton
			returning days_done, total_days`, item.day, item.siteID).Scan(&progress.DaysDone, &progress.TotalDays)
	})
	if err != nil {
		return progress, fmt.Errorf("backfill rollups for site %d on %s: %w", item.siteID, item.day.Format(time.DateOnly), err)
	}
	if b.notify != nil {
		b.notify(item.siteID)
	}
	return progress, nil
}

func recomputeCustomProjection(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32) error {
	rows, err := tx.Query(ctx, `
select requested.site_id
from unnest($2::int[]) requested(site_id)
where exists (
  select 1 from sessions_closed closed where closed.site_id=requested.site_id and closed.day=$1
)
and not exists (
  select 1 from sessions_closed closed
  where closed.site_id=requested.site_id and closed.day=$1
    and not exists (
      select 1 from sessions hot where hot.site_id=closed.site_id and hot.session_id=closed.session_id
    )
)
and not exists (select 1 from detail_removal_day r where r.site_id=requested.site_id and `+besideDeletedVisitsSQL+`)`, day, siteIDs)
	if err != nil {
		return fmt.Errorf("find complete raw custom projections: %w", err)
	}
	complete, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return fmt.Errorf("collect complete raw custom projections: %w", err)
	}
	if len(complete) == 0 {
		return nil
	}
	windowStart, windowEnd := dayWindow(day)
	// A visit can still be there while some of its events are gone.
	if err := withoutNestedLoops(ctx, tx, func() error {
		for _, siteID := range slices.Clone(complete) {
			var lost bool
			if err := tx.QueryRow(ctx, `select `+lostStepSQL, day, windowStart, windowEnd, siteID, false).Scan(&lost); err != nil {
				return err
			}
			if lost {
				complete = slices.DeleteFunc(complete, func(id int32) bool { return id == siteID })
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("compare closed sequences with raw events: %w", err)
	}
	if len(complete) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
with candidate_sessions as (
  select distinct on (closed.site_id,closed.session_id) hot.*
  from sessions hot
  join sessions_closed closed using (site_id,session_id)
  where closed.day=$1 and hot.local_day=$1 and hot.start >= $2 and hot.start < $3
    and hot.site_id=any($4)
), `+sessionSequencesSQL+`
update sessions_closed closed set
  flags=closed.flags | case when closed.seq_at is not null and (
    -- The new steps have no Web Vitals. An event that came late can fit the count in their place.
    select count(*) filter (where n.code<0)<=closed.custom and count(*) filter (where n.code<0)>(
        select count(*) from unnest(closed.seq) o(code) where o.code<0 and o.code not in `+webVitalsStepSQL+`)
      -- An older version has rebuilt the steps before. Then only the time tells.
      or count(*) filter (where n.code<0)=closed.custom and closed.custom<(select count(*) from unnest(closed.seq) o(code) where o.code<0)
        and exists (select 1 from unnest(closed.seq) o(code) where o.code in `+webVitalsStepSQL+`)
        and round(extract(epoch from (max(n.at) filter (where n.code<0)-closed.started_at))*1000)>closed.duration_ms
    from unnest(source.seq, source.seq_at) n(code, at)
  ) then `+lateCustomFlag+` else 0 end,
  seq=source.seq,
  seq_engage=source.seq_engage,
  seq_scroll=source.seq_scroll,
  seq_at=source.seq_at
from sequences source
where closed.site_id=source.site_id and closed.session_id=source.session_id and closed.day=$1`,
		day, windowStart, windowEnd, complete); err != nil {
		return fmt.Errorf("rebuild closed sequences: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from custom_closed where day=$1 and site_id=any($2)`, day, complete); err != nil {
		return fmt.Errorf("delete custom projection: %w", err)
	}
	if _, err := tx.Exec(ctx, recloseCustomSQL, day, complete, windowStart, windowEnd); err != nil {
		return fmt.Errorf("rebuild custom projection: %w", err)
	}
	return nil
}

// recomputeDayDimensions replaces only the given dimensions of one closed day
// and refreshes the dependent block and month rollups.
func recomputeDayDimensions(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32, dimensions []int16) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, rollupRefreshLockID); err != nil {
		return err
	}
	if err := rebuildDayDimensions(ctx, tx, day, siteIDs, dimensions); err != nil {
		return err
	}
	if err := forgetSharedNames(ctx, tx, day, siteIDs, dimensions); err != nil {
		return err
	}
	if err := refreshDayBlocks(ctx, tx, siteIDs, day); err != nil {
		return fmt.Errorf("refresh day blocks: %w", err)
	}
	if err := refreshMonth(ctx, tx, siteIDs, day); err != nil {
		return fmt.Errorf("refresh month: %w", err)
	}
	return nil
}

// rebuildDayDimensions does so without the blocks and the month.
func rebuildDayDimensions(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32, dimensions []int16) error {
	if _, err := tx.Exec(ctx, `delete from rollup_day_dim where site_id=any($1) and day=$2 and dim=any($3::int2[])`, siteIDs, day, dimensions); err != nil {
		return err
	}
	if hasDimension(dimensions, 1) {
		if _, err := tx.Exec(ctx, rollupPathSQL, day, siteIDs); err != nil {
			return fmt.Errorf("build selected path rollup: %w", err)
		}
	}
	if sessionDimensions := withoutDimension(dimensions, 1); len(sessionDimensions) > 0 {
		if _, err := tx.Exec(ctx, rollupSelectedSessionDimensionsSQL, day, siteIDs, sessionDimensions); err != nil {
			return fmt.Errorf("build selected session rollups: %w", err)
		}
	}
	return nil
}

// finish records the pending layout as current once the cursor is exhausted.
func (b *RollupBackfill) finish(ctx context.Context) (RollupBackfillProgress, error) {
	var progress RollupBackfillProgress
	err := b.pool.QueryRow(ctx, `
		update rollup_state set
		  layout_version=pending_layout_version, dimension_set=pending_dimension_set,
		  counter_set=pending_counter_set, pending_layout_version=null,
		  pending_dimension_set=null, pending_counter_set=null, backfill_mode=null,
		  last_processed_site_id=null, last_processed_day=null,
		  through_site_id=null, through_day=null,
		  days_done=total_days, finished_at=now()
		where singleton and pending_layout_version=$1
		returning days_done, total_days`, b.layout.Version()).Scan(&progress.DaysDone, &progress.TotalDays)
	if err != nil {
		return progress, fmt.Errorf("finish rollup backfill: %w", err)
	}
	return progress, nil
}

// Progress loads the persisted backfill state for health reporting.
func (b *RollupBackfill) Progress(ctx context.Context) (RollupBackfillProgress, error) {
	var progress RollupBackfillProgress
	var finishedAt *time.Time
	err := b.pool.QueryRow(ctx, `select days_done,total_days,finished_at from rollup_state where singleton`).Scan(
		&progress.DaysDone, &progress.TotalDays, &finishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return progress, nil
	}
	if err != nil {
		return progress, err
	}
	progress.Running = finishedAt == nil
	return progress, nil
}

func dimensionDifference(current, stored []int16) []int16 {
	result := make([]int16, 0, len(current))
	for _, dimension := range current {
		if !slices.Contains(stored, dimension) {
			result = append(result, dimension)
		}
	}
	return result
}

func hasDimension(dimensions []int16, wanted int16) bool {
	return slices.Contains(dimensions, wanted)
}

func withoutDimension(dimensions []int16, excluded int16) []int16 {
	result := make([]int16, 0, len(dimensions))
	for _, dimension := range dimensions {
		if dimension != excluded {
			result = append(result, dimension)
		}
	}
	return result
}
