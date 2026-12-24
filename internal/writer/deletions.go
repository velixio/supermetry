package writer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
	source           int32 // of a visit
	country          string
}

// deletedRow is a row that a deletion covers.
type deletedRow struct {
	lateRow
	table   string // of the visits of the deletion; "" for a whole site
	request int64
	known   bool // the deletion knows the visit already
}

// storeUndeleted stores rows with write in one transaction, without those that a
// deletion covers: a data purge, the erasure of a profile or that of a site. The
// check comes last, because write can wait for a lock. Transactions with late rows
// run one after the other.
func storeUndeleted[T any](ctx context.Context, pool *pgxpool.Pool, rows []T, late func(*T) (lateRow, bool), write func(pgx.Tx, []T) error) error {
	var deleted []deletedRow
	alone := false
	for i := range rows {
		if _, ok := late(&rows[i]); ok {
			alone = true
			break
		}
	}
	for {
		covered := map[int]bool{}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// Before any other lock: a transaction that waits here must not hold one
			// that the transaction in front of it, or the job that closes days, needs.
			if alone {
				if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, lateRowsLockID); err != nil {
					return fmt.Errorf("lock late rows: %w", err)
				}
			}
			if len(deleted) > 0 {
				if err := lockDayClose(ctx, tx); err != nil {
					return err
				}
			}
			if len(rows) > 0 {
				if err := write(tx, rows); err != nil {
					return err
				}
			}
			if err := deleteVisits(ctx, tx, deleted); err != nil {
				return err
			}
			var old []lateRow
			var index []int
			for i := range rows {
				if row, ok := late(&rows[i]); ok {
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
			deleted = append(deleted, found...)
			return errDeleted
		})
		if errors.Is(err, errTurnLate) {
			alone = true
			continue
		}
		if !errors.Is(err, errDeleted) {
			if err == nil && len(deleted) > 0 {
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

// lockDayClose keeps a day from being closed until the transaction ends. Take it
// before any other lock, as the job that closes days does.
func lockDayClose(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1)`, dayCloseLockID); err != nil {
		return fmt.Errorf("lock day close for late rows: %w", err)
	}
	return nil
}

// A deletion covers what arrived before it ended. The visits it knows count with
// all their events. A purge selects by the source and the country of the visit, so
// an event alone does not tell.
const findDeletedSQL = `
with purges as materialized (
  select * from data_purge_requests
  where site_id=any($1) and status<>'failed' and coalesce(completed_at,now())>=(select min(received) from unnest($5::timestamptz[]) received)
), erasures as materialized (
  select * from profile_erasure_requests
  where site_id=any($1) and status<>'failed' and coalesce(completed_at,now())>=(select min(received) from unnest($5::timestamptz[]) received)
)
select late.n, hit.visits, hit.request, hit.known
from unnest($1::int[], $2::bigint[], $3::date[], $4::timestamptz[], $5::timestamptz[], $6::bytea[], $7::bool[], $8::int[], $9::text[])
  with ordinality as late(site_id, session_id, day, at, received, profile, visit, source_id, country, n)
cross join lateral (
  select '' as visits, 0::bigint as request, true as known
  from sites where id=late.site_id and (erasure_started_at is not null or erased_at is not null)
  union all
  select 'data_purge_sessions', r.id, visit.known
  from purges r
  cross join lateral (select exists (
    select 1 from data_purge_sessions k where k.request_id=r.id and k.session_id=late.session_id
      and late.at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day') as known) visit
  where r.site_id=late.site_id and late.received<=coalesce(r.completed_at,now())
    and (visit.known or late.visit and late.day between r.from_day and r.to_day
      and (r.country='' or r.country=late.country)
      and (r.source='' or exists (select 1 from dict d where d.kind=$10 and d.id=late.source_id and lower(d.value)=lower(r.source))))
  union all
  select 'profile_erasure_sessions', r.id, visit.known
  from erasures r
  cross join lateral (select exists (
    select 1 from profile_erasure_sessions k where k.request_id=r.id and k.session_id=late.session_id
      and late.at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day') as known) visit
  where r.site_id=late.site_id and late.received<=coalesce(r.completed_at,now())
    and (visit.known or r.external_hash=late.profile)
) hit`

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
	found, err := tx.Query(ctx, findDeletedSQL, sites, visits, days, at, received, profiles, isVisit, sources, countries, int16(dict.Source))
	if err != nil {
		return nil, fmt.Errorf("compare late rows with deletions: %w", err)
	}
	var deleted []deletedRow
	var n int
	var row deletedRow
	_, err = pgx.ForEachRow(found, []any{&n, &row.table, &row.request, &row.known}, func() error {
		row.lateRow = rows[n-1]
		deleted = append(deleted, row)
		covered(n - 1)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("compare late rows with deletions: %w", err)
	}
	return deleted, nil
}

// deleteVisits adds the visits that a deletion did not know to it, so that their
// other rows are left out too, and deletes those that are stored already.
func deleteVisits(ctx context.Context, tx pgx.Tx, rows []deletedRow) error {
	type visit struct {
		table            string
		request, session int64
		day              time.Time
	}
	unknown := map[visit]deletedRow{}
	for _, row := range rows {
		if row.known {
			continue
		}
		key := visit{row.table, row.request, row.session, row.day}
		if other, ok := unknown[key]; ok {
			if other.first.Before(row.first) {
				row.first = other.first
			}
			if other.last.After(row.last) {
				row.last = other.last
			}
		}
		unknown[key] = row
	}
	if len(unknown) == 0 {
		return nil
	}
	if err := planForValues(ctx, tx); err != nil {
		return err
	}
	for _, row := range unknown {
		// first_ts and last_ts can only grow, so the same visit may come again.
		if _, err := tx.Exec(ctx, `
insert into `+pgx.Identifier{row.table}.Sanitize()+` as known(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
values ($1,$2,$3,$4,$5,$6)
on conflict (request_id,session_id,local_day) do update
set first_ts=least(known.first_ts,excluded.first_ts), last_ts=greatest(known.last_ts,excluded.last_ts)`,
			row.request, row.session, row.visitor, row.day, row.first, row.last); err != nil {
			return fmt.Errorf("add a late visit to its deletion: %w", err)
		}
		from, to := row.first.AddDate(0, 0, -1), row.last.AddDate(0, 0, 1)
		for _, sql := range []string{
			`delete from events where site_id=$1 and session_id=$2 and ts between $3 and $4`,
			`delete from sessions where site_id=$1 and session_id=$2 and start between $3 and $4`,
		} {
			if _, err := tx.Exec(ctx, sql, row.site, row.session, from, to); err != nil {
				return fmt.Errorf("delete the stored rows of a late visit: %w", err)
			}
		}
		// A day without other raw events keeps its closed rows when it is closed again.
		for _, table := range []string{"sessions_closed", "verified_page_sessions", "custom_closed"} {
			if _, err := tx.Exec(ctx, `delete from `+table+` where site_id=$1 and session_id=$2 and day between $3::date-1 and $3::date+1`,
				row.site, row.session, row.day); err != nil {
				return fmt.Errorf("delete the closed rows of a late visit: %w", err)
			}
		}
		if err := markClosedDays(ctx, tx, []siteDay{{row.site, row.day.AddDate(0, 0, -1)}, {row.site, row.day}, {row.site, row.day.AddDate(0, 0, 1)}}); err != nil {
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
  where closed.site_id=late.site_id and closed.day=late.day and closed.status='done'
)
order by 1, 2
on conflict (site_id, day) do nothing`, siteIDs, dates); err != nil {
		return fmt.Errorf("mark closed days dirty: %w", err)
	}
	return nil
}
