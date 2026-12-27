package closer

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/session"
)

// reflagVisitorsSQL recomputes what closeSessionsSQL derives across all
// sessions of one visitor and day: the first-of-day flags, the session count
// and the "first view of this path by the visitor" bit of every pageview code.
// The window definitions must stay the same as there.
const reflagVisitorsSQL = `
with wanted as (
  select distinct day, visitor_id
  from unnest($2::date[], $3::bigint[]) as pairs(day, visitor_id)
), survivors as (
  select s.tableoid as table_id, s.ctid as row_id, s.day, s.visitor_id, s.session_id, s.seq, s.seq_at, s.flags,
         coalesce(s.started_at, s.day::timestamptz) as started_at,
         s.source_id, s.entry_path, s.exit_path, s.utm_source_id, s.screen_bucket, s.language_id, s.hostname_id
  from sessions_closed s
  join wanted using (day, visitor_id)
  where s.site_id = $1
), flagged as (
  select table_id, row_id,
         least(32767, count(*) over (partition by day, visitor_id))::smallint as vd_n,
         (flags & ` + lateCustomFlag + `
          | case when row_number() over (partition by day, visitor_id order by started_at, session_id) = 1 then 1 else 0 end
          | case when row_number() over (partition by day, visitor_id, source_id order by started_at, session_id) = 1 then 2 else 0 end
          | case when row_number() over (partition by day, visitor_id, entry_path order by started_at, session_id) = 1 then 4 else 0 end
          | case when row_number() over (partition by day, visitor_id, exit_path order by started_at, session_id) = 1 then 8 else 0 end
          | case when row_number() over (partition by day, visitor_id, utm_source_id order by started_at, session_id) = 1 then 16 else 0 end
          | case when row_number() over (partition by day, visitor_id, screen_bucket order by started_at, session_id) = 1 then 32 else 0 end
          | case when row_number() over (partition by day, visitor_id, language_id order by started_at, session_id) = 1 then 64 else 0 end
          | case when row_number() over (partition by day, visitor_id, hostname_id order by started_at, session_id) = 1 then 128 else 0 end
         )::smallint as flags
  from survivors
), codes as (
  select s.table_id, s.row_id, step.position, step.code,
         row_number() over (
           partition by s.day, s.visitor_id, step.code > 0, step.code >> 2
           order by coalesce(step.at, s.started_at), s.session_id, step.position
         ) = 1 as first_view
  from survivors s
  cross join lateral unnest(s.seq, s.seq_at) with ordinality as step(code, at, position)
  where step.code is not null
), sequences as (
  select table_id, row_id,
         array_agg(case when code > 0 then (code & ~1) | first_view::integer else code end order by position) as seq
  from codes
  group by table_id, row_id
)
update sessions_closed s
set vd_n = flagged.vd_n, flags = flagged.flags, seq = coalesce(sequences.seq, s.seq)
from flagged
left join sequences using (table_id, row_id)
where s.tableoid = flagged.table_id and s.ctid = flagged.row_id
  and (s.vd_n, s.flags, s.seq) is distinct from (flagged.vd_n, flagged.flags, coalesce(sequences.seq, s.seq))`

// DeleteClosedSessions deletes the rows of sessions_closed whose tableoid and
// ctid targetSQL selects, then repairs the remaining sessions of those visitors. A visitor is counted on its first session of the day, so
// without the repair the visitor would vanish from the totals together with
// that session, and once raw events have expired nothing could restore it.
//
// It returns how many rows it found and how many it deleted: a row that another
// transaction changed meanwhile is found but skipped, see db.DrainBatches.
//
// The caller must hold LockRollupRefresh in tx and rebuild the affected days.
func DeleteClosedSessions(ctx context.Context, tx pgx.Tx, siteID int32, targetSQL string, args ...any) (found, deleted int64, err error) {
	if err := tx.QueryRow(ctx, `select count(*) from (`+targetSQL+`) target`, args...).Scan(&found); err != nil || found == 0 {
		return 0, 0, err
	}
	rows, err := tx.Query(ctx, `with target as (`+targetSQL+`)
		delete from sessions_closed s using target t where s.tableoid=t.tableoid and s.ctid=t.ctid
		returning s.day,s.visitor_id`, args...)
	if err != nil {
		return 0, 0, err
	}
	var days []time.Time
	var visitors []int64
	var day time.Time
	var visitor int64
	tag, err := pgx.ForEachRow(rows, []any{&day, &visitor}, func() error {
		days = append(days, day)
		visitors = append(visitors, visitor)
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	if err := RepairVisitors(ctx, tx, siteID, days, visitors); err != nil {
		return 0, 0, err
	}
	return found, tag.RowsAffected(), nil
}

// RepairVisitors has the visitors counted by the visits that they still have on a day, after
// others were deleted from sessions_closed. days and visitors belong together.
func RepairVisitors(ctx context.Context, tx pgx.Tx, siteID int32, days []time.Time, visitors []int64) error {
	if len(days) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, reflagVisitorsSQL, siteID, days, visitors); err != nil {
		return fmt.Errorf("repair visitor flags: %w", err)
	}
	return nil
}

// trimClosedSessionsSQL recomputes closed sessions $5 of site $4 on day $1 from
// their surviving raw events. $6 is the profile being erased.
const trimClosedSessionsSQL = `
with candidate_sessions as (
  select c.site_id, c.session_id, c.visitor_id
  from sessions_closed c
  where c.day = $1 and c.site_id = $4 and c.session_id = any($5)
), ` + sessionSequencesSQL + `, rest as (
  select e.session_id,
         count(*) filter (where e.kind = 0)::integer as pageviews,
         count(*) filter (where e.kind = 1)::integer as custom,
         coalesce(sum(e.engagement_ms), 0) as engagement_ms,
         coalesce((array_agg(e.path_id order by e.ts, e.path_id) filter (where e.kind = 0))[1], 0) as entry_path,
         coalesce((array_agg(e.path_id order by e.ts desc, e.path_id) filter (where e.kind = 0))[1], 0) as exit_path,
         (array_agg(e.profile_id order by e.ts) filter (where e.profile_id <> $6))[1] as profile_id,
         max(e.ts) as last
  from events e
  join candidate_sessions using (site_id, session_id)
  where e.ts >= $2 and e.ts < $3 and ` + session.VisitEventSQL + `
  group by e.session_id
)
update sessions_closed c
set profile_id = rest.profile_id, pageviews = rest.pageviews, custom = rest.custom,
    engagement_ms = rest.engagement_ms, entry_path = rest.entry_path, exit_path = rest.exit_path,
    duration_ms = least(2147483647::numeric, greatest(0::numeric,
      round(extract(epoch from (rest.last - coalesce(c.started_at, c.day::timestamptz))) * 1000)))::integer,
    flags = c.flags & ~` + lateCustomFlag + `,
    seq = q.seq, seq_engage = q.seq_engage, seq_scroll = q.seq_scroll, seq_at = q.seq_at
from rest
join sequences q on q.session_id = rest.session_id
where c.day = $1 and c.site_id = $4 and c.session_id = rest.session_id`

// TrimClosedSessions reduces closed sessions of one day to what their raw
// events still show, after the events of profileID were deleted from them. The
// closed session, its custom events and its verified pages then describe only
// the other people in it. This does not wait for CloseDay, which cannot rebuild
// a day whose raw events have partly expired.
//
// Sessions without a raw event of another profile stay as they are: retention
// can remove events after the caller looked, and nothing tells the two people's
// parts apart then. The trimmed sessions are returned. The caller must hold
// LockRollupRefresh in tx and rebuild the affected days.
func TrimClosedSessions(ctx context.Context, tx pgx.Tx, siteID int32, profileID int64, day time.Time, sessionIDs []int64) ([]int64, error) {
	day = date(day)
	from, to := dayWindow(day)
	rows, err := tx.Query(ctx, `select distinct session_id from events
where ts >= $1 and ts < $2 and site_id=$3 and session_id=any($4)
  and profile_id is not null and profile_id <> $5`, from, to, siteID, sessionIDs, profileID)
	if err != nil {
		return nil, fmt.Errorf("find sessions of other profiles: %w", err)
	}
	if sessionIDs, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		return nil, fmt.Errorf("find sessions of other profiles: %w", err)
	}
	if len(sessionIDs) == 0 {
		return sessionIDs, nil
	}
	rows, err = tx.Query(ctx, `select distinct visitor_id from sessions_closed
where day=$1 and site_id=$2 and session_id=any($3)`, day, siteID, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("load visitors: %w", err)
	}
	visitors, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("load visitors: %w", err)
	}
	days := make([]time.Time, len(visitors))
	for i := range days {
		days[i] = day
	}
	for _, step := range []struct {
		name, sql string
		args      []any
	}{
		{"trim closed sessions", trimClosedSessionsSQL, []any{day, from, to, siteID, sessionIDs, profileID}},
		// CloseDay keeps no session without a pageview or counted custom event either.
		{"drop empty closed sessions", `delete from sessions_closed c
where c.day=$1 and c.site_id=$4 and c.session_id=any($5) and not exists (
  select 1 from events e where e.site_id=$4 and e.session_id=c.session_id
    and e.ts >= $2 and e.ts < $3 and e.kind in (0,1) and ` + session.VisitEventSQL + `)`, []any{day, from, to, siteID, sessionIDs}},
		{"clear custom events", `delete from custom_closed where day=$1 and site_id=$2 and session_id=any($3)`,
			[]any{day, siteID, sessionIDs}},
		{"rebuild custom events", closeCustomRowsSQL + ` and e.session_id = any($5)` + closeCustomOrderSQL,
			[]any{day, from, to, []int32{siteID}, sessionIDs}},
		// A session can reach into the next local day, which holds its verified
		// pages from after midnight. Only days that were closed have rows.
		{"rebuild verified pages", `
with removed as (
  delete from verified_page_sessions
  where site_id=$4 and day between $1::date and $1::date+1 and session_id=any($5)
  returning day, session_id
), closed as (select distinct day, session_id from removed)
insert into verified_page_sessions
 (site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews)
select e.site_id, e.local_day, e.session_id, e.visitor_id, e.path_id,
       e.path_policy_id, e.path_sanitizer_version, count(*)
from events e
join closed on closed.day=e.local_day and closed.session_id=e.session_id
where e.ts >= $2 and e.ts < $3 and e.site_id=$4
  and e.kind=0 and e.path_sanitizer_version=1 and e.path_policy_id<>'' and e.path_id>0
group by 1,2,3,4,5,6,7`, []any{day, from, to, siteID, sessionIDs}},
		{"repair visitor flags", reflagVisitorsSQL, []any{siteID, days, visitors}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			return nil, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return sessionIDs, nil
}
