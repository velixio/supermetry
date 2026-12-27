// Package approllup rebuilds the App Health daily and hourly rollups from the
// raw tables: app_events, app_sessions and, for active installs, events. Every run
// replaces whole buckets, so it is idempotent and a late event simply reopens its
// day. Only the active installs of older days are added to instead of replaced.
package approllup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/localday"
	"supermetry/internal/rawcoverage"
	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
	"supermetry/internal/visitdays"
)

// Every is how often the scheduler job reruns the recent days.
const Every = 10 * time.Minute

// completeDays is how many days back all raw data is still there, whatever the
// retention: the shortest one is 7 days, less one because a day of the project
// can begin before the day in UTC.
const completeDays = 6

// lockClass namespaces the per-site advisory lock that serialises recomputes.
const lockClass = 0x41524c // "ARL"

// CrashPredicate is the SQL crash definition for a column prefix (such as "e."
// or ""): a crash event is kind crash or level fatal. Session pings are
// liveness markers and never count as events or crashes.
func CrashPredicate(prefix string) string {
	return "(" + prefix + "kind <> 'session' and (" + prefix + "kind = 'crash' or " + prefix + "level = 'fatal'))"
}

// SessionsExpr counts sessions for a column prefix: distinct session hashes
// of session rows (a retried ping counts once), plus the occurrences of
// session rows without a hash, which are Sentry aggregates standing for that
// many sessions.
func SessionsExpr(prefix string) string {
	return "(count(distinct " + prefix + "session_hash) filter (where " + prefix + "kind = 'session')" +
		" + coalesce(sum(" + prefix + "occurrences) filter (where " + prefix + "kind = 'session' and " + prefix + "session_hash is null), 0))"
}

// CrashedSessionsExpr counts crashed sessions: sessions with a ping that saw a
// crash event (alias p lists the ping hashes), session rows that report a
// crashed exit, and the occurrences of hash-less (aggregate) rows that do.
func CrashedSessionsExpr(prefix string) string {
	crashedRow := prefix + "kind = 'session' and " + prefix + "exit_reason = 'crashed'"
	return "(count(distinct " + prefix + "session_hash) filter (where (" + CrashPredicate(prefix) + " and p.session_hash is not null) or (" + crashedRow + "))" +
		" + coalesce(sum(" + prefix + "occurrences) filter (where " + crashedRow + " and " + prefix + "session_hash is null), 0))"
}

// ActiveDaySelect is the SELECT that turns one site-local day of product
// events into per-install rows: visitor_id, release, platform, country,
// os_id, device, events (custom events), screens (screen views), sessions and
// engagement_ms. Parameters: $1 site id, $3 and $4 the half-open UTC bounds
// of the local day ($2 is the day itself and is not read here). release,
// platform, country, os and device are the install's last non-empty values
// that day. RecomputeDay stores it in app_active_day and the product queries
// read it live for the open day, so both see identical numbers.
var ActiveDaySelect = `
select e.visitor_id,
       coalesce((array_agg(e.props->>'$release' order by e.ts desc) filter (where coalesce(e.props->>'$release', '') <> ''))[1], '') as release,
       coalesce((array_agg(h.value order by e.ts desc) filter (where e.hostname_id <> 0))[1], '') as platform,
       coalesce((array_agg(e.country order by e.ts desc) filter (where e.country <> ''))[1], '') as country,
       coalesce((array_agg(e.os_id order by e.ts desc) filter (where e.os_id <> 0))[1], 0) as os_id,
       coalesce((array_agg(e.device order by e.ts desc) filter (where e.device <> 0))[1], 0)::smallint as device,
       (count(*) filter (where e.kind = 1))::int as events,
       (count(*) filter (where e.kind = 0))::int as screens,
       count(distinct e.session_id)::int as sessions,
       coalesce(sum(e.engagement_ms), 0)::bigint as engagement_ms
from events e
left join dict h on h.kind = ` + fmt.Sprint(int16(dict.Hostname)) + ` and h.id = e.hostname_id
where e.site_id = $1 and e.ts >= $3 and e.ts < $4 and e.kind in (0, 1)
  and ` + visitdays.VisibleSQL("$1", visitdays.EventDaySQL("e")) + `
group by e.visitor_id`

// raiseActive makes the insert into app_active_day (alias d) raise the numbers of
// an install that is already stored, each on its own and only if the raw data has
// more. The release, platform and other properties follow when a number rises, as
// far as the raw data has them. A row that would not change is not written.
const raiseActive = `
on conflict (site_id, day, visitor_id) do update set
  release = coalesce(nullif(excluded.release, ''), d.release),
  platform = coalesce(nullif(excluded.platform, ''), d.platform),
  country = coalesce(nullif(excluded.country, ''), d.country),
  os_id = coalesce(nullif(excluded.os_id, 0), d.os_id),
  device = coalesce(nullif(excluded.device, 0), d.device),
  events = greatest(d.events, excluded.events),
  screens = greatest(d.screens, excluded.screens),
  sessions = greatest(d.sessions, excluded.sessions),
  engagement_ms = greatest(d.engagement_ms, excluded.engagement_ms)
where excluded.events > d.events or excluded.screens > d.screens
   or excluded.sessions > d.sessions or excluded.engagement_ms > d.engagement_ms`

// LockSite takes the per-site advisory lock that serialises rollup rewrites
// for the rest of tx. Merging issues rewrites rollup rows outside the
// scheduler job and takes the same lock.
func LockSite(ctx context.Context, tx pgx.Tx, siteID int32) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, int32(lockClass), siteID); err != nil {
		return fmt.Errorf("lock app rollups: %w", err)
	}
	return nil
}

func location(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// DayBounds returns the half-open UTC interval of a site-local calendar day.
// Only the year, month and day of day are used. Bounds are computed in Go so
// the database needs no time zone data for the site's zone.
func DayBounds(day time.Time, loc *time.Location) (start, end time.Time) {
	return localday.Range(day, day, loc)
}

// lastHourMoved says whether servers up to 0.2.0 stored the last hour of the day with the day
// after it, and returns where they ended the day. That was so in some zones when the day after
// begins at 01:00. What they have stored stays as it is, so both days have to follow the same
// rule, or that hour would be counted twice or not at all. A new server sees to that. An older
// one that still runs then does not: from min(lookback, 6) days after the day after on, it can
// store that hour, 23:00 to 23:59, with the day after while the day before has it already, in the
// active installs and, depending on the lookback, in the events too. With a lookback of one day
// this can happen in an ordinary update, when both servers run on that day and the next.
func lastHourMoved(day time.Time, loc *time.Location) (end time.Time, moved bool) {
	_, right := DayBounds(day, loc)
	y, m, d := day.Date()
	end = time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	return end, end.Before(right)
}

// RecomputeDay replaces the site's rollup rows for one site-local day in one
// transaction. The hourly table is keyed by UTC hour, and a site whose offset
// is not a whole number of hours has an hour that straddles local midnight, so
// every whole hour the day touches is recomputed from all events in that hour:
// both neighbouring days then write the same count.
func RecomputeDay(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time) error {
	return recomputeDay(ctx, pool, siteID, day, true, false, false)
}

// recomputeDay replaces the rollups of app events and sessions if health is set.
// It replaces the active installs of the day too. With keepActive, when part of the
// raw data may have expired, it only adds to them: installs that are missing, and
// higher numbers of installs that are stored. Nothing is lowered or deleted. nextKept is
// keepActive of the day after: then that day keeps an hour of this one, if it has it.
func recomputeDay(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time, health, keepActive, nextKept bool) error {
	var zone string
	if err := pool.QueryRow(ctx, `select timezone from sites where id = $1`, siteID).Scan(&zone); err != nil {
		return fmt.Errorf("load site time zone: %w", err)
	}
	start, end := DayBounds(day, location(zone))
	activeEnd := end
	if keepActive && nextKept {
		if before, moved := lastHourMoved(day, location(zone)); moved {
			activeEnd = before
		}
	}
	hourFrom := start.UTC().Truncate(time.Hour)
	hourTo := end.UTC().Truncate(time.Hour)
	if hourTo.Before(end.UTC()) {
		hourTo = hourTo.Add(time.Hour)
	}
	date := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	if err := db.EnsureAppActiveDayPartitions(ctx, pool, date, date.AddDate(0, 0, 1)); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := LockSite(ctx, tx, siteID); err != nil {
			return err
		}
		if !keepActive {
			complete, err := rawcoverage.Complete(ctx, tx, "events", start)
			if err != nil {
				return err
			}
			keepActive = !complete
		}
		var events, sessions bool
		var kept time.Time // raw app events from here on are all there
		if health {
			var err error
			kept, err = rawcoverage.Start(ctx, tx, "app_events")
			if err != nil {
				return err
			}
			events = !hourFrom.Before(kept)
			if events {
				kept = hourFrom
			}
			// Session totals use both session rows and aggregate event pings.
			if events {
				sessions, err = rawcoverage.Complete(ctx, tx, "app_sessions", start)
				if err != nil {
					return err
				}
			}
		}
		type statement struct {
			name string
			sql  string
			args []any
		}
		var statements []statement
		insertActive := `
insert into app_active_day as d (site_id, day, visitor_id, release, platform, country, os_id, device, events, screens, sessions, engagement_ms)
select $1, $2::date, a.* from (` + ActiveDaySelect + `) a where ` + visitdays.VisibleSQL("$1", "$2::date")
		if keepActive {
			insertActive += raiseActive
		} else {
			statements = append(statements, statement{"clear app active day", `delete from app_active_day where site_id = $1 and day = $2 and ` + visitdays.VisibleSQL("$1", "$2::date"), []any{siteID, date}})
		}
		statements = append(statements, statement{"insert app active day", insertActive, []any{siteID, date, start, activeEnd}})
		ofIssues := []statement{
			{"clear issue daily", `delete from app_issue_daily where site_id = $1 and day = $2`, []any{siteID, date}},
			{"insert issue daily", `
insert into app_issue_daily (site_id, issue_id, day, events, installs, crashes)
select site_id, issue_id, $2::date,
       coalesce(sum(occurrences), 0),
       count(distinct install_hash),
       coalesce(sum(occurrences) filter (where ` + CrashPredicate("") + `), 0)
from app_events
where site_id = $1 and ts >= $3 and ts < $4 and issue_id is not null and kind <> 'session'
group by site_id, issue_id`, []any{siteID, date, start, end}},
		}
		ofReleases := []statement{
			{"clear release daily", `delete from app_release_daily where site_id = $1 and day = $2`, []any{siteID, date}},
			{"insert release daily", `
with pings as (
  select distinct session_hash from app_events
  where site_id = $1 and ts >= $3 and ts < $4 and kind = 'session' and session_hash is not null
)
insert into app_release_daily (site_id, day, release, platform, events, crashes, installs, crashed_installs, sessions, crashed_sessions)
select e.site_id, $2::date, e.release, e.platform,
       coalesce(sum(e.occurrences) filter (where e.kind <> 'session'), 0),
       coalesce(sum(e.occurrences) filter (where ` + CrashPredicate("e.") + `), 0),
       count(distinct e.install_hash),
       count(distinct e.install_hash) filter (where ` + CrashPredicate("e.") + `),
       ` + SessionsExpr("e.") + `,
       ` + CrashedSessionsExpr("e.") + `
from app_events e
left join pings p on p.session_hash = e.session_hash
where e.site_id = $1 and e.ts >= $3 and e.ts < $4
group by e.site_id, e.release, e.platform`, []any{siteID, date, start, end}},
		}
		ofSessions := []statement{
			{"clear session daily", `delete from app_session_daily where site_id = $1 and day = $2`, []any{siteID, date}},
			{"insert session daily", `
with s as (
  select release, environment, platform,
         count(*) as sessions,
         count(*) filter (where status = 'errored') as errored,
         count(*) filter (where status = 'crashed') as crashed,
         count(*) filter (where status = 'abnormal') as abnormal,
         count(distinct install_hash) as users,
         count(distinct install_hash) filter (where status = 'crashed') as crashed_users,
         count(distinct install_hash) filter (where status = 'errored') as errored_users
  from app_sessions
  where site_id = $1 and started >= $3 and started < $4
  group by release, environment, platform
), a as (
  select release, environment, platform,
         sum(occurrences) as sessions,
         coalesce(sum(occurrences) filter (where exit_reason = 'errored'), 0) as errored,
         coalesce(sum(occurrences) filter (where exit_reason = 'crashed'), 0) as crashed,
         coalesce(sum(occurrences) filter (where exit_reason = 'abnormal'), 0) as abnormal
  from app_events
  where site_id = $1 and ts >= $3 and ts < $4 and kind = 'session' and session_hash is null
  group by release, environment, platform
)
insert into app_session_daily (site_id, day, release, environment, platform, sessions, errored, crashed, abnormal, users, crashed_users, errored_users)
select $1, $2::date, coalesce(s.release, a.release), coalesce(s.environment, a.environment), coalesce(s.platform, a.platform),
       coalesce(s.sessions, 0) + coalesce(a.sessions, 0),
       coalesce(s.errored, 0) + coalesce(a.errored, 0),
       coalesce(s.crashed, 0) + coalesce(a.crashed, 0),
       coalesce(s.abnormal, 0) + coalesce(a.abnormal, 0),
       coalesce(s.users, 0), coalesce(s.crashed_users, 0), coalesce(s.errored_users, 0)
from s full join a on a.release = s.release and a.environment = s.environment and a.platform = s.platform`, []any{siteID, date, start, end}},
		}
		ofIssueRows := []statement{
			{"clear issue hourly", `delete from app_issue_hourly where site_id = $1 and hour >= $2 and hour < $3`, []any{siteID, kept, hourTo}},
			{"insert issue hourly", `
insert into app_issue_hourly (site_id, issue_id, hour, events)
select * from (
  select site_id, issue_id, to_timestamp(floor(extract(epoch from ts) / 3600) * 3600) as hour, sum(occurrences)
  from app_events
  where site_id = $1 and ts >= $2 and ts < $3 and issue_id is not null and kind <> 'session'
  group by site_id, issue_id, 3
) totals
where totals.hour >= $4 or not exists (
  select from app_issue_hourly h where h.site_id = $1 and h.hour = totals.hour)`, []any{siteID, hourFrom, hourTo, kept}},
			// Tags are keyed by issue, not by day: every issue that had events
			// today gets its rows rebuilt from all its retained events.
			{"clear issue tags", `
delete from app_issue_tags where site_id = $1 and issue_id in (
  select distinct issue_id from app_events where site_id = $1 and ts >= $2 and ts < $3 and issue_id is not null and kind <> 'session')`, []any{siteID, start, end}},
			{"insert issue tags", `
insert into app_issue_tags (site_id, issue_id, key, value, events, last_seen)
select e.site_id, e.issue_id, k.key, left(k.value, 200), sum(e.occurrences), max(e.ts)
from app_events e
cross join lateral (values ('release', e.release), ('environment', e.environment), ('platform', e.platform),
  ('level', e.level), ('process', e.tags->>'process'), ('os', e.os_version), ('device_class', e.device_class),
  ('browser', case when e.platform = 'web' then e.runtime else '' end)) as k(key, value)
where e.site_id = $1 and e.kind <> 'session' and k.value <> '' and e.issue_id in (
  select distinct issue_id from app_events where site_id = $1 and ts >= $2 and ts < $3 and issue_id is not null and kind <> 'session')
group by e.site_id, e.issue_id, k.key, left(k.value, 200)
-- An older issue can get its first event of today after the rows were cleared.
on conflict (issue_id, key, value) do update set events = excluded.events, last_seen = excluded.last_seen`, []any{siteID, start, end}},
		}
		if health {
			for _, daily := range []struct {
				table    string
				complete bool
				steps    []statement
			}{
				{"app_issue_daily", events, ofIssues},
				{"app_release_daily", events, ofReleases},
				{"app_session_daily", sessions, ofSessions},
			} {
				if !daily.complete {
					var saved bool
					if err := tx.QueryRow(ctx, "select exists(select from "+daily.table+" where site_id = $1 and day = $2)", siteID, date).Scan(&saved); err != nil {
						return err
					}
					if saved {
						continue
					}
					daily.steps = daily.steps[1:]
				}
				statements = append(statements, daily.steps...)
			}
			statements = append(statements, ofIssueRows...)
		}
		for _, s := range statements {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				return fmt.Errorf("%s: %w", s.name, err)
			}
		}
		return nil
	})
}

// Target is one app project to refresh and how many past days to reopen.
type Target struct {
	SiteID       int32
	TZ           *time.Location
	LookbackDays int
}

// RecomputeRecent recomputes, for each target, the site-local today and the
// LookbackDays days before it, so late events reopen closed days. It keeps
// going after a failing day and returns the number of days done plus the
// joined errors. Active installs of days whose raw data may have expired are only
// added to, as in RecomputeAll.
func RecomputeRecent(ctx context.Context, pool *pgxpool.Pool, targets []Target, now time.Time) (int, error) {
	return recomputeRecent(ctx, pool, targets, now, nil)
}

func recomputeRecent(ctx context.Context, pool *pgxpool.Pool, targets []Target, now time.Time, light *Light) (int, error) {
	var errs []error
	done := 0
	for _, t := range targets {
		loc := t.TZ
		if loc == nil {
			var zone string
			if err := pool.QueryRow(ctx, `select timezone from sites where id = $1`, t.SiteID).Scan(&zone); err != nil {
				errs = append(errs, fmt.Errorf("site %d: %w", t.SiteID, err))
				continue
			}
			loc = location(zone)
		}
		today := now.In(loc)
		for back := 0; back <= max(t.LookbackDays, 0); back++ {
			if err := ctx.Err(); err != nil {
				return done, errors.Join(append(errs, err)...)
			}
			d := time.Date(today.Year(), today.Month(), today.Day()-back, 0, 0, 0, 0, time.UTC)
			if before := d.AddDate(0, 0, -1); back > 0 && back == t.LookbackDays {
				if _, moved := lastHourMoved(before, loc); moved {
					// Both days change together: the day before is counted again too, or neither.
					if back >= completeDays {
						continue
					}
					if err := recomputeDay(ctx, pool, t.SiteID, before, true, false, false); err != nil {
						errs = append(errs, fmt.Errorf("site %d day %s: %w", t.SiteID, before.Format(time.DateOnly), err))
						continue
					}
					done++
				}
			}
			run := func() error {
				return recomputeDay(ctx, pool, t.SiteID, d, true, back > completeDays, back-1 > completeDays)
			}
			var err error
			if back == 0 && light != nil {
				err = light.fullDay(t.SiteID, run)
			} else {
				err = run()
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("site %d day %s: %w", t.SiteID, d.Format(time.DateOnly), err))
				continue
			}
			done++
		}
	}
	return done, errors.Join(errs...)
}

// Job returns the scheduler job that refreshes every live app project.
func Job(pool *pgxpool.Pool, registry sites.Registry, now func() time.Time) scheduler.Job {
	return job(pool, registry, now, nil)
}

func job(pool *pgxpool.Pool, registry sites.Registry, now func() time.Time, l *Light) scheduler.Job {
	return scheduler.Job{Name: "app-rollups", Every: Every, Run: func(ctx context.Context) error {
		var targets []Target
		for _, s := range registry.All() {
			if s.Kind != sites.KindApp || s.App == nil {
				continue
			}
			targets = append(targets, Target{SiteID: s.ID, TZ: s.TZ, LookbackDays: s.App.MaxReportAgeDays})
		}
		days, err := recomputeRecent(ctx, pool, targets, now(), l)
		if err != nil {
			slog.Error("app rollups", "days", days, "error", err)
		}
		return err
	}}
}

// RecomputeAll rebuilds the days of every live app project from its first raw
// data to today. Stored active installs of days seven or more days back are never
// lowered or deleted, because part of their raw data may have expired: events keep
// the retention they were stored with, so the first day can be incomplete and
// later days can be missing. What the raw data has more is added. The
// rollups of app events and sessions are replaced from the first of these on.
// The recompute-rollups command uses it.
func RecomputeAll(ctx context.Context, pool *pgxpool.Pool, now time.Time) (int, error) {
	rows, err := pool.Query(ctx, `
with app as (
  select id, timezone from sites where kind = 'app' and deleted_at is null
), started as (
  select site_id, min(started) as first from app_sessions where site_id in (select id from app) group by site_id
), product as (
  select site_id, min(ts) as first from events where kind in (0, 1) and site_id in (select id from app) group by site_id
)
select app.id, app.timezone,
       least((select min(ts) from app_events e where e.site_id = app.id), started.first), product.first
from app
left join started on started.site_id = app.id
left join product on product.site_id = app.id
order by app.id`)
	if err != nil {
		return 0, fmt.Errorf("list app projects: %w", err)
	}
	type site struct {
		id              int32
		zone            string
		health, product *time.Time
	}
	var all []site
	for rows.Next() {
		var s site
		if err := rows.Scan(&s.id, &s.zone, &s.health, &s.product); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var errs []error
	done := 0
	for _, s := range all {
		loc := location(s.zone)
		localDay := func(at time.Time) time.Time {
			at = at.In(loc)
			return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
		}
		// Without raw data, the first day is after the last one.
		to := localDay(now)
		health, product := to.AddDate(0, 0, 1), to.AddDate(0, 0, 1)
		if s.health != nil {
			health = localDay(*s.health)
		}
		if s.product != nil {
			product = localDay(*s.product)
		}
		from := health
		if product.Before(from) {
			from = product
		}
		for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
			if err := ctx.Err(); err != nil {
				return done, errors.Join(append(errs, err)...)
			}
			complete := to.AddDate(0, 0, -completeDays) // from this day on
			if err := recomputeDay(ctx, pool, s.id, d, !d.Before(health), d.Before(complete), d.AddDate(0, 0, 1).Before(complete)); err != nil {
				errs = append(errs, fmt.Errorf("site %d day %s: %w", s.id, d.Format(time.DateOnly), err))
				continue
			}
			done++
		}
	}
	return done, errors.Join(errs...)
}
