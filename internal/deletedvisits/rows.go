package deletedvisits

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
)

// Visit is one visit of a deletion.
type Visit struct {
	ID          int64
	Day         time.Time // the local day of its start
	First, Last time.Time
	Erasure     int64 // the request, if it is the deletion of a profile
	Shared      bool  // an event that names someone else is still to be stored
}

// Shared finds those of the visits of deleted profiles in which stored events name
// another profile, or the closed visit does: its events may have expired. Such a visit
// stays, as that person's. A profile that another entry of the same visit deletes does
// not count. It is one query for all, because events have no index on the visit. sites
// has the site of each visit.
func Shared(ctx context.Context, tx pgx.Tx, sites []int32, visits []Visit) (map[int]bool, error) {
	var (
		index, siteIDs []int32
		ids, requests  []int64
		first, last    []time.Time
		from, to       time.Time
	)
	for i, visit := range visits {
		if visit.Erasure == 0 {
			continue
		}
		start, end := visit.First.AddDate(0, 0, -1), visit.Last.AddDate(0, 0, 1)
		if len(index) == 0 || start.Before(from) {
			from = start
		}
		if len(index) == 0 || end.After(to) {
			to = end
		}
		index, siteIDs = append(index, int32(i)), append(siteIDs, sites[i])
		ids, requests = append(ids, visit.ID), append(requests, visit.Erasure)
		first, last = append(first, start), append(last, end)
	}
	if len(index) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		with visit as materialized (
			select v.*, array_agg(r.profile_id) over (partition by v.site_id, v.id) as deleted
			from unnest($1::int[], $2::int[], $3::bigint[], $4::bigint[], $5::timestamptz[], $6::timestamptz[]) as v(i, site_id, id, request, first, last)
			join profile_erasure_requests r on r.id=v.request
		)
		select visit.i
		from visit join events e on e.site_id=visit.site_id and e.session_id=visit.id and e.ts between visit.first and visit.last and e.profile_id<>all(visit.deleted)
		where e.site_id=any($2) and e.ts between $7 and $8
		union
		select visit.i
		from visit join sessions_closed s on s.site_id=visit.site_id and s.session_id=visit.id and s.day between visit.first::date and visit.last::date and s.profile_id<>all(visit.deleted)
		where s.site_id=any($2) and s.session_id=any($3) and s.day between $7::timestamptz::date and $8::timestamptz::date`, index, siteIDs, ids, requests, first, last, from, to)
	if err != nil {
		return nil, fmt.Errorf("look for someone else in deleted visits: %w", err)
	}
	shared := map[int]bool{}
	var i int
	if _, err := pgx.ForEachRow(rows, []any{&i}, func() error {
		shared[i] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("look for someone else in deleted visits: %w", err)
	}
	return shared, nil
}

// DeleteRows deletes what is stored of the visits, and has their days closed
// again. Of a visit that is someone else's, too, only the events of the deleted
// profile and those without one go. The caller holds the lock of the job that closes
// days.
//
// Events that still wait in the memory of another server are not known here. If someone
// else is named only in those, the row of the visit goes too: that is accepted, because
// it deletes too much and never too little.
func DeleteRows(ctx context.Context, tx pgx.Tx, siteID int32, visits []Visit) error {
	if len(visits) == 0 {
		return nil
	}
	shared, err := Shared(ctx, tx, slices.Repeat([]int32{siteID}, len(visits)), visits)
	if err != nil {
		return err
	}
	var ids, sharedIDs, requests []int64
	var ownDays []time.Time // of the visits in ids
	days := make([]time.Time, len(visits))
	first, last := visits[0].First, visits[0].Last
	for i, visit := range visits {
		days[i] = visit.Day
		if shared[i] || visit.Shared {
			sharedIDs, requests = append(sharedIDs, visit.ID), append(requests, visit.Erasure)
		} else {
			ids, ownDays = append(ids, visit.ID), append(ownDays, visit.Day)
		}
		if visit.First.Before(first) {
			first = visit.First
		}
		if visit.Last.After(last) {
			last = visit.Last
		}
	}
	first, last = first.AddDate(0, 0, -1), last.AddDate(0, 0, 1)
	if len(sharedIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			delete from events e using unnest($2::bigint[], $3::bigint[]) as visit(id, request)
			join profile_erasure_requests r on r.id=visit.request
			where e.site_id=$1 and e.session_id=visit.id and e.ts between $4 and $5
			and (e.profile_id is null or e.profile_id=r.profile_id)`, siteID, sharedIDs, requests, first, last); err != nil {
			return fmt.Errorf("delete the stored events of shared visits: %w", err)
		}
	}
	for _, sql := range []string{
		`delete from events where site_id=$1 and session_id=any($2) and ts between $3 and $4`,
		`delete from sessions where site_id=$1 and session_id=any($2) and start between $3 and $4`,
	} {
		if _, err := tx.Exec(ctx, sql, siteID, ids, first, last); err != nil {
			return fmt.Errorf("delete the stored rows of deleted visits: %w", err)
		}
	}
	// A day without other raw events keeps its closed rows when it is closed again, so the
	// visitors of the deleted ones have to be counted by their other visits.
	rows, err := tx.Query(ctx, `delete from sessions_closed t using unnest($2::bigint[], $3::date[]) as visit(id, day)
		where t.site_id=$1 and t.session_id=visit.id and t.day between visit.day-1 and visit.day+1
		returning t.day, t.visitor_id`, siteID, ids, ownDays)
	if err != nil {
		return fmt.Errorf("delete the closed rows of deleted visits: %w", err)
	}
	var closedDays []time.Time
	var visitors []int64
	var day time.Time
	var visitor int64
	if _, err := pgx.ForEachRow(rows, []any{&day, &visitor}, func() error {
		closedDays, visitors = append(closedDays, day), append(visitors, visitor)
		return nil
	}); err != nil {
		return fmt.Errorf("delete the closed rows of deleted visits: %w", err)
	}
	if err := closer.RepairVisitors(ctx, tx, siteID, closedDays, visitors); err != nil {
		return fmt.Errorf("count the visitors of deleted visits: %w", err)
	}
	for _, table := range []string{"verified_page_sessions", "custom_closed"} {
		if _, err := tx.Exec(ctx, `delete from `+table+` t using unnest($2::bigint[], $3::date[]) as visit(id, day)
			where t.site_id=$1 and t.session_id=visit.id and t.day between visit.day-1 and visit.day+1`, siteID, ids, ownDays); err != nil {
			return fmt.Errorf("delete the closed rows of deleted visits: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into dirty_day(site_id, day, reason)
		select closed.site_id, closed.day, 'late_event' from day_close closed
		where closed.site_id=$1 and closed.status='done' and closed.detail_removed_at is null and exists (
			select 1 from unnest($2::date[]) as visit(day) where closed.day between visit.day-1 and visit.day+1)
		order by 1, 2
		on conflict (site_id, day) do nothing`, siteID, days); err != nil {
		return fmt.Errorf("mark the closed days of deleted visits: %w", err)
	}
	return nil
}

// MaxExtraPasses limits the passes that a deletion makes because the one before
// found visits that may still be active. The clock of a visitor can be wrong, so
// that new visits seem to be from before the request for hours. Each server counts
// for itself, see ExtraPasses, so with several servers or restarts there can be more.
const MaxExtraPasses = 3

// ExtraPasses counts them, by request. They are not stored: a restart, or another
// server that goes on with the deletion, counts from the start.
type ExtraPasses map[int64]int

// Another reports whether one more pass may follow.
func (p ExtraPasses) Another(requestID int64) bool {
	if p[requestID] >= MaxExtraPasses {
		delete(p, requestID)
		return false
	}
	p[requestID]++
	return true
}
