package closer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/retention"
)

// ErrTotalsNotFinal says that the totals of a day do not stand for its visits, or that
// this can still change. The day keeps its visits; a later try can succeed.
var ErrTotalsNotFinal = errors.New("the totals of the day are not final")

// NotFinal is why a day keeps its visits. As an error it is an ErrTotalsNotFinal.
type NotFinal string

const (
	DayChanged    NotFinal = "day_changed"
	DayWaits      NotFinal = "day_waits"
	DayEmpty      NotFinal = "day_empty"
	UpdateRunning NotFinal = "update_running"
	PurgeOpen     NotFinal = "purge_open"
	PurgeFailed   NotFinal = "purge_failed"
	ErasureOpen   NotFinal = "erasure_open"
	ErasureFailed NotFinal = "erasure_failed"
	StoredDiffer  NotFinal = "totals_differ"
	NotCounted    NotFinal = "visits_not_counted"
)

var notFinalTexts = map[NotFinal]string{
	DayChanged:    "the day was closed again, is not closed or is marked already",
	DayWaits:      "the day waits to be closed again",
	DayEmpty:      "the day has no visits to remove",
	UpdateRunning: "the rollups of the day are not up to date since an update",
	PurgeOpen:     "a data purge of the project is not finished",
	PurgeFailed:   "a data purge that failed has visits of the day on its list",
	ErasureOpen:   "an erasure of the project is not finished",
	ErasureFailed: "an erasure that failed has visits of the day on its list",
	StoredDiffer:  "the stored totals of the day do not match its visits",
	NotCounted:    "the day has raw page views, events, engagement or visits that its totals are not proven to have",
}

func (r NotFinal) Error() string { return ErrTotalsNotFinal.Error() + ": " + notFinalTexts[r] }

func (r NotFinal) Is(target error) bool { return target == ErrTotalsNotFinal }

// MarkDetailsRemoved makes the totals of a closed day final, so that its single visits may be
// deleted. version is the one that query.Engine.WriteDetailTotals returned for the day.
// Nothing else may set day_close.detail_removed_at. In the same transaction the day gets its
// record in detail_removal_day, without which nothing is deleted. The visits can be deleted
// UnmarkTime later at the earliest, by the clock of the database.
//
// Of the totals it compares only the sums. DifferingTotals, before it, compares everything.
//
// It marks the day only if all of this is true while no day is closed or rebuilt:
//   - its rollups have layout, the one of this server. After an update, RollupBackfill has to
//     rebuild the day first: without its visits, what is new in the layout is lost;
//   - the day has that version and does not wait to be closed again;
//   - no purge and no erasure of the project is open. They delete visits in batches, and put
//     the day on the list only at the end. One that has failed holds back the days of the
//     visits that it found;
//   - rollup_day, the stored totals and the visits that are there agree. With rollup_day in
//     by.Accept it may differ: a person has decided for the totals as they are. A day without
//     visits has no rollup. A day with no row at all is not marked: it has nothing to delete;
//   - each of its raw rows is proven to be counted, see notCountedSQL, or RawEvents is in by.Accept;
//   - by.Allowed has no error. It is asked last, in the transaction that sets the mark.
//
// With the mark, the rollups lose the names that the stored totals hide, see hideNames: without the
// visits the numbers of "Other" could not be counted any more. Either all of it is done or nothing.
//
// Otherwise the error is a NotFinal, or that of by.Allowed.
func MarkDetailsRemoved(ctx context.Context, pool *pgxpool.Pool, layout RollupLayout, siteID int32, day time.Time, version int, by Marker) error {
	day = date(day)
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Before the other lock, which many wait for: who writes totals can hold this one for long.
		if err := lockTotals(ctx, tx, siteID); err != nil {
			return err
		}
		// Reading all raw rows of a large day takes 1.5 s for 600,000 events, so it is done before
		// the closing of days has to wait. It stays right: who stores a late event holds the
		// next lock and puts the day into dirty_day in the same transaction.
		var notCounted int64
		if !slices.Contains(by.Accept, RawEvents) {
			var err error
			if notCounted, err = notCountedVisits(ctx, tx, siteID, day); err != nil {
				return err
			}
		}
		if err := LockRollupRefresh(ctx, tx); err != nil {
			return fmt.Errorf("lock rollup refresh: %w", err)
		}
		var reason NotFinal
		if err := tx.QueryRow(ctx, whyNotFinalSQL, siteID, day, version, layout.Version(), by.Seen != "" || slices.Contains(by.Accept, "rollup_day"), by.Seen != "").Scan(&reason); err != nil {
			return fmt.Errorf("check the totals of a day: %w", err)
		}
		if reason == "" && notCounted > 0 {
			reason = NotCounted
		}
		if reason == "" && by.Seen != "" {
			if _, seen, err := Seen(ctx, tx, siteID, day); err != nil {
				return err
			} else if seen != by.Seen {
				reason = StoredDiffer
			}
		}
		if reason != "" {
			return reason
		}
		if by.Allowed != nil {
			if err := by.Allowed(ctx, tx); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `
update day_close set detail_removed_at=clock_timestamp(), version=version+1
where site_id=$1 and day=$2 and status='done' and version=$3 and detail_removed_at is null`, siteID, day, version)
		if err != nil {
			return fmt.Errorf("mark a day without single visits: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return DayChanged
		}
		differs := by.Seen != "" || slices.ContainsFunc(by.Accept, func(name string) bool { return name != RawEvents })
		if err := hideNamesForGood(ctx, tx, siteID, day, differs); errors.Is(err, errNamesDiffer) {
			return StoredDiffer
		} else if err != nil {
			return err
		}
		sum, err := TotalsChecksum(ctx, tx, siteID, day)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,version,program,checksum,marked_with,own_day,own_until_finished)
select site_id,day,detail_removed_at,$3,detail_removed_at+$4::interval,version,$5,$6,(`+visitCountsSQL+`),(`+ownDaySQL+`),not (`+lastingDaySQL+`)
from day_close where site_id=$1 and day=$2`, siteID, day, by.By, UnmarkTime, by.Program, sum); err != nil {
			return fmt.Errorf("record a day without single visits: %w", err)
		}
		return nil
	})
}

// UnmarkTime is how long the mark of a day can be taken back at least.
const UnmarkTime = 7 * 24 * time.Hour

// Marker says who marks a day: "job" or a person, and with which version of the program.
type Marker struct {
	By, Program string
	Accept      []string // what may differ, as Comparison.Differ has it
	// Seen is the check sum of Comparison, if a person has accepted that reports from the stored
	// totals show other numbers than the visits. Then this has to be the same, and the
	// sums are not compared: a visit that is there twice counts once in some of them.
	Seen string
	// Allowed says with an error that the owner of the project does not want the mark now. What
	// it reads has to be locked until tx ends. The locks of the totals and of closing are held,
	// so it may wait only for rows whose owner waits for neither.
	Allowed func(ctx context.Context, tx pgx.Tx) error
}

// visitCountsSQL is what the day $2 of site $1 has. A purge or an erasure changes it.
const visitCountsSQL = `select jsonb_build_object(
  'visits', (select jsonb_build_array(count(*),sum(pageviews),sum(custom),sum(engagement_ms)) from sessions_closed where site_id=$1 and day=$2),
  'events', (select count(*) from custom_closed where site_id=$1 and day=$2),
  'pages', (select jsonb_build_array(count(*),sum(pageviews)) from verified_page_sessions where site_id=$1 and day=$2))`

// ErrCannotUnmark says that a day is not marked, or that its visits are being deleted.
var ErrCannotUnmark = errors.New("the day has no mark that can be taken back")

// UnmarkDetails takes the mark of a day back, and its stored totals. The visits are all there,
// so the reports count them again, and the rollups get back the names that they had. If a purge or an erasure has deleted some since the mark,
// the day is closed again. Events that came late meanwhile were not counted and are not now.
func UnmarkDetails(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time) (closeAgain bool, err error) {
	day = date(day)
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockTotals(ctx, tx, siteID); err != nil {
			return err
		}
		if err := LockRollupRefresh(ctx, tx); err != nil {
			return fmt.Errorf("lock rollup refresh: %w", err)
		}
		err := tx.QueryRow(ctx, `delete from detail_removal_day where site_id=$1 and day=$2 and began_at is null returning marked_with<>(`+visitCountsSQL+`)`, siteID, day).Scan(&closeAgain)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCannotUnmark
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update day_close set detail_removed_at=null, version=version+1 where site_id=$1 and day=$2 and detail_removed_at is not null`, siteID, day)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrCannotUnmark
		}
		shared, err := sharedDimensions(ctx, tx, siteID, day)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from detail_totals_day where site_id=$1 and day=$2 and kind<>$3`, siteID, day, SharedNames); err != nil {
			return err
		}
		if !closeAgain { // which brings the names back too
			return showNames(ctx, tx, siteID, day, shared)
		}
		_, err = tx.Exec(ctx, `insert into dirty_day(site_id,day,reason) values ($1,$2,'detail_unmark') on conflict do nothing`, siteID, day)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("take the mark of %s of site %d back: %w", day.Format(time.DateOnly), siteID, err)
	}
	return closeAgain, nil
}

// DeleteUnmarkedTotals deletes the stored totals of days that were not marked after all: a
// check refused it, or the server stopped in between. Nothing reads them, but they have names
// from single visits, so nothing of a deleted visit may stay in them. An erasure or purge
// calls it after its visits are gone.
func DeleteUnmarkedTotals(ctx context.Context, pool *pgxpool.Pool, siteID int32) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Waits for a writer that has read the visits before they were deleted, and for a day
		// that is being marked.
		if err := lockTotals(ctx, tx, siteID); err != nil {
			return err
		}
		return deleteUnmarkedTotals(ctx, tx, siteID)
	})
}

func deleteUnmarkedTotals(ctx context.Context, tx pgx.Tx, siteID int32) error {
	if _, err := tx.Exec(ctx, `
delete from detail_totals_day t where t.site_id=$1 and t.kind<>$2 and not exists (
  select 1 from day_close marked
  where marked.site_id=t.site_id and marked.day=t.day and marked.detail_removed_at is not null
) and not exists (
  -- Such a day has lost its mark, but its visits are gone: these totals are the only copy.
  select 1 from detail_removal_day begun
  where begun.site_id=t.site_id and begun.day=t.day and begun.began_at is not null
)`, siteID, SharedNames); err != nil {
		return fmt.Errorf("delete unmarked totals: %w", err)
	}
	return nil
}

// DeleteLeftTotals is DeleteUnmarkedTotals for every project that has such totals, whatever its
// settings are. It leaves out a project whose totals somebody is writing at this moment.
func DeleteLeftTotals(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `
select distinct t.site_id from detail_totals_day t
where t.kind='total' and not exists (
  select 1 from day_close marked where marked.site_id=t.site_id and marked.day=t.day and marked.detail_removed_at is not null
) and not exists (
  select 1 from detail_removal_day begun where begun.site_id=t.site_id and begun.day=t.day and begun.began_at is not null)`)
	if err != nil {
		return fmt.Errorf("find unmarked totals: %w", err)
	}
	siteIDs, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return fmt.Errorf("find unmarked totals: %w", err)
	}
	var failed error
	for _, siteID := range siteIDs {
		failed = errors.Join(failed, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var free bool
			if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1, $2)`, retention.TotalsLockClass, siteID).Scan(&free); err != nil || !free {
				return err
			}
			return deleteUnmarkedTotals(ctx, tx, siteID)
		}))
	}
	return failed
}

func lockTotals(ctx context.Context, tx pgx.Tx, siteID int32) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1, $2)`, retention.TotalsLockClass, siteID); err != nil {
		return fmt.Errorf("lock stored totals: %w", err)
	}
	return nil
}

// $1 is the project and $2 the day.
const (
	openPurgeSQL     = `exists (select 1 from data_purge_requests r where r.site_id=$1 and r.status not in ('done','failed'))`
	openErasureSQL   = `exists (select 1 from profile_erasure_requests r where r.site_id=$1 and r.status not in ('done','failed'))`
	failedPurgeSQL   = `exists (select 1 from data_purge_requests r join data_purge_sessions v on v.request_id=r.id where r.site_id=$1 and r.status='failed' and v.local_day between $2::date-1 and $2::date+1)`
	failedErasureSQL = `exists (select 1 from profile_erasure_requests r join profile_erasure_sessions v on v.request_id=r.id where r.site_id=$1 and r.status='failed' and v.local_day between $2::date-1 and $2::date+1)`
)

// DeletionReason tells which purge or erasure keeps the single visits of a day from being
// deleted, also after it is marked, or "".
func DeletionReason(ctx context.Context, db rowQuerier, siteID int32, day time.Time) (NotFinal, error) {
	var reason NotFinal
	if err := db.QueryRow(ctx, `select case
  when `+openPurgeSQL+` then 'purge_open'
  when `+openErasureSQL+` then 'erasure_open'
  when `+failedPurgeSQL+` then 'purge_failed'
  when `+failedErasureSQL+` then 'erasure_failed'
  else '' end`, siteID, day).Scan(&reason); err != nil {
		return "", fmt.Errorf("look for deletions of the project: %w", err)
	}
	return reason, nil
}

// RawEventsOfDay and RawSessionsOfDay are conditions for the raw rows of day $2 of site $1. A
// visit can go on after midnight, and its rows keep its day. Old events have no local day.
const (
	RawEventsOfDay   = `site_id=$1 and ts>=($2::date-1)::timestamp at time zone 'UTC' and ts<($2::date+4)::timestamp at time zone 'UTC' and coalesce(local_day,(ts at time zone 'UTC')::date)=$2::date`
	RawSessionsOfDay = `site_id=$1 and start>=($2::date-1)::timestamp at time zone 'UTC' and start<($2::date+4)::timestamp at time zone 'UTC' and local_day=$2::date`
)

// ownDaySQL says whether day $2 of site $1 has rows that keep imported numbers away from it, as
// native_days in internal/query/sql_imported.go. A raw event without a local day does not, nor
// do the last pages of a visit from the day before.
const ownDaySQL = `select exists (select 1 from sessions_closed where site_id=$1 and day=$2) or exists (select 1 from custom_closed where site_id=$1 and day=$2)
  or exists (select 1 from sessions where ` + RawSessionsOfDay + `) or exists (select 1 from events where ` + RawEventsOfDay + ` and local_day is not null)`

// OwnDay says what the record of a day would keep if the day were marked now: whether imported
// numbers stay away from it, also if it has no row in rollup_day.
func OwnDay(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time) (own bool, err error) {
	if err := pool.QueryRow(ctx, ownDaySQL, siteID, date(day)).Scan(&own); err != nil {
		return false, fmt.Errorf("look for rows of a day: %w", err)
	}
	return own, nil
}

// lastingDaySQL is ownDaySQL without raw rows of engagement or Web Vitals only. No total has such rows and closing
// the day leaves them out, so imported numbers would show again as soon as they expire.
const lastingDaySQL = `select exists (select 1 from sessions_closed where site_id=$1 and day=$2) or exists (select 1 from custom_closed where site_id=$1 and day=$2)
  or exists (select 1 from sessions where ` + RawSessionsOfDay + ` and (pageviews>0 or events>0)) or exists (select 1 from events where ` + RawEventsOfDay + ` and local_day is not null and kind in (0,1) and ` + notVitalsSQL + `)`

// countedStepsSQL has the page views and events that closed visits of site $1 contain, for the
// visits in raw. Closing a visit writes each of its page views and events into seq, with its time
// in seq_at, so a raw row with the same visit, time and path or name was counted. A visit that an
// early version closed has no times, and proves nothing.
//
// Neither does one with more steps than its numbers say: an update rebuilds the steps from raw
// rows that came later, but not the numbers. An early version could also store a visit twice, with
// every step twice in each copy.
//
// A visit closed by 0.2.4 lists Web Vitals but does not count them. Its ordinary events must fit
// both custom and the duration. DifferingTotals counts names, goals and
// revenue from closed rows, so it cannot see a purchase missing there.
// Compare the raw projection as a multiset on the visit's day, including
// events across midnight. Expired raw rows need not still be there.
const countedStepsSQL = `visits as materialized (
  select day, session_id, visitor_id, pageviews, custom, engagement_ms, flags, seq, seq_at, started_at, duration_ms from sessions_closed
  where site_id=$1 and day between $2::date-2 and $2::date+1 and session_id in (select session_id from raw)
), steps as materialized (
  select v.session_id, u.at as ts, case when u.code>0 then u.code>>2 else u.code end as step, u.code
  from visits v cross join lateral unnest(v.seq, v.seq_at) u(code, at)
), candidates as materialized (
  select v.session_id, s.custom_steps>v.custom and v.custom>0 as check_events
  from (
    select session_id, sum(pageviews) as pageviews, sum(custom) as custom, count(*) as copies,
           bool_or(flags & ` + lateCustomFlag + ` <> 0) as late,
           min(started_at) as started_at, max(duration_ms) as duration_ms
    from visits group by session_id
  ) v join (
    select session_id, count(*) filter (where code>0) as pageviews, count(*) filter (where code<0) as custom_steps,
           count(*) filter (where code in ` + webVitalsStepSQL + `) as vitals,
           max(ts) filter (where code<0 and code not in ` + webVitalsStepSQL + `) as last_event
    from steps group by session_id
  ) s using (session_id)
  where s.pageviews<=v.pageviews and not v.late and (
    s.custom_steps<=v.custom or
    (v.session_id<>0 and v.copies=1 and s.custom_steps-s.vitals=v.custom and
      (v.custom=0 or round(extract(epoch from (s.last_event-v.started_at))*1000)<=v.duration_ms))
  )
), mixed as materialized (
  select session_id, day, visitor_id from candidates join visits using (session_id) where check_events
), missing as (
  select e.session_id, e.name_id, e.path_id, e.props, e.revenue_micros, e.revenue_currency,
         e.source_id, e.utm_source_id, e.medium_id, e.campaign_id, e.utm_content_id, e.utm_term_id, e.utm_medium_id
  from events e join mixed using (session_id)
  where exists (select 1 from mixed) and e.site_id=$1 and e.kind=1 and ` + notVitalsSQL + `
    and e.ts>=($2::date-3)::timestamp at time zone 'UTC' and e.ts<($2::date+4)::timestamp at time zone 'UTC'
  except all
  select c.session_id, c.name_id, c.path_id, c.props, c.revenue_micros, c.revenue_currency,
         c.event_source_id, c.event_utm_source_id, c.event_utm_medium_id, c.event_utm_campaign_id,
         c.event_utm_content_id, c.event_utm_term_id, c.event_raw_utm_medium_id
  from custom_closed c join mixed using (session_id, day, visitor_id)
  where exists (select 1 from mixed) and c.site_id=$1 and c.day between $2::date-2 and $2::date+1
), counted as (
  select session_id, ts, step from steps join candidates using (session_id)
  where not exists (select 1 from missing m where m.session_id=steps.session_id)
)`

// notVitalsSQL leaves Web Vitals out of the raw rows. They are measurements of a page, not
// something that a visit did: closed visits do not list them, except those that a version up to
// 0.2.4 closed. One that comes late is no reason to keep a day.
const notVitalsSQL = `(kind<>1 or name_id not in (select id from dict where kind=7 and value='Web Vitals'))`

// rawStepSQL is the step of a raw page view or event, as countedStepsSQL has it.
const rawStepSQL = `case when kind=0 then path_id else -name_id end`

// engagementProofSQL is the key in detail_removal_counted for the engagement of a visit on another day.
// Its rows are milliseconds.
const engagementProofSQL = `sha256(convert_to(session_id||'/engagement','UTF8'))`

// proofSQL is the proof of a step in detail_removal_counted.
const proofSQL = `sha256(convert_to(concat_ws('/', session_id, (extract(epoch from ts)*1000000)::bigint, step),'UTF8'))`

// notCountedSQL has the visits of day $2 of site $1 with something raw that the totals are not
// proven to have:
//   - a page view or an event that no closed visit contains, as often as it is there. Closed visits
//     of the days around count, because a visit can go over midnight, and so does what
//     KeepProofs has left of them;
//   - a row of sessions with page views, events or engagement that the closed visit does not have.
//     A visit that goes on after its day was closed leaves one;
//   - raw engagement that can be late. The closed visit has only the sum, so it is any more than that,
//     and any at all if a raw page view or event of the visit on this day is gone. If the visit
//     itself is gone, it is more than KeepProofs has noted, or any next to a day whose visits were
//     deleted.
//
// Engagement of a visit without a page view or event is in no total, and is no reason: its row of
// sessions says so. Neither is a visit on the list of a purge or an erasure. Of a visit on the list
// of an erasure, though, what belongs to another person has to be counted.
const notCountedSQL = `
with raw as materialized (
  select session_id, ts, kind, ` + rawStepSQL + ` as step, engagement_ms, profile_id from events where ` + RawEventsOfDay + ` and kind in (0,1,2) and ` + notVitalsSQL + `
), ` + countedStepsSQL + `, rest as (
  select session_id, ts, step, count(*) as rows from (
    select session_id, ts, step from raw where kind<2 except all select session_id, ts, step from counted
  ) r group by 1,2,3
), proven as materialized (
  select proof, sum(rows) as rows from detail_removal_counted where site_id=$1 and day=$2 group by proof
), unproven as materialized (
  select r.session_id, r.ts, r.step from (select *, ` + proofSQL + ` as proof from rest) r left join proven p using (proof)
  where r.rows>coalesce(p.rows,0)
), listed as materialized (
  select distinct k.session_id, k.profile_id from (` + purgedVisitsSQL + ` union all` + erasedVisitsSQL + `
  ) k where k.site_id=$1 and k.local_day between $2::date-1 and $2::date+1
), engaged as materialized (
  select session_id, sum(engagement_ms) as ms from raw where kind=2 group by session_id having sum(engagement_ms)>0
), over_counted as materialized (
  select e.session_id from engaged e join (select session_id, sum(engagement_ms) as ms from visits group by session_id) c using (session_id) where e.ms>c.ms
  union all
  select s.session_id from steps s join engaged using (session_id)
  left join (select distinct session_id, ts, step from raw where kind<2) r using (session_id, ts, step)
  where r.session_id is null and s.step not in ` + webVitalsStepSQL + ` and (s.ts is null or (s.ts at time zone (select timezone from sites where id=$1))::date=$2::date)
  union all
  select e.session_id from (
    select g.*, ` + engagementProofSQL + ` as proof from engaged g where not exists (select 1 from visits v where v.session_id=g.session_id)
  ) e left join proven p using (proof)
  left join (select distinct session_id from sessions where ` + aroundDaySQL + ` and pageviews=0 and events=0) viewless using (session_id)
  where case when p.proof is not null then e.ms>p.rows
    else viewless.session_id is null and (select exists (select 1 from detail_removal_day b where b.site_id=$1 and b.began_at is not null and b.day between $2::date-2 and $2::date+1)) end
), nobodys as materialized (
  select k.session_id from listed k where not exists (select 1 from raw r where r.kind=2 and r.session_id=k.session_id and r.profile_id<>k.profile_id)
)
select r.session_id from unproven u join raw r using (session_id, ts, step)
where r.kind<2 and not exists (select 1 from listed k where k.session_id=r.session_id and (k.profile_id is null or r.profile_id is null or r.profile_id=k.profile_id))
union
select o.session_id from over_counted o where not exists (select 1 from nobodys n where n.session_id=o.session_id)
union
select s.session_id from (select session_id, pageviews, events, engagement_ms from sessions where ` + RawSessionsOfDay + `) s
left join (
  select session_id, sum(pageviews) as pageviews, sum(custom) as events, sum(engagement_ms) as engagement_ms
  from sessions_closed where site_id=$1 and day=$2 group by session_id
) c using (session_id)
where (case when c.session_id is null then s.pageviews>0 or s.events>0 else s.pageviews>c.pageviews or s.events>c.events or s.engagement_ms>c.engagement_ms end)
  and not exists (select 1 from listed k where k.session_id=s.session_id)`

// aroundDaySQL is a condition for the raw visits that can have rows on day $2 of site $1.
const aroundDaySQL = `site_id=$1 and start>=($2::date-3)::timestamp at time zone 'UTC' and start<($2::date+4)::timestamp at time zone 'UTC'`

// notCountedVisits counts the visits of notCountedSQL.
func notCountedVisits(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (visits int64, err error) {
	err = withoutNestedLoops(ctx, tx, func() error {
		return tx.QueryRow(ctx, `select count(*) from (`+notCountedSQL+`) v`, siteID, date(day)).Scan(&visits)
	})
	if err != nil {
		return 0, fmt.Errorf("count the visits that no total is proven to have: %w", err)
	}
	return visits, nil
}

// withoutNestedLoops has each table read once, however wrong the estimates are: nothing is known
// about rows that a statement has just put together.
func withoutNestedLoops(ctx context.Context, tx pgx.Tx, do func() error) error {
	var before string
	if err := tx.QueryRow(ctx, `select current_setting('enable_nestloop')`).Scan(&before); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `set local enable_nestloop = off`); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select set_config('enable_nestloop', $1, true)`, before)
	return err
}

// NotCountedVisits returns how many visits of a day have raw rows that no total is proven to have.
func NotCountedVisits(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time) (visits int64, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		visits, err = notCountedVisits(ctx, tx, siteID, day)
		return err
	})
	return visits, err
}

// KeepProofs notes which raw rows of other days belong to visits of a day and were counted with
// them, see detail_removal_counted. It also notes how much raw engagement those visits have there, and
// visits without a page view or event, which no total has. It has to be done before the first closed visit of the day is
// deleted: afterwards nothing tells those rows from ones that came late.
func KeepProofs(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time) error {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return withoutNestedLoops(ctx, tx, func() error {
			_, err := tx.Exec(ctx, `
with raw as materialized (
  select coalesce(local_day,(ts at time zone 'UTC')::date) as day, session_id, ts, kind, `+rawStepSQL+` as step, engagement_ms
  from events where site_id=$1 and ts>=($2::date-2)::timestamp at time zone 'UTC' and ts<($2::date+4)::timestamp at time zone 'UTC'
    and coalesce(local_day,(ts at time zone 'UTC')::date)<>$2::date and kind in (0,1,2) and `+notVitalsSQL+`
    and session_id in (select session_id from sessions_closed where site_id=$1 and day=$2
      union all select session_id from sessions where `+RawSessionsOfDay+` and pageviews=0 and events=0)
), `+countedStepsSQL+`, known as (
  select session_id, ts, step, count(*) as rows from counted group by 1,2,3
)
insert into detail_removal_counted(site_id,day,visit_day,proof,rows)
select $1, day, $2, `+proofSQL+`, least(r.rows,k.rows)
from (select day, session_id, ts, step, count(*) as rows from raw where kind<2 group by 1,2,3,4) r join known k using (session_id, ts, step)
union all
select $1, day, $2, `+engagementProofSQL+`, least(r.ms,c.ms,2147483647)
from (select day, session_id, coalesce(sum(engagement_ms) filter (where kind=2),0) as ms from raw group by 1,2) r
left join (select session_id, sum(engagement_ms) as ms from visits group by 1) c using (session_id)
on conflict do nothing`, siteID, date(day))
			return err
		})
	})
	if err != nil {
		return fmt.Errorf("note which raw rows of other days were counted: %w", err)
	}
	return nil
}

// DeleteOldProofs deletes the proofs of KeepProofs for days that have no raw events left. Nothing
// asks for them again.
func DeleteOldProofs(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `select distinct site_id, day from detail_removal_counted`)
	if err != nil {
		return fmt.Errorf("find old proofs: %w", err)
	}
	days, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (d siteDay, err error) {
		err = row.Scan(&d.siteID, &d.day)
		return d, err
	})
	if err != nil {
		return fmt.Errorf("find old proofs: %w", err)
	}
	for _, d := range days {
		if _, err := pool.Exec(ctx, `delete from detail_removal_counted where site_id=$1 and day=$2 and not exists (select 1 from events where `+RawEventsOfDay+`)`, d.siteID, d.day); err != nil {
			return fmt.Errorf("delete old proofs: %w", err)
		}
	}
	return nil
}

const whyNotFinalSQL = `
with visits as (
  select count(distinct visitor_id) as visitors, count(*) as visits, coalesce(sum(pageviews),0)::bigint as pageviews,
         count(*) filter (where pageviews=1 and custom=0) as bounces,
         coalesce(sum(duration_ms),0)::bigint as duration_ms, coalesce(sum(engagement_ms),0)::bigint as engagement_ms
  from sessions_closed where site_id=$1 and day=$2
)
select case
  when not exists (
    select 1 from day_close where site_id=$1 and day=$2 and status='done' and version=$3 and detail_removed_at is null
  ) then 'day_changed'
  when not exists (
    select 1 from rollup_state where singleton and (
      pending_layout_version is null and layout_version=$4
      or pending_layout_version=$4 and (last_processed_day,last_processed_site_id)>=($2,$1))
  ) then 'update_running'
  when exists (select 1 from dirty_day where site_id=$1 and day=$2) then 'day_waits'
  when ` + openPurgeSQL + ` then 'purge_open'
  when ` + openErasureSQL + ` then 'erasure_open'
  when ` + failedPurgeSQL + ` then 'purge_failed'
  when ` + failedErasureSQL + ` then 'erasure_failed'
  when (select visits.visits=0 from visits)
    and not exists (select 1 from verified_page_sessions where site_id=$1 and day=$2)
    and not exists (select 1 from custom_closed where site_id=$1 and day=$2)
    and not exists (select 1 from events where ` + RawEventsOfDay + `)
    and not exists (select 1 from sessions where ` + RawSessionsOfDay + `) then 'day_empty'
  when not $5::boolean and ((select visits.visits>0 from visits) or exists (select 1 from rollup_day where site_id=$1 and day=$2)) and not exists (
    select 1 from visits join rollup_day r on r.site_id=$1 and r.day=$2
    where (r.visitors,r.visits,r.pageviews,r.bounces,r.duration_ms,r.engagement_ms)
        = (visits.visitors,visits.visits,visits.pageviews,visits.bounces,visits.duration_ms,visits.engagement_ms)
  ) then 'totals_differ'
  when $6::boolean and not exists (select 1 from detail_totals_day where site_id=$1 and day=$2 and kind='total') then 'totals_differ'
  when not $6::boolean and not exists (
    select 1 from visits join detail_totals_day t on t.site_id=$1 and t.day=$2 and t.kind='total'
    where (t.visitors,t.visits,t.pageviews,t.bounces,t.duration_ms,t.engagement_ms)
        = (visits.visitors,visits.visits,visits.pageviews,visits.bounces,visits.duration_ms,visits.engagement_ms)
  ) then 'totals_differ'
  else ''
end`

// lockRebuildable takes the lock of the job that closes days and returns those of siteIDs
// whose day may be rebuilt. The totals of the others are final: their single visits are
// removed, see day_close.detail_removed_at, so a rebuild would count too few or none.
//
// Whoever marks a day holds the same lock, so the answer is right until tx ends.
func lockRebuildable(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32) ([]int32, error) {
	if err := LockRollupRefresh(ctx, tx); err != nil {
		return nil, fmt.Errorf("lock rollup refresh: %w", err)
	}
	rows, err := tx.Query(ctx, `
select site_id from unnest($2::int[]) with ordinality as wanted(site_id, position)
where not exists (
  select 1 from day_close closed
  where closed.site_id=wanted.site_id and closed.day=$1 and closed.detail_removed_at is not null
)
order by position`, day, siteIDs)
	if err != nil {
		return nil, fmt.Errorf("find days with final totals: %w", err)
	}
	rebuildable, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, fmt.Errorf("find days with final totals: %w", err)
	}
	return rebuildable, nil
}

// lockClosed is lockRebuildable for work on days that are closed already. It leaves out the
// sites that have no closed day any more, because the project is being erased: a rebuild
// would leave rows behind. The erase deletes the row of day_close before the totals and
// waits for it until tx ends, so it then deletes what tx has written.
func lockClosed(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32) ([]int32, error) {
	if err := LockRollupRefresh(ctx, tx); err != nil {
		return nil, fmt.Errorf("lock rollup refresh: %w", err)
	}
	rows, err := tx.Query(ctx, `
select site_id from day_close
where day=$1 and site_id=any($2) and status='done' and detail_removed_at is null
order by site_id for update`, day, siteIDs)
	if err != nil {
		return nil, fmt.Errorf("lock closed days: %w", err)
	}
	closed, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, fmt.Errorf("lock closed days: %w", err)
	}
	return closed, nil
}

// notFinalSQL is true for a row closed of a day that lockRebuildable would return.
const notFinalSQL = `not exists (
  select 1 from day_close final
  where final.site_id=closed.site_id and final.day=closed.day and final.detail_removed_at is not null
)`
