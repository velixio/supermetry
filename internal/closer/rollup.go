package closer

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const rollupDaySQL = sessionMetricsCTE + `
insert into rollup_day (
  site_id, day, visitors, visits, pageviews, bounces, duration_ms,
  engagement_ms, scroll_sum, scroll_n
)
select site_id, day, count(*) filter (where flags & 1 <> 0), count(*),
       sum(pageviews), count(*) filter (where pageviews = 1 and custom = 0),
       sum(duration_ms), sum(engagement_ms), sum(scroll_sum), sum(scroll_n)
from session_metrics
group by site_id, day`

const rollupSessionDimensionsBaseSQL = sessionMetricsCTE + `
insert into rollup_day_dim (
  site_id, day, dim, value_id, visitors, visits, pageviews, bounces,
  duration_ms, engagement_ms, scroll_sum, scroll_n
)
select site_id, $1, dim, value_id,
       count(*) filter (where is_visitor),
       count(*), sum(pageviews),
       count(*) filter (where pageviews = 1 and custom = 0),
       sum(duration_ms), sum(engagement_ms), sum(scroll_sum), sum(scroll_n)
from (
  select metrics.*,
         row_number() over (
           partition by site_id, day, visitor_id, utm_medium_id order by started_at, session_id
         ) = 1 as medium_visitor,
         row_number() over (
           partition by site_id, day, visitor_id, campaign_id order by started_at, session_id
         ) = 1 as campaign_visitor
  from session_metrics metrics
) s
cross join lateral (values
  (2::smallint, s.source_id, s.flags & 2 <> 0),
  (3::smallint,
    coalesce(ascii(substr(s.country, 1, 1)), 0) * 256
      + coalesce(ascii(substr(s.country, 2, 1)), 0), s.flags & 1 <> 0),
  (4::smallint, s.browser_id, s.flags & 1 <> 0),
  (5::smallint, s.os_id, s.flags & 1 <> 0),
  (6::smallint, s.device::integer, s.flags & 1 <> 0),
  (7::smallint, s.entry_path, s.flags & 4 <> 0),
  (8::smallint, s.exit_path, s.flags & 8 <> 0),
  (9::smallint, s.region_id, s.flags & 1 <> 0),
  (10::smallint, s.city_id, s.flags & 1 <> 0),
  (11::smallint, s.utm_source_id, s.flags & 16 <> 0),
  (12::smallint, s.browser_ver_id, s.flags & 1 <> 0),
  (13::smallint, s.os_ver_id, s.flags & 1 <> 0),
  (14::smallint, s.screen_bucket::integer, s.flags & 32 <> 0),
  (15::smallint, s.language_id, s.flags & 64 <> 0),
  (16::smallint, s.hostname_id, s.flags & 128 <> 0),
  (17::smallint, s.utm_medium_id, s.medium_visitor),
  (18::smallint, s.campaign_id, s.campaign_visitor)
) dimensions(dim, value_id, is_visitor)
where not (dim in (11, 17, 18) and value_id = 0)
  and not (dim in (7, 8) and s.pageviews = 0)`

const rollupSessionDimensionsSQL = rollupSessionDimensionsBaseSQL + `
group by site_id, dim, value_id`

const rollupSelectedSessionDimensionsSQL = rollupSessionDimensionsBaseSQL + `
  and dim = any($3::int2[])
group by site_id, dim, value_id`

const rollupPathSQL = `
insert into rollup_day_dim (
  site_id, day, dim, value_id, visitors, visits, pageviews, bounces,
  duration_ms, engagement_ms, engaged_n, scroll_sum, scroll_n
)
select site_id, $1, 1, code >> 2,
       count(*) filter (where code & 1 <> 0),
       count(*) filter (where code & 2 <> 0),
       count(*),
       count(*) filter (where code & 2 <> 0 and bounce),
       coalesce(sum(duration_ms) filter (where code & 2 <> 0), 0),
       sum(engagement_ms),
       count(distinct session_id) filter (where engagement_ms > 0),
       coalesce(sum(scroll_pct) filter (where scroll_pct > 0), 0),
       count(*) filter (where scroll_pct > 0)
from (
  select s.site_id, s.session_id, s.pageviews = 1 and s.custom = 0 as bounce, s.duration_ms,
         sequence.code, sequence.engagement_ms, sequence.scroll_pct
  from sessions_closed s
  cross join lateral unnest(s.seq, s.seq_engage, s.seq_scroll)
    as sequence(code, engagement_ms, scroll_pct)
  where s.day = $1 and s.site_id = any($2)
) pages
where code > 0
group by site_id, code >> 2`

const refreshMonthDeleteSQL = `
with eligible as (
  select site_id
  from unnest($2::int[]) sites(site_id)
  where exists (
    select 1 from rollup_month_done done
    where done.site_id = sites.site_id and done.month = $1
  ) or not exists (
    select 1
    from generate_series($1::date, ($1::date + interval '1 month - 1 day')::date, interval '1 day') days(day)
    where not exists (
      select 1 from day_close closed
      where closed.site_id = sites.site_id and closed.day = days.day and closed.status = 'done'
    )
  )
), cleared as (
  update detail_totals_day t set sum_caps = nullif(t.sum_caps - array(
    select key from jsonb_object_keys(t.sum_caps) keys(key) where key like '0:%'
  ), '{}'::jsonb)
  from eligible
  where t.site_id = eligible.site_id and t.kind = '` + SharedNames + `' and t.sum_caps is not null
    and t.day >= $1 and t.day < ($1::date + interval '1 month')
)
delete from rollup_month_dim monthly
using eligible
where monthly.site_id = eligible.site_id and monthly.month = $1`

const refreshMonthInsertSQL = `
with eligible as (
  select site_id
  from unnest($2::int[]) sites(site_id)
  where exists (
    select 1 from rollup_month_done done
    where done.site_id = sites.site_id and done.month = $1
  ) or not exists (
    select 1
    from generate_series($1::date, ($1::date + interval '1 month - 1 day')::date, interval '1 day') days(day)
    where not exists (
      select 1 from day_close closed
      where closed.site_id = sites.site_id and closed.day = days.day and closed.status = 'done'
    )
  )
), inserted as (
  insert into rollup_month_dim (
    site_id, month, dim, value_id, visitors, visits, pageviews, bounces,
    duration_ms, engagement_ms, engaged_n, scroll_sum, scroll_n
  )
  select daily.site_id, $1, daily.dim, daily.value_id,
         sum(daily.visitors), sum(daily.visits), sum(daily.pageviews), sum(daily.bounces),
         sum(daily.duration_ms), sum(daily.engagement_ms), sum(daily.engaged_n),
         sum(daily.scroll_sum), sum(daily.scroll_n)
  from rollup_day_dim daily
  join eligible using (site_id)
  where daily.day >= $1 and daily.day < ($1::date + interval '1 month')
  group by daily.site_id, daily.dim, daily.value_id
)
insert into rollup_month_done (site_id, month)
select site_id, $1 from eligible
on conflict (site_id, month) do nothing`

func refreshMonth(ctx context.Context, tx pgx.Tx, siteIDs []int32, day time.Time) error {
	month := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
	if _, err := tx.Exec(ctx, refreshMonthDeleteSQL, month, siteIDs); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, refreshMonthInsertSQL, month, siteIDs)
	return err
}

// RecomputeRollups rebuilds every completed day's additive rollups from the
// closed-session tier. It is idempotent and does not require retained raw data.
// Days whose single visits are removed keep their totals.
func RecomputeRollups(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	days, err := visitedDays(ctx, pool, nil, nil)
	if err != nil {
		return 0, err
	}
	type batch struct {
		day     time.Time
		siteIDs []int32
	}
	var batches []batch
	for _, item := range days {
		if last := len(batches) - 1; last >= 0 && batches[last].day.Equal(item.day) {
			batches[last].siteIDs = append(batches[last].siteIDs, item.siteID)
			continue
		}
		batches = append(batches, batch{day: item.day, siteIDs: []int32{item.siteID}})
	}

	for _, item := range batches {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			siteIDs, err := lockClosed(ctx, tx, item.day, item.siteIDs)
			if err != nil || len(siteIDs) == 0 {
				return err
			}
			if err := recomputeDayRollups(ctx, tx, item.day, siteIDs); err != nil {
				return err
			}
			return bumpCloseVersions(ctx, tx, item.day, siteIDs)
		}); err != nil {
			return 0, fmt.Errorf("recompute rollups for %s: %w", item.day.Format(time.DateOnly), err)
		}
	}
	return len(batches), nil
}

func bumpCloseVersions(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32) error {
	_, err := tx.Exec(ctx, `update day_close set version=version+1, closed_at=clock_timestamp()
where day=$1 and site_id=any($2) and status='done'`, day, siteIDs)
	return err
}

// recomputeDayRollups replaces every rollup row of siteIDs on one closed day,
// then refreshes the dependent block and month rollups. It is the full,
// idempotent per-day rebuild shared by RecomputeRollups and the upgrade
// backfill.
func recomputeDayRollups(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, rollupRefreshLockID); err != nil {
		return fmt.Errorf("lock rollup refresh: %w", err)
	}
	if err := rebuildVerifiedPageDay(ctx, tx, day, siteIDs); err != nil {
		return err
	}
	for _, table := range []string{"rollup_day", "rollup_day_dim"} {
		if _, err := tx.Exec(ctx, `delete from `+table+` where day=$1 and site_id=any($2)`, day, siteIDs); err != nil {
			return fmt.Errorf("delete %s: %w", table, err)
		}
	}
	for _, derived := range []struct {
		name string
		sql  string
	}{
		{name: "rollup_day", sql: rollupDaySQL},
		{name: "session rollups", sql: rollupSessionDimensionsSQL},
		{name: "path rollups", sql: rollupPathSQL},
	} {
		if _, err := tx.Exec(ctx, derived.sql, day, siteIDs); err != nil {
			return fmt.Errorf("build %s: %w", derived.name, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from detail_totals_day where day=$1 and site_id=any($2) and kind=$3 and key<>'0'`, day, siteIDs, SharedNames); err != nil {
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
