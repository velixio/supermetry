package appissues

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/approllup"
	"supermetry/internal/rawcoverage"
)

// rollupWindow starts at the first whole local day and UTC hour of
// complete raw coverage. Earlier totals survive expiry, so only missing
// buckets can be filled from late events.
type rollupWindow struct {
	zone    string
	dayFrom time.Time // first site-local day, as a UTC midnight date
	hourTs  time.Time // first whole UTC hour
}

func (s *Service) window(ctx context.Context, tx pgx.Tx, siteID int32) (rollupWindow, error) {
	first, err := rawcoverage.Start(ctx, tx, "app_events")
	if err != nil {
		return rollupWindow{}, err
	}
	var zone string
	var oldest *time.Time
	if err := tx.QueryRow(ctx, `select timezone, (select min(ts) from app_events where site_id = $1) from sites where id = $1`, siteID).Scan(&zone, &oldest); err != nil {
		return rollupWindow{}, fmt.Errorf("read rollup window: %w", err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc, zone = time.UTC, "UTC"
	}
	w := rollupWindow{zone: zone}
	if oldest == nil {
		far := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
		w.dayFrom, w.hourTs = far, far
		return w, nil
	}
	// A late report may have recreated a month that retention dropped.
	ou := oldest.UTC()
	month := time.Date(ou.Year(), ou.Month(), 1, 0, 0, 0, 0, time.UTC)
	if month.Before(first) {
		month = first
	}
	start, end := approllup.DayBounds(month.In(loc), loc)
	if start.Before(month) {
		start = end
	}
	y, m, d := start.In(loc).Date()
	w.dayFrom = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	w.hourTs = month
	return w, nil
}

// After a split, an older total on any of the issues may already include
// the events moved back to a source. Only fill gaps shared by all of them.
func (s *Service) rebuildRollups(ctx context.Context, tx pgx.Tx, siteID int32, ids []int64) error {
	w, err := s.window(ctx, tx, siteID)
	if err != nil {
		return err
	}
	return rebuild(ctx, tx, siteID, ids, w)
}

func rebuild(ctx context.Context, tx pgx.Tx, siteID int32, ids []int64, w rollupWindow) error {
	stmts := []struct {
		name string
		sql  string
		args []any
	}{
		{"clear issue daily", `delete from app_issue_daily where site_id = $1 and issue_id = any($2) and day >= $3`, []any{siteID, ids, w.dayFrom}},
		{"rebuild issue daily", `
insert into app_issue_daily (site_id, issue_id, day, events, installs, crashes)
select * from (
  select site_id, issue_id, (ts at time zone $3)::date as day,
         coalesce(sum(occurrences), 0), count(distinct install_hash),
         coalesce(sum(occurrences) filter (where ` + approllup.CrashPredicate("") + `), 0)
  from app_events
  where site_id = $1 and issue_id = any($2) and kind <> 'session'
  group by site_id, issue_id, 3
) totals where not exists (
  select from app_issue_daily d where d.site_id = $1 and d.issue_id = any($2) and d.day = totals.day)`, []any{siteID, ids, w.zone}},
		{"clear issue hourly", `delete from app_issue_hourly where site_id = $1 and issue_id = any($2) and hour >= $3`, []any{siteID, ids, w.hourTs}},
		{"rebuild issue hourly", `
insert into app_issue_hourly (site_id, issue_id, hour, events)
select * from (
  select site_id, issue_id, date_trunc('hour', ts, 'UTC') as hour, sum(occurrences)
  from app_events
  where site_id = $1 and issue_id = any($2) and kind <> 'session'
  group by site_id, issue_id, 3
) totals where not exists (
  select from app_issue_hourly h where h.site_id = $1 and h.issue_id = any($2) and h.hour = totals.hour)`, []any{siteID, ids}},
	}
	for _, st := range stmts {
		if _, err := tx.Exec(ctx, st.sql, st.args...); err != nil {
			return fmt.Errorf("%s: %w", st.name, err)
		}
	}
	return nil
}

// foldRollups moves the sources' rollup rows into the target. Rows older than
// the window are added into the target's (upsert-add); rows inside it are
// recomputed before moving events so we can recover each issue's history.
func (s *Service) foldRollups(ctx context.Context, tx pgx.Tx, siteID int32, target int64, sources []int64) (int64, error) {
	w, err := s.window(ctx, tx, siteID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
insert into app_issue_daily (site_id, issue_id, day, events, installs, crashes)
select site_id, $3, day, sum(events), sum(installs), sum(crashes)
from app_issue_daily where site_id = $1 and issue_id = any($2) and day < $4
group by site_id, day
on conflict (site_id, issue_id, day) do update set
  events = app_issue_daily.events + excluded.events,
  installs = app_issue_daily.installs + excluded.installs,
  crashes = app_issue_daily.crashes + excluded.crashes`, siteID, sources, target, w.dayFrom); err != nil {
		return 0, fmt.Errorf("fold issue daily: %w", err)
	}
	if _, err := tx.Exec(ctx, `
insert into app_issue_hourly (site_id, issue_id, hour, events)
select site_id, $3, hour, sum(events)
from app_issue_hourly where site_id = $1 and issue_id = any($2) and hour < $4
group by site_id, hour
on conflict (site_id, issue_id, hour) do update set events = app_issue_hourly.events + excluded.events`, siteID, sources, target, w.hourTs); err != nil {
		return 0, fmt.Errorf("fold issue hourly: %w", err)
	}
	all := append([]int64{target}, sources...)
	if _, err := tx.Exec(ctx, `delete from app_issue_daily where site_id = $1 and (issue_id = any($2) or (issue_id = $3 and day >= $4))`, siteID, sources, target, w.dayFrom); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `delete from app_issue_hourly where site_id = $1 and (issue_id = any($2) or (issue_id = $3 and hour >= $4))`, siteID, sources, target, w.hourTs); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `delete from app_issue_tags where site_id = $1 and issue_id = any($2)`, siteID, all); err != nil {
		return 0, err
	}
	// Count a shared install once per local day. Grouping first lets
	// PostgreSQL hash repeated installs instead of sorting all events.
	if _, err := tx.Exec(ctx, `
insert into app_issue_daily (site_id, issue_id, day, events, installs, crashes)
select $1, $3, day, sum(events), count(install_hash), sum(crashes) from (
  select (ts at time zone $4)::date as day, install_hash, sum(occurrences) as events,
         coalesce(sum(occurrences) filter (where `+approllup.CrashPredicate("")+`), 0) as crashes
  from app_events where site_id = $1 and issue_id = any($2) and kind <> 'session'
  group by 1, install_hash
) installs group by day
on conflict (site_id, issue_id, day) do nothing`, siteID, all, target, w.zone); err != nil {
		return 0, fmt.Errorf("merge daily counts: %w", err)
	}
	// Expand the eight tags once per combination, and reuse those sums
	// for hours and lifetime counts. Each issue keeps its own excess over
	// retained occurrences, even if another issue's counter is behind.
	var count int64
	err = tx.QueryRow(ctx, `
with buckets as materialized (
  select issue_id, date_trunc('hour', ts, 'UTC') as hour, release, environment, platform,
         level, tags->>'process' as process, os_version, device_class,
         case when platform = 'web' then runtime else '' end as browser,
         sum(occurrences) as n, max(ts) as last_seen
  from app_events where site_id = $1 and issue_id = any($2) and kind <> 'session'
  group by 1,2,3,4,5,6,7,8,9,10
), hourly as (
  insert into app_issue_hourly (site_id, issue_id, hour, events)
  select $1, $3, hour, sum(n) from buckets group by hour
  on conflict (site_id, issue_id, hour) do nothing
), tags as (
  insert into app_issue_tags (site_id, issue_id, key, value, events, last_seen)
  select $1, $3, k.key, left(k.value, 200), sum(n), max(last_seen)
  from buckets b cross join lateral (values ('release', b.release), ('environment', b.environment),
    ('platform', b.platform), ('level', b.level), ('process', b.process), ('os', b.os_version),
    ('device_class', b.device_class), ('browser', b.browser)) k(key, value)
  where k.value <> '' group by k.key, left(k.value, 200)
), retained as (
  select issue_id, sum(n) as n from buckets group by issue_id
)
select sum(greatest(i.event_count, r.n))::bigint
from app_issues i left join retained r on r.issue_id = i.id
where i.site_id = $1 and i.id = any($2)`, siteID, all, target).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("merge hours, tags and counts: %w", err)
	}
	return count, nil
}
