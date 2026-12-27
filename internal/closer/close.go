// Package closer compacts completed site-local days into the closed tier and
// exact additive rollups.
package closer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/localday"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

const closeDelay = 45 * time.Minute

// Stats describes the rows compacted by one CloseDay call.
type Stats struct {
	Sessions int
	Custom   int
	Final    int // sites whose day was left alone, because its single visits are removed
	Duration time.Duration
}

// DueAt is the end of a site-local day plus the session-idle grace period.
func DueAt(day time.Time, location *time.Location) time.Time {
	if location == nil {
		location = time.UTC
	}
	return localday.Start(day.AddDate(0, 0, 1), location).Add(closeDelay)
}

// Due returns every missing retained day through each site's most recently
// ended local day once the session-idle grace period has passed.
func Due(now time.Time, reg sites.Registry, closed func(site int32, day time.Time) bool, starts ...func(int32) time.Time) map[time.Time][]int32 {
	due := make(map[time.Time][]int32)
	for _, site := range reg.All() {
		location := site.TZ
		if location == nil {
			location = time.UTC
		}
		localNow := now.In(location)
		if localNow.Before(localday.Start(localNow, location).Add(closeDelay)) {
			continue
		}
		latest := time.Date(localNow.Year(), localNow.Month(), localNow.Day()-1, 0, 0, 0, 0, time.UTC)
		first := latest
		if len(starts) > 0 && starts[0] != nil {
			if started := starts[0](site.ID); !started.IsZero() {
				first = date(started)
			}
		}
		if site.Retention > 0 {
			retained := latest.AddDate(0, 0, -int(site.Retention)+1)
			if first.Before(retained) {
				first = retained
			}
		}
		for day := first; !day.After(latest); day = day.AddDate(0, 0, 1) {
			if closed != nil && closed(site.ID, day) {
				continue
			}
			due[day] = append(due[day], site.ID)
		}
	}
	for day := range due {
		sort.Slice(due[day], func(i, j int) bool { return due[day][i] < due[day][j] })
	}
	return due
}

// CloseDay idempotently replaces the closed rows and rollups for siteIDs on
// day, then records a new completed close version for every site. It leaves a day
// alone whose single visits are removed, see lockRebuildable.
func CloseDay(ctx context.Context, pool *pgxpool.Pool, siteIDs []int32, day time.Time) (Stats, error) {
	started := time.Now()
	siteIDs = uniqueSites(siteIDs)
	if len(siteIDs) == 0 {
		return Stats{}, nil
	}
	day = date(day)
	windowStart, windowEnd := dayWindow(day)
	if err := db.EnsureClosedPartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		return Stats{}, fmt.Errorf("closer: ensure partitions: %w", err)
	}

	var stats Stats
	var failures []error
	for _, siteID := range siteIDs {
		siteStats, err := closeSiteDay(ctx, pool, siteID, day, windowStart, windowEnd, started)
		if err != nil {
			failures = append(failures, fmt.Errorf("close site %d day %s: %w", siteID, day.Format(time.DateOnly), err))
			continue
		}
		stats.Sessions += siteStats.Sessions
		stats.Custom += siteStats.Custom
		stats.Final += siteStats.Final
	}
	stats.Duration = time.Since(started)
	return stats, errors.Join(failures...)
}

func closeSiteDay(ctx context.Context, pool *pgxpool.Pool, siteID int32, day, windowStart, windowEnd, started time.Time) (Stats, error) {
	siteIDs := []int32{siteID}
	var stats Stats
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		rebuildable, err := lockRebuildable(ctx, tx, day, siteIDs)
		if err != nil {
			return err
		}
		if len(rebuildable) == 0 {
			slog.Info("day is not closed again, because its single visits are removed and its totals are final", "site_id", siteID, "day", day.Format(time.DateOnly))
			stats.Final = 1
			// It can have been put on the list just before it was marked.
			if _, err := tx.Exec(ctx, `delete from dirty_day where day=$1 and site_id=$2`, day, siteID); err != nil {
				return fmt.Errorf("clear dirty day: %w", err)
			}
			return nil
		}
		for _, setting := range []string{
			`set local enable_nestloop = off`,
			`set local enable_mergejoin = off`,
			`set local work_mem = '128MB'`,
		} {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return err
			}
		}
		var hasRaw bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from events where local_day=$1 and ts >= $2 and ts < $3 and site_id=$4
		)`, day, windowStart, windowEnd, siteID).Scan(&hasRaw); err != nil {
			return fmt.Errorf("check raw day source: %w", err)
		}
		expired := !hasRaw
		var missing int
		var partitionsGone bool
		if hasRaw {
			if err := tx.QueryRow(ctx, missingRawPartitionsSQL, windowStart, windowEnd, expiringClasses).Scan(&missing); err != nil {
				return fmt.Errorf("check raw day partitions: %w", err)
			}
			partitionsGone = missing > 0
			if err := tx.QueryRow(ctx, rawSourceIncompleteSQL, day, windowStart, windowEnd, siteID, partitionsGone).Scan(&expired); err != nil {
				return fmt.Errorf("check raw day completeness: %w", err)
			}
		}
		if expired {
			if hasRaw {
				slog.Warn("closing day from kept data because part of its raw data is gone", "site_id", siteID, "day", day.Format(time.DateOnly))
			}
			return rebuildExpiredDay(ctx, tx, day, siteIDs, time.Since(started).Milliseconds())
		}
		if err := refreshVerifiedPages(ctx, tx, day, windowStart, windowEnd, siteIDs, partitionsGone); errors.Is(err, ErrVerifiedPageSourceIncomplete) {
			// Verified pages are kept per event day, so they can belong to a
			// session of the day before whose raw events have expired.
			if !partitionsGone {
				return err
			}
			slog.Warn("closing day from kept data because raw events have expired", "site_id", siteID, "day", day.Format(time.DateOnly))
			return rebuildExpiredDay(ctx, tx, day, siteIDs, time.Since(started).Milliseconds())
		} else if err != nil {
			return err
		}
		for _, table := range []string{
			"rollup_day", "rollup_day_dim", "visitor_day", "cube_day", "custom_closed", "sessions_closed",
		} {
			if _, err := tx.Exec(ctx, `delete from `+table+` where day = $1 and site_id = any($2)`, day, siteIDs); err != nil {
				return fmt.Errorf("delete %s: %w", table, err)
			}
		}
		for _, dimension := range []struct {
			column string
			kind   dict.Kind
		}{
			{column: "browser_ver_id", kind: dict.BrowserVersion},
			{column: "os_ver_id", kind: dict.OSVersion},
			{column: "language_id", kind: dict.Language},
			{column: "hostname_id", kind: dict.Hostname},
		} {
			if _, err := tx.Exec(ctx, foldDimensionSQL(dimension.column), day, windowStart, windowEnd, siteIDs, dimension.kind); err != nil {
				return fmt.Errorf("fold %s: %w", dimension.column, err)
			}
		}

		tag, err := tx.Exec(ctx, closeSessionsSQL, day, windowStart, windowEnd, siteIDs)
		if err == nil && tag.RowsAffected() == 0 {
			// The day has a split session or none to store. The longer statement is
			// right for both, also if a row was written since.
			tag, err = tx.Exec(ctx, closeSplitSessionsSQL, day, windowStart, windowEnd, siteIDs)
		}
		if err != nil {
			return fmt.Errorf("build sessions_closed: %w", err)
		}
		stats.Sessions = int(tag.RowsAffected())
		tag, err = tx.Exec(ctx, closeCustomSQL, day, windowStart, windowEnd, siteIDs)
		if err != nil {
			return fmt.Errorf("build custom_closed: %w", err)
		}
		stats.Custom = int(tag.RowsAffected())

		derived := []struct {
			name string
			sql  string
		}{
			{name: "cube_day", sql: cubeDaySQL},
			{name: "visitor_day", sql: visitorDaySQL},
			{name: "rollup_day", sql: rollupDaySQL},
			{name: "session rollups", sql: rollupSessionDimensionsSQL},
			{name: "path rollups", sql: rollupPathSQL},
		}
		for _, table := range derived {
			if _, err := tx.Exec(ctx, table.sql, day, siteIDs); err != nil {
				return fmt.Errorf("build %s: %w", table.name, err)
			}
		}
		if err := forgetSharedNames(ctx, tx, day, siteIDs, nil); err != nil {
			return err
		}
		if err := refreshDayBlocks(ctx, tx, siteIDs, day); err != nil {
			return fmt.Errorf("refresh day blocks: %w", err)
		}

		elapsedMS := time.Since(started).Milliseconds()
		if _, err := tx.Exec(ctx, markClosedSQL, day, siteIDs, elapsedMS); err != nil {
			return fmt.Errorf("mark day closed: %w", err)
		}
		if err := refreshMonth(ctx, tx, siteIDs, day); err != nil {
			return fmt.Errorf("refresh month: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from dirty_day where day = $1 and site_id = any($2)`, day, siteIDs); err != nil {
			return fmt.Errorf("clear dirty day: %w", err)
		}
		// The statements above read the raw events one after the other. A partition that was
		// detached between them is missing in some, so nothing is kept and the day comes again.
		var missingNow int
		if err := tx.QueryRow(ctx, missingRawPartitionsSQL, windowStart, windowEnd, expiringClasses).Scan(&missingNow); err != nil {
			return fmt.Errorf("check raw day partitions again: %w", err)
		}
		if missingNow > missing {
			return errRawPartitionRemoved
		}
		return nil
	})
	stats.Duration = time.Since(started)
	if err != nil {
		return Stats{}, err
	}
	return stats, nil
}

// rawSourceIncompleteSQL reports whether a day that was closed before has a
// closed session without its raw session or with fewer raw events than were
// closed. Raw partitions cover UTC days and one retention class, so a local day
// expires in several steps: at UTC midnight, and at the moment at which the
// site's retention was changed, which can be in the middle of a session.
// Reclosing in between would replace the day with what is left of it.
//
// Older versions closed a session with raw rows in two retention classes twice,
// and each copy has every event twice.
//
// A visit that a purge or an erasure deletes can have lost its raw rows before its closed one.
// That is no reason to keep the day as it is: the day is closed without the visit.
//
// Late events can stand in the place of ones that are gone, so also each single page view and event
// has to be there, see lostStepSQL. Next to a day whose visits were deleted not even that is asked.
const rawSourceIncompleteSQL = `
select exists (select 1 from day_close where site_id=$4 and day=$1 and status='done')
   and (exists (select 1 from detail_removal_day r where r.site_id=$4 and ` + besideDeletedVisitsSQL + `) or exists (
     select 1 from (
       select site_id, day, session_id, profile_id, cardinality(seq) as steps, count(*) over (partition by session_id) as copies
       from sessions_closed where day=$1 and site_id=$4
     ) v
     left join (
       select session_id, count(*) filter (where kind in (0,1)) as steps
       from events where ts >= $2 and ts < $3 and site_id=$4 group by session_id
     ) raw using (session_id)
     left join (
       select distinct session_id from sessions where local_day=$1 and start >= $2 and start < $3 and site_id=$4
     ) kept using (session_id)
     where (kept.session_id is null or raw.session_id is null or raw.steps * v.copies < v.steps)
       and not ` + deletedClosedVisitSQL + `
   ) or ` + lostStepSQL + `)`

// lostStepSQL says whether a closed visit of day $1 of site $4 has a page view or an event whose raw
// row is gone, by its time and its path or name. Early versions closed visits without the times.
const lostStepSQL = `exists (
     select 1 from (
       select site_id, day, session_id, profile_id, copies, at as ts, case when code>0 then code>>2 else code end as step, count(*) as steps
       from (
         select site_id, day, session_id, profile_id, seq, seq_at, count(*) over (partition by session_id) as copies
         from sessions_closed where day=$1 and site_id=$4 and seq_at is not null
       ) c cross join lateral unnest(c.seq, c.seq_at) u(code, at)
       where at is not null
       group by 1,2,3,4,5,6,7
     ) v
     left join (
       select session_id, ts, ` + rawStepSQL + ` as step, count(*) as steps
       from events where ts >= $2 and ts < $3 and site_id=$4 and kind in (0,1) group by 1,2,3
     ) raw using (session_id, ts, step)
     where coalesce(raw.steps,0) * v.copies * v.copies < v.steps and not ` + deletedClosedVisitSQL + `
   )`

// besideDeletedVisitsSQL says of a row r of detail_removal_day that the deletion of its visits has
// begun, and that raw rows of visits of day $1 can be among them, because they went over midnight.
const besideDeletedVisitsSQL = `r.began_at is not null and r.day between $1::date-2 and $1::date+2`

var errRawPartitionRemoved = errors.New("raw events of the day were removed while it was closed")

// missingRawPartitionsSQL counts the daily partitions of events and sessions that the day's
// window needs and that are gone. A detached partition is still a table, but its rows are not
// in events any more, also before the detaching is finished. Without this check missing raw
// events would mean data loss of another kind, which must stay an error. It looks at every
// class that expires, not at those of the remaining events: after a change of the site's
// retention, also to "forever", the missing rows had another class.
const missingRawPartitionsSQL = `
select count(*)
from unnest(array['events','sessions']) source
cross join unnest($3::smallint[]) class
cross join generate_series(($1::timestamptz at time zone 'UTC')::date::timestamp, (($2::timestamptz-interval '1 microsecond') at time zone 'UTC')::date::timestamp, interval '1 day') needed(day)
where not exists (
  select 1 from pg_inherits i where not i.inhdetachpending
    and i.inhrelid=to_regclass(format('%s_r%s_%s', source, class, to_char(needed.day, 'YYYYMMDD')))
)`

const purgedVisitsSQL = `
    select r.site_id,k.session_id,k.local_day,null::bigint as profile_id from data_purge_requests r join data_purge_sessions k on k.request_id=r.id`

const erasedVisitsSQL = `
    select r.site_id,k.session_id,k.local_day,r.profile_id from profile_erasure_requests r join profile_erasure_sessions k on k.request_id=r.id`

// listedVisitSQL reports whether the visit of a row v, with a site, a session and a day, is on
// the list of a purge or an erasure. The lists are one subquery, so that PostgreSQL can join
// them once and does not search them again for each row v.
const listedVisitSQL = `exists (
  select 1 from (` + purgedVisitsSQL + ` union all` + erasedVisitsSQL + `
  ) k where k.site_id=v.site_id and k.session_id=v.session_id and v.day between k.local_day-1 and k.local_day+1)`

// Several people can share a visit. An erasure then deletes the part of one of them, and what
// is left belongs to another one. As long as no raw events have expired they tell the two
// apart. After that, only what is not of another person counts as deleted, in the next two
// conditions: $5 says whether raw events have expired.

// deletedClosedVisitSQL is listedVisitSQL for a row v of sessions_closed.
const deletedClosedVisitSQL = `exists (
  select 1 from (` + purgedVisitsSQL + ` union all` + erasedVisitsSQL + `
  ) k where k.site_id=v.site_id and k.session_id=v.session_id and v.day between k.local_day-1 and k.local_day+1
    and (not $5::boolean or k.profile_id is null or v.profile_id is null or v.profile_id=k.profile_id))`

// deletedPagesSQL is listedVisitSQL for a row v of verified_page_sessions, which belongs to
// the person of the closed visit.
const deletedPagesSQL = `exists (
  select 1 from (` + purgedVisitsSQL + ` union all` + erasedVisitsSQL + `
    where not $5::boolean or not exists (
      select 1 from sessions_closed s where s.site_id=r.site_id and s.session_id=k.session_id
        and s.day between k.local_day-1 and k.local_day+1 and s.profile_id<>r.profile_id)
  ) k where k.site_id=v.site_id and k.session_id=v.session_id and v.day between k.local_day-1 and k.local_day+1)`

// deleteRestOfVisits deletes what a purge or an erasure that has not finished left of visits
// on day whose closed row it has deleted. With the raw events this happens by itself.
func deleteRestOfVisits(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32) error {
	for _, table := range []string{"verified_page_sessions", "custom_closed"} {
		if _, err := tx.Exec(ctx, `delete from `+table+` v where v.day=$1 and v.site_id=any($2) and not exists (
			select 1 from sessions_closed s
			where s.site_id=v.site_id and s.session_id=v.session_id and s.day between $1::date-1 and $1::date+1
		) and `+listedVisitSQL, day, siteIDs); err != nil {
			return fmt.Errorf("delete the rest of deleted visits from %s: %w", table, err)
		}
	}
	return nil
}

var expiringClasses = []int16{int16(db.Ret7), int16(db.Ret30), int16(db.Ret90), int16(db.Ret365)}

// rebuildExpiredDay preserves the durable closed tier when retention has
// already removed its raw source or part of it, while replacing every derived aggregate.
func rebuildExpiredDay(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32, elapsedMS int64) error {
	if err := deleteRestOfVisits(ctx, tx, day, siteIDs); err != nil {
		return err
	}
	for _, table := range []string{"cube_day", "visitor_day"} {
		if _, err := tx.Exec(ctx, `delete from `+table+` where day=$1 and site_id=any($2)`, day, siteIDs); err != nil {
			return fmt.Errorf("delete %s: %w", table, err)
		}
	}
	for _, derived := range []struct {
		name string
		sql  string
	}{
		{name: "cube_day", sql: cubeDaySQL},
		{name: "visitor_day", sql: visitorDaySQL},
	} {
		if _, err := tx.Exec(ctx, derived.sql, day, siteIDs); err != nil {
			return fmt.Errorf("build %s: %w", derived.name, err)
		}
	}
	if err := forgetSharedNames(ctx, tx, day, siteIDs, []int16{SharedSource}); err != nil {
		return err
	}
	if err := recomputeDayRollups(ctx, tx, day, siteIDs); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, markClosedSQL, day, siteIDs, elapsedMS); err != nil {
		return fmt.Errorf("mark day closed: %w", err)
	}
	if err := refreshMonth(ctx, tx, siteIDs, day); err != nil {
		return fmt.Errorf("refresh month: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from dirty_day where day=$1 and site_id=any($2)`, day, siteIDs); err != nil {
		return fmt.Errorf("clear dirty day: %w", err)
	}
	return nil
}

// foldDimensionSQL is called only with the fixed column names above.
func foldDimensionSQL(column string) string {
	return `
with ins as (
  insert into dict (kind, value) values ($5, 'Other')
  on conflict (kind, value) do nothing
  returning id
), other as (
  select id from ins
  union all
  select id from dict where kind=$5 and value='Other'
  limit 1
), ranked as (
  select site_id, value_id,
         row_number() over (partition by site_id order by sessions desc, value_id) as rank
  from (
    select site_id, ` + column + ` as value_id, count(*) as sessions
    from sessions
    where local_day=$1 and start >= $2 and start < $3 and site_id=any($4)
      and ` + column + ` <> 0 and ` + column + ` <> (select id from other)
    group by site_id, ` + column + `
  ) counts
)
update sessions s set ` + column + `=(select id from other)
from ranked r
where s.local_day=$1 and s.start >= $2 and s.start < $3
  and s.site_id=r.site_id and s.` + column + `=r.value_id and r.rank > 200`
}

const markClosedSQL = `
insert into day_close (site_id, day, status, version, closed_at, rows, duration_ms)
select wanted.site_id, $1, 'done', 1, clock_timestamp(),
       (select count(*) from sessions_closed s where s.site_id = wanted.site_id and s.day = $1)
       + (select count(*) from custom_closed c where c.site_id = wanted.site_id and c.day = $1),
       $3
from unnest($2::int[]) as wanted(site_id)
on conflict (site_id, day) do update set
  status = 'done',
  version = day_close.version + 1,
  closed_at = excluded.closed_at,
  rows = excluded.rows,
  duration_ms = excluded.duration_ms`

func uniqueSites(siteIDs []int32) []int32 {
	seen := make(map[int32]struct{}, len(siteIDs))
	result := make([]int32, 0, len(siteIDs))
	for _, siteID := range siteIDs {
		if _, ok := seen[siteID]; ok {
			continue
		}
		seen[siteID] = struct{}{}
		result = append(result, siteID)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result
}

func date(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// dayWindow bounds every UTC instant that can belong to a session which
// starts on day in an IANA time zone from UTC-12 through UTC+14. The idle
// timeout admits a session that crosses the latest possible local midnight.
func dayWindow(day time.Time) (time.Time, time.Time) {
	return day.Add(-14 * time.Hour), day.Add(36*time.Hour + session.IdleTimeout)
}
