package writer

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/deletedvisits"
	"supermetry/internal/dict"
)

// lateAfter is the age from which rows are compared with the deletions in the
// database. A deletion looks twice, two minutes apart, so it finds the rows that
// are stored sooner by itself.
const lateAfter = time.Minute

// lateRowsLockID is held by a transaction with late rows until it has committed.
// Without it, the event and the visit of a deletion could each miss the other.
const lateRowsLockID = 7469006

var (
	errDeleted  = errors.New("writer: a deletion covers some of the rows")
	errTurnLate = errors.New("writer: rows became late while they were stored")
)

// lateRow is an event or a visit that is stored long after its arrival.
type lateRow struct {
	site             int32
	session, visitor int64
	day              time.Time
	first, last      time.Time // of an event, its time
	received         time.Time
	profile          []byte // the hash of an event's profile
	visit            bool
	direct           bool  // a delivery can be reported on a later day
	source           int32 // of a visit
	country          string
}

// SetQueryInvalidator registers a callback for late deletions before the writer starts.
func (w *Writer) SetQueryInvalidator(invalidate func(int32)) { w.invalidateSite = invalidate }

// endVisits keeps the next hits of deleted visits from storing them again.
func (w *Writer) endVisits(rows []deletedRow) {
	memory, ok := w.sess.(deletedvisits.Sessions)
	if !ok {
		return
	}
	bySite := make(map[int32][]int64)
	for _, row := range rows {
		if row.table != "" {
			bySite[row.site] = append(bySite[row.site], row.session)
		}
	}
	for site, visits := range bySite {
		memory.EndVisits(site, visits)
	}
}

// deletedRow is a row that a deletion covers.
type deletedRow struct {
	lateRow
	table   string // of the visits of the deletion; "" for a whole site
	request int64
	erased  []byte // the hash of the deleted profile
	known   bool   // the deletion knows the visit already
	shared  bool   // stored events name someone else in the visit
}

// lateRows says how rows are compared with the deletions.
type lateRows[T any] struct {
	invalidateSite func(int32)
	of             func(*T) (lateRow, bool)
	// wait reports whether a late row cannot be compared yet; nil if all can.
	wait func(*T) bool
	// sharedBy finds the visits that are someone else's too because of rows that are not
	// stored yet; nil if there are none.
	sharedBy func([]deletedRow) map[int]bool
	// end takes the visits of the deletions out of memory. It does not get those that are
	// someone else's too: their last update may still wait there.
	end func([]deletedRow)
	// sample finds a stored row again; nil if rows can be stored twice without harm.
	sample func(*T) *dbretry.Sample
}

// storeUndeleted stores rows with write in one transaction, without those that a
// deletion covers: a data purge, the erasure of a profile or that of a site. The
// check comes last, because write can wait for a lock. Transactions with late rows
// run one after the other. It returns errDayClosing if it does not get a lock
// within lockWait, or if a late row has to wait.
func storeUndeleted[T any](ctx, work context.Context, once dbretry.Once, lockWait time.Duration, rows []T, late lateRows[T], write func(pgx.Tx, []T) error) error {
	var deleted []deletedRow
	alone := false
	for i := range rows {
		if _, ok := late.of(&rows[i]); ok {
			alone = true
			break
		}
	}
	for {
		covered := map[int]bool{}
		store := func(tx pgx.Tx) error {
			// Before any other lock: a transaction that waits here must not hold one
			// that the transaction in front of it, or the job that closes days, needs.
			if alone {
				if err := lockLateRows(ctx, tx, lockWait); err != nil {
					return err
				}
			}
			if len(deleted) > 0 {
				if err := lockDayClose(ctx, tx, lockWait); err != nil {
					return err
				}
			}
			if len(rows) > 0 {
				if err := write(tx, rows); err != nil {
					return err
				}
			}
			if err := deleteVisits(ctx, tx, deleted, late.sharedBy); err != nil {
				return err
			}
			var old []lateRow
			var index []int
			for i := range rows {
				if row, ok := late.of(&rows[i]); ok {
					if late.wait != nil && late.wait(&rows[i]) { // it became late just now
						return errDayClosing
					}
					old, index = append(old, row), append(index, i)
				}
			}
			if len(old) > 0 && !alone {
				return errTurnLate
			}
			found, err := findDeleted(ctx, tx, old, func(i int) { covered[index[i]] = true })
			if err != nil || len(found) == 0 {
				return err
			}
			late.end(ownVisits(found, late.sharedBy))
			deleted = append(deleted, found...)
			return errDeleted
		}
		var err error
		if late.sample == nil {
			// Without the settings a connection that has gone silent keeps its visits locked, and
			// the next try waits for them.
			err = pgx.BeginTxFunc(ctx, once.Pool, db.QuietTx, store)
		} else {
			err = once.Do(ctx, work, func(_ context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
				if err := store(tx); err != nil || len(rows) == 0 {
					return nil, err
				}
				return late.sample(&rows[0]), nil
			})
		}
		if errors.Is(err, errTurnLate) {
			alone = true
			continue
		}
		if !errors.Is(err, errDeleted) {
			if err == nil && len(deleted) > 0 {
				if late.invalidateSite != nil {
					seen := make(map[int32]bool)
					for _, row := range deleted {
						if !row.known && !seen[row.site] {
							late.invalidateSite(row.site)
							seen[row.site] = true
						}
					}
				}
				slog.Info("writer left out rows that a deletion covers", "count", len(deleted))
			}
			return err
		}
		left := make([]T, 0, len(rows)-len(covered))
		for i := range rows {
			if !covered[i] {
				left = append(left, rows[i])
			}
		}
		rows = left
	}
}

// ownVisits returns the rows without those of visits that are someone else's too.
func ownVisits(rows []deletedRow, sharedBy func([]deletedRow) map[int]bool) []deletedRow {
	var waiting map[int]bool
	if sharedBy != nil {
		waiting = sharedBy(rows)
	}
	own := make([]deletedRow, 0, len(rows))
	for i, row := range rows {
		if !row.shared && !waiting[i] {
			own = append(own, row)
		}
	}
	return own
}

func lockLateRows(ctx context.Context, tx pgx.Tx, wait time.Duration) error {
	if err := lockWithin(ctx, tx, wait, `select pg_advisory_xact_lock($1)`, lateRowsLockID); err != nil {
		return fmt.Errorf("lock late rows: %w", err)
	}
	return nil
}

// lockDayClose keeps a day from being closed until the transaction ends. Take it
// before any other lock, as the job that closes days does.
func lockDayClose(ctx context.Context, tx pgx.Tx, wait time.Duration) error {
	if err := lockWithin(ctx, tx, wait, `select pg_advisory_xact_lock_shared($1)`, dayCloseLockID); err != nil {
		return fmt.Errorf("lock day close for late rows: %w", err)
	}
	return nil
}

// lockWithin takes a lock, or returns errDayClosing if another transaction holds it
// for longer than wait.
func lockWithin(ctx context.Context, tx pgx.Tx, wait time.Duration, lock string, id int64) error {
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, strconv.FormatInt(wait.Milliseconds(), 10)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, lock, id); err != nil {
		if pgCode(err) == "55P03" { // lock_not_available
			return errDayClosing
		}
		return err
	}
	_, err := tx.Exec(ctx, `set local lock_timeout to default`)
	return err
}

// A deletion covers what arrived before it ended, and everything of the visits it
// knows: the ID of an ended visit is not used again. Those are kept for 48 hours after a
// purge, and for deletedvisits.Kept after the deletion of a profile. A purge selects by
// the source and the country of the visit, so an event alone does not tell. The deletion
// of a profile leaves the events that name someone else. The visits are joined, not
// looked up for each row and deletion: after an outage there can be thousands of both.
const findDeletedSQL = `
with late as materialized (
  select * from unnest($1::int[], $2::bigint[], $3::date[], $4::timestamptz[], $5::timestamptz[], $6::bytea[], $7::bool[], $8::int[], $9::text[])
    with ordinality as late(site_id, session_id, day, at, received, profile, visit, source_id, country, n)
), purges as materialized (
  select * from data_purge_requests
  where site_id=any($1) and status<>'failed' and coalesce(completed_at,now())>=(select min(received) from late)-interval '48 hours'
), erasures as materialized (
  select * from profile_erasure_requests
  where site_id=any($1) and status<>'failed' and coalesce(completed_at,now())>=(select min(received) from late)-$12::bigint*interval '1 second'
), known as materialized (
  select late.n, 'data_purge_sessions' as visits, k.request_id, null::bytea as erased
  from data_purge_sessions k
  join late on late.session_id=k.session_id and late.at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day'
  join purges r on r.id=k.request_id and r.site_id=late.site_id
  where k.request_id=any(array(select id from purges))
  union
  select late.n, 'profile_erasure_sessions', k.request_id, r.external_hash
  from profile_erasure_sessions k
  join late on late.session_id=k.session_id and late.at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day'
  join erasures r on r.id=k.request_id and r.site_id=late.site_id
  where k.request_id=any(array(select id from erasures)) and (late.profile is null or late.profile=r.external_hash)
)
select n, visits, request_id as request, erased, true as known from known
union all
select late.n, '', 0::bigint, null, true
from late join sites on sites.id=late.site_id
where sites.erasure_started_at is not null or sites.erased_at is not null
union all
select late.n, 'data_purge_sessions', r.id, null, false
from late join purges r on r.site_id=late.site_id
where late.visit and late.received<=coalesce(r.completed_at,now()) and late.at<=r.created_at+$11::bigint*interval '1 second'
  and late.day between r.from_day and r.to_day
  and (r.country='' or r.country=late.country)
  and (r.source='' or exists (select 1 from dict d where d.kind=$10 and d.id=late.source_id and lower(d.value)=lower(r.source)))
  and (late.n,'data_purge_sessions',r.id) not in (select n,visits,request_id from known)
union all
select late.n, 'profile_erasure_sessions', r.id, r.external_hash, false
from late join erasures r on r.site_id=late.site_id and r.external_hash=late.profile
where late.received<=coalesce(r.completed_at,now())
  and (late.n,'profile_erasure_sessions',r.id) not in (select n,visits,request_id from known)`

func findDeleted(ctx context.Context, tx pgx.Tx, rows []lateRow, covered func(int)) ([]deletedRow, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	var (
		sites, sources []int32
		visits         []int64
		days           []time.Time
		at, received   []time.Time
		profiles       [][]byte
		isVisit        []bool
		countries      []string
	)
	for _, row := range rows {
		sites, sources, visits = append(sites, row.site), append(sources, row.source), append(visits, row.session)
		days, at, received = append(days, row.day), append(at, row.first), append(received, row.received)
		profiles, isVisit, countries = append(profiles, row.profile), append(isVisit, row.visit), append(countries, row.country)
	}
	query := findDeletedSQL
	if rows[0].direct {
		// A resend must not restore details on either the original or the reporting day.
		query += `
union all
select late.n, '', 0::bigint, null, true
from late join sites on sites.id=late.site_id
join day_close d on d.site_id=late.site_id and d.day in (late.day, (late.received at time zone sites.timezone)::date)
where d.detail_removed_at is not null`
	}
	found, err := tx.Query(ctx, query, sites, visits, days, at, received, profiles, isVisit, sources, countries, int16(dict.Source), int64(deletedvisits.ClockAhead/time.Second), int64(deletedvisits.Kept/time.Second))
	if err != nil {
		return nil, fmt.Errorf("compare late rows with deletions: %w", err)
	}
	var hits []deletedRow
	var index []int
	var n int
	var row deletedRow
	_, err = pgx.ForEachRow(found, []any{&n, &row.table, &row.request, &row.erased, &row.known}, func() error {
		row.lateRow = rows[n-1]
		hits, index = append(hits, row), append(index, n-1)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("compare late rows with deletions: %w", err)
	}
	// The events of these visits are stored already, see eventsFirst.
	shared, err := sharedVisits(ctx, tx, hits)
	if err != nil {
		return nil, err
	}
	var deleted []deletedRow
	for i, row := range hits {
		row.shared = shared[i]
		if row.visit && row.shared {
			continue
		}
		deleted = append(deleted, row)
		covered(index[i])
	}
	return deleted, nil
}

var requestTables = map[string]string{"data_purge_sessions": "data_purge_requests", "profile_erasure_sessions": "profile_erasure_requests"}

// sharedVisits finds those of the rows whose visit is someone else's, too: the deletion
// of a profile leaves it.
func sharedVisits(ctx context.Context, tx pgx.Tx, rows []deletedRow) (map[int]bool, error) {
	var index []int
	var sites []int32
	var visits []deletedvisits.Visit
	for i, row := range rows {
		if row.table == erasedVisits {
			index, sites, visits = append(index, i), append(sites, row.site), append(visits, row.deleted())
		}
	}
	if len(visits) == 0 {
		return nil, nil
	}
	if err := planForValues(ctx, tx); err != nil {
		return nil, err
	}
	found, err := deletedvisits.Shared(ctx, tx, sites, visits)
	if err != nil {
		return nil, err
	}
	shared := make(map[int]bool, len(found))
	for i := range found {
		shared[index[i]] = true
	}
	return shared, nil
}

// erasedVisits has the visits of deleted profiles.
const erasedVisits = "profile_erasure_sessions"

func (row deletedRow) deleted() deletedvisits.Visit {
	visit := deletedvisits.Visit{ID: row.session, Day: row.day, First: row.first, Last: row.last}
	if row.table == erasedVisits {
		visit.Erasure = row.request
	}
	return visit
}

// sharedByWaiting finds those of the visits of deleted profiles from which an event that
// names someone else is not stored yet. Only the event loop may call it.
func (w *Writer) sharedByWaiting(rows []deletedRow) map[int]bool {
	wanted := map[visitID][]int{}
	for i, row := range rows {
		if row.table == erasedVisits {
			id := visitID{row.site, row.session}
			wanted[id] = append(wanted[id], i)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	shared := map[int]bool{}
	for _, events := range [][]Event{w.late, w.eventRows.held, w.eventRows.ready, w.eventRows.rows} {
		for i := range events {
			visits := wanted[visitID{events[i].SiteID, events[i].SessionID}]
			if len(visits) == 0 {
				continue
			}
			// As before it is stored: a name that goes then does not count.
			w.suppressRestrictedIdentity(events[i : i+1])
			w.suppressTombstonedProfiles(events[i : i+1])
			if events[i].ProfileExternalID == "" {
				continue
			}
			hash := sha256.Sum256([]byte(events[i].ProfileExternalID))
			for _, visit := range visits {
				if !bytes.Equal(rows[visit].erased, hash[:]) {
					shared[visit] = true
				}
			}
		}
	}
	return shared
}

// deleteVisits adds the visits that a deletion did not know to it, so that their
// other rows are left out too, and deletes those that are stored already. Of a visit
// that is someone else's too, only the events of the deleted profile and those without
// one go. sharedBy is that of lateRows.
func deleteVisits(ctx context.Context, tx pgx.Tx, rows []deletedRow, sharedBy func([]deletedRow) map[int]bool) error {
	type visit struct {
		table            string
		request, session int64
		day              time.Time
	}
	at := map[visit]int{}
	var unknown []deletedRow
	for _, row := range rows {
		if row.known {
			continue
		}
		key := visit{row.table, row.request, row.session, row.day}
		i, ok := at[key]
		if !ok {
			at[key] = len(unknown)
			unknown = append(unknown, row)
			continue
		}
		if row.first.Before(unknown[i].first) {
			unknown[i].first = row.first
		}
		if row.last.After(unknown[i].last) {
			unknown[i].last = row.last
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	if err := planForValues(ctx, tx); err != nil {
		return err
	}
	// The workers add visits in this order, too, so that nobody waits in a circle.
	slices.SortFunc(unknown, func(a, b deletedRow) int {
		return cmp.Or(cmp.Compare(a.table, b.table), cmp.Compare(a.request, b.request), cmp.Compare(a.session, b.session), a.day.Compare(b.day))
	})
	var shared map[int]bool
	if sharedBy != nil {
		shared = sharedBy(unknown)
	}
	bySite := map[int32][]deletedvisits.Visit{}
	var order []int32
	for i, row := range unknown {
		// first_ts and last_ts can only grow, so the same visit may come again.
		if _, err := tx.Exec(ctx, `
insert into `+pgx.Identifier{row.table}.Sanitize()+` as known(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
values ($1,$2,$3,$4,$5,$6)
on conflict (request_id,session_id,local_day) do update
set first_ts=least(known.first_ts,excluded.first_ts), last_ts=greatest(known.last_ts,excluded.last_ts)`,
			row.request, row.session, row.visitor, row.day, row.first, row.last); err != nil {
			return fmt.Errorf("add a late visit to its deletion: %w", err)
		}
		// So that every server looks at the visits again and ends this one.
		if _, err := tx.Exec(ctx, `update `+requestTables[row.table]+` set updated_at=now() where id=$1 and status='done'`, row.request); err != nil {
			return fmt.Errorf("mark a deletion with a late visit: %w", err)
		}
		if _, ok := bySite[row.site]; !ok {
			order = append(order, row.site)
		}
		visit := row.deleted()
		visit.Shared = shared[i]
		bySite[row.site] = append(bySite[row.site], visit)
	}
	for _, site := range order {
		if err := deletedvisits.DeleteRows(ctx, tx, site, bySite[site]); err != nil {
			return err
		}
	}
	return nil
}

// planForValues has the later statements of tx planned for their own values. After
// five runs on a connection PostgreSQL also makes one plan for all values, and that
// locks every partition of a table until the transaction ends.
func planForValues(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan`); err != nil {
		return fmt.Errorf("plan statements for their values: %w", err)
	}
	return nil
}

// markClosedDays has the days that are closed already closed again. The caller
// holds lockDayClose.
func markClosedDays(ctx context.Context, tx pgx.Tx, days []siteDay) error {
	siteIDs := make([]int32, len(days))
	dates := make([]time.Time, len(days))
	for i, key := range days {
		siteIDs[i], dates[i] = key.site, key.day
	}
	// In one order, because events and visits mark days at the same time.
	if _, err := tx.Exec(ctx, `
insert into dirty_day(site_id, day, reason)
select distinct late.site_id, late.day, 'late_event'
from unnest($1::integer[], $2::date[]) as late(site_id, day)
where exists (
  select 1 from day_close closed
  where closed.site_id=late.site_id and closed.day=late.day and closed.status='done' and closed.detail_removed_at is null
)
order by 1, 2
on conflict (site_id, day) do nothing`, siteIDs, dates); err != nil {
		return fmt.Errorf("mark closed days dirty: %w", err)
	}
	return nil
}
