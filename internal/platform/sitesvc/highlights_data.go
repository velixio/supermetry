package sitesvc

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/approllup"
	"supermetry/internal/querylimit"
)

// loadHighlightFigures fills the extra facts the status line needs, with one
// grouped query per fact for all projects on the page (never per project). The
// top source reads closed days only, because the open day has no rollup.
func loadHighlightFigures(ctx context.Context, db querylimit.DB, sites []OverviewSite, values map[int32]overviewFigures, now time.Time, period OverviewPeriod) error {
	days := 1
	switch period {
	case Overview7Days:
		days = 7
	case Overview30Days:
		days = 30
	}
	ids := make([]int32, 0, len(sites))
	appIDs := make([]int32, 0)
	appCutoffs := make([]time.Time, 0)
	curFrom := make([]time.Time, 0, len(sites))
	prevFrom := make([]time.Time, 0, len(sites))
	today := make([]time.Time, 0, len(sites))
	for _, site := range sites {
		location, err := time.LoadLocation(site.Timezone)
		if err != nil {
			location = time.UTC
		}
		local := now.In(location)
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		ids = append(ids, site.ID)
		today = append(today, day)
		curFrom = append(curFrom, day.AddDate(0, 0, -(days-1)))
		prevFrom = append(prevFrom, day.AddDate(0, 0, -(2*days-1)))
		if site.Kind == highlightKindApp {
			appIDs = append(appIDs, site.ID)
			cutoff := curFrom[len(curFrom)-1]
			if site.retentionDays > 0 {
				localCutoff := now.AddDate(0, 0, -site.retentionDays).In(location)
				cutoff = time.Date(localCutoff.Year(), localCutoff.Month(), localCutoff.Day(), 0, 0, 0, 0, time.UTC)
			}
			appCutoffs = append(appCutoffs, cutoff)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// Top referrer source: closed days of the window (the last closed day for 24h).
	sourceFrom := make([]time.Time, len(ids))
	sourceTo := make([]time.Time, len(ids))
	for index := range ids {
		sourceTo[index] = today[index].AddDate(0, 0, -1)
		sourceFrom[index] = today[index].AddDate(0, 0, -days)
	}
	rows, err := db.Query(ctx, topSourceSQL, ids, sourceFrom, sourceTo)
	if err != nil {
		return fmt.Errorf("query top sources: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var siteID int32
		var name string
		var visitors, total int64
		if err := rows.Scan(&siteID, &name, &visitors, &total); err != nil {
			return err
		}
		figure := values[siteID]
		figure.topSource, figure.topSourceVisitors, figure.sourceTotal = name, visitors, total
		values[siteID] = figure
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(appIDs) == 0 {
		return nil
	}
	// App projects: issues first seen in the window and crash-free users.
	startAt := make([]time.Time, 0, len(appIDs))
	for _, id := range appIDs {
		startAt = append(startAt, values[id].points[0].Start)
	}
	issueRows, err := db.Query(ctx, newIssuesSQL, appIDs, startAt, now)
	if err != nil {
		return fmt.Errorf("query new issues: %w", err)
	}
	defer issueRows.Close()
	for issueRows.Next() {
		var siteID int32
		var count int64
		if err := issueRows.Scan(&siteID, &count); err != nil {
			return err
		}
		figure := values[siteID]
		figure.newIssues = count
		values[siteID] = figure
	}
	if err := issueRows.Err(); err != nil {
		return err
	}
	appCur, appPrev, appToday := make([]time.Time, 0, len(appIDs)), make([]time.Time, 0, len(appIDs)), make([]time.Time, 0, len(appIDs))
	position := make(map[int32]int, len(ids))
	for index, id := range ids {
		position[id] = index
	}
	for _, id := range appIDs {
		index := position[id]
		appCur, appPrev, appToday = append(appCur, curFrom[index]), append(appPrev, prevFrom[index]), append(appToday, today[index])
	}
	if err := loadAppActivity(ctx, db, appIDs, startAt, appCur, appCutoffs, now, period, values); err != nil {
		return err
	}
	crashRows, err := db.Query(ctx, crashFreeSQL, appIDs, appCur, appPrev, appToday)
	if err != nil {
		return fmt.Errorf("query crash-free users: %w", err)
	}
	defer crashRows.Close()
	for crashRows.Next() {
		var siteID int32
		var users, crashed, prevUsers, prevCrashed int64
		if err := crashRows.Scan(&siteID, &users, &crashed, &prevUsers, &prevCrashed); err != nil {
			return err
		}
		figure := values[siteID]
		if users > 0 && prevUsers > 0 {
			cur := 1 - float64(crashed)/float64(users)
			prev := 1 - float64(prevCrashed)/float64(prevUsers)
			figure.crashFree, figure.crashFreePrevious = &cur, &prev
		}
		values[siteID] = figure
	}
	return crashRows.Err()
}

const topSourceSQL = `
with w as (select * from unnest($1::int[], $2::date[], $3::date[]) as w(site_id, d_from, d_to)),
tot as (
  select w.site_id, sum(r.visitors)::bigint as total
  from w join rollup_day r on r.site_id=w.site_id and r.day between w.d_from and w.d_to
  group by w.site_id
),
src as (
  select w.site_id, r.value_id, sum(r.visitors)::bigint as visitors
  from w join rollup_day_dim r on r.site_id=w.site_id and r.dim=2 and r.value_id<>0 and r.day between w.d_from and w.d_to
  group by w.site_id, r.value_id
),
ranked as (
  select site_id, d.value, visitors, row_number() over (partition by site_id order by visitors desc, value_id) as rn
  from src join dict d on d.kind=2 and d.id=src.value_id
  where d.value<>'Other'
)
select k.site_id, k.value, k.visitors, t.total
from ranked k join tot t using (site_id)
where k.rn=1`

const newIssuesSQL = `
select i.site_id, count(*)::bigint
from unnest($1::int[], $2::timestamptz[]) as w(site_id, since)
join app_issues i on i.site_id=w.site_id and i.first_seen >= w.since and i.first_seen <= $3::timestamptz
group by i.site_id`

const crashFreeSQL = `
select w.site_id,
       coalesce(sum(a.users) filter (where a.day >= w.cur_from),0)::bigint,
       coalesce(sum(a.crashed_users) filter (where a.day >= w.cur_from),0)::bigint,
       coalesce(sum(a.users) filter (where a.day < w.cur_from),0)::bigint,
       coalesce(sum(a.crashed_users) filter (where a.day < w.cur_from),0)::bigint
from unnest($1::int[], $2::date[], $3::date[], $4::date[]) as w(site_id, cur_from, prev_from, d_to)
join app_session_daily a on a.site_id=w.site_id and a.day between w.prev_from and w.d_to
group by w.site_id`

// Daily totals share the app dashboard's release rollups, which follow the raw
// events by up to some minutes. So the last two days are also counted raw, and the
// higher count of a day is the newer one. Older days are not: reading a month of raw
// events for each visit of the page would cost too much on a busy app.
func loadAppActivity(ctx context.Context, db querylimit.DB, ids []int32, starts, days, cutoffs []time.Time, now time.Time, period OverviewPeriod, values map[int32]overviewFigures) error {
	var rows pgx.Rows
	var err error
	if period == Overview24Hours {
		rows, err = db.Query(ctx, `
select w.site_id, floor(extract(epoch from e.ts - w.since) / 3600)::int as bucket,
       sum(e.occurrences), coalesce(sum(e.occurrences) filter (where `+approllup.CrashPredicate("e.")+`), 0)
from unnest($1::int[], $2::timestamptz[]) as w(site_id, since)
join app_events e on e.site_id=w.site_id and e.ts >= w.since and e.ts <= $3
where e.ts >= $4 and e.kind <> 'session'
group by w.site_id, bucket`, ids, starts, now, now.Add(-24*time.Hour))
	} else {
		earliest := now
		rawFrom := len(values[ids[0]].points) - 2
		var siteIDs, buckets []int32
		var dates, from, to []time.Time
		for i, id := range ids {
			points := values[id].points
			for bucket, point := range points {
				day := days[i].AddDate(0, 0, bucket)
				if day.Before(cutoffs[i]) {
					continue
				}
				if bucket >= rawFrom && point.Start.Before(earliest) {
					earliest = point.Start
				}
				end := now.Add(time.Microsecond)
				if bucket+1 < len(points) {
					end = points[bucket+1].Start
				}
				siteIDs = append(siteIDs, id)
				buckets = append(buckets, int32(bucket))
				dates = append(dates, day)
				from = append(from, point.Start)
				to = append(to, end)
			}
		}
		rows, err = db.Query(ctx, `
with w as (
  select * from unnest($1::int[], $2::int[], $3::date[], $4::timestamptz[], $5::timestamptz[])
    as w(site_id, bucket, day, start_at, end_at)
), counts as (
  select w.site_id, w.bucket, sum(r.events)::bigint as events, sum(r.crashes)::bigint as crashes
  from w join app_release_daily r on r.site_id=w.site_id and r.day=w.day
  group by w.site_id, w.bucket
  union all
  select w.site_id, w.bucket, sum(e.occurrences),
         coalesce(sum(e.occurrences) filter (where `+approllup.CrashPredicate("e.")+`), 0)
  from w join app_events e on e.site_id=w.site_id and e.ts >= w.start_at and e.ts < w.end_at
  where w.bucket >= $8 and e.ts >= $6 and e.ts <= $7 and e.kind <> 'session'
  group by w.site_id, w.bucket
)
select site_id, bucket, max(events), max(crashes) from counts
group by site_id, bucket`, siteIDs, buckets, dates, from, to, earliest, now, rawFrom)
	}
	if err != nil {
		return fmt.Errorf("query app activity: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, bucket int32
		var events, crashes int64
		if err := rows.Scan(&id, &bucket, &events, &crashes); err != nil {
			return err
		}
		figure := values[id]
		figure.app.Series[bucket] = events
		figure.app.Events += events
		figure.app.Crashes += crashes
		values[id] = figure
	}
	return rows.Err()
}
