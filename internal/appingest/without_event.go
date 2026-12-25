package appingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/db"
	"supermetry/internal/querylimit"
	"supermetry/internal/sites"
)

// The details of an event are stored beside it, and sometimes stay without it: the database
// refuses the event, or the server stops before it is stored. Details without an event are
// of no use, so a job deletes them.

const (
	// detailsAge leaves time for an event that waits for the database or for debug symbols,
	// also on another server.
	detailsAge = 48 * time.Hour
	// oldestReport is how long after its time an event can arrive at most.
	oldestReport = sites.MaxReportAgeDaysLimit * 24 * time.Hour
)

// Tests shorten the steps.
var (
	detailsStep  = 5000
	detailsPause = 100 * time.Millisecond
	detailsLimit = 10 * time.Second // of one statement
)

// eventsOfPartSQL gives the events at the times of the keys in part. Many events can have
// the same time, and app_events has no index with the event ID, so the events of a time are
// read once and not for each key. "offset 0" makes PostgreSQL look the times up one by one.
const eventsOfPartSQL = `times as materialized (
  select distinct site_id,ts from part
), present as (
  select t.site_id,e.event_id,t.ts from times t cross join lateral (
    select event_id from app_events where site_id=t.site_id and ts=t.ts offset 0) e
), alone as materialized (
  select site_id,event_id,ts from part except select site_id,event_id,ts from present
)`

// findBodiesSQL looks at the next bodies of a month in the order of their key and returns
// how many those are, the last key and the keys without an event. The key is read from its
// index alone.
const findBodiesSQL = `
with part as materialized (
  select site_id,event_id,ts from app_event_bodies
  where ts>=$1 and ts<$2 and (site_id,event_id,ts)>($3::int,$4::text,$5::timestamptz)
  order by site_id,event_id,ts limit $6
), ` + eventsOfPartSQL + `
select (select count(*) from part),last.site_id,last.event_id,last.ts,
  array(select site_id from alone order by site_id,event_id,ts),
  array(select event_id from alone order by site_id,event_id,ts),
  array(select ts from alone order by site_id,event_id,ts)
from (select * from part order by site_id desc,event_id desc,ts desc limit 1) last`

// passBodiesSQL finds the last key of the bodies that are left out.
const passBodiesSQL = `
select site_id,event_id,ts from app_event_bodies
where ts>=$1 and ts<$2 and (site_id,event_id,ts)>($3::int,$4::text,$5::timestamptz)
order by site_id,event_id,ts offset $6::int-1 limit 1`

// deleteBodiesSQL deletes bodies and their attachments, if they arrived before $4 and the
// event is still missing. One without a time of arrival, from before the migration or from
// an older server, arrived at most $5 seconds after its own time.
const deleteBodiesSQL = `
with part as materialized (
  select * from unnest($1::int[],$2::text[],$3::timestamptz[]) as k(site_id,event_id,ts)
), ` + eventsOfPartSQL + `, gone as (
  delete from app_event_bodies b using alone k
  where b.site_id=k.site_id and b.event_id=k.event_id and b.ts=k.ts
    and coalesce(b.received_at,b.ts+$5::bigint*interval '1 second')<$4
  returning b.site_id,b.event_id,b.ts
), files as (
  delete from app_event_attachments a using gone g where a.site_id=g.site_id and a.event_id=g.event_id and a.ts=g.ts
)
select count(*) from gone`

// noteOldest records when the oldest event arrived that the writer holds. It knows only the
// events of this server. detailsAge is there for those that wait on another one.
func (w *Writer) noteOldest(batch []Queued) {
	var oldest time.Time
	note := func(events []Queued) {
		for _, q := range events {
			if oldest.IsZero() || q.ReceivedAt.Before(oldest) {
				oldest = q.ReceivedAt
			}
		}
	}
	note(batch)
	for _, events := range w.waiting.bySite {
		note(events)
	}
	w.oldest.Store(&oldest)
}

// DeleteDetailsWithoutEvent deletes the bodies and attachments that have no event two days
// after their arrival. It goes through the months in small steps, each a statement of its
// own. While this server holds an event that is as old, it does nothing. A step that takes
// too long is made smaller and then left out, so that it does not hold up the others.
func (w *Writer) DeleteDetailsWithoutEvent(ctx context.Context, now time.Time) error {
	before := now.Add(-detailsAge)
	if oldest := w.oldest.Load(); oldest != nil && !oldest.IsZero() && oldest.Before(before) {
		slog.InfoContext(ctx, "details without an app event are not deleted now, because old events still wait")
		return nil
	}
	months, err := db.ListMonthlyPartitions(ctx, w.pool, "app_event_bodies")
	if err != nil {
		return fmt.Errorf("list the months of event details: %w", err)
	}
	deleted, skipped := 0, 0
	defer func() {
		if deleted > 0 {
			slog.InfoContext(ctx, "details without an app event deleted", "events", deleted)
		}
		if skipped > 0 {
			slog.WarnContext(ctx, "looking for details without an app event took too long, some are left for the next run", "bodies", skipped)
		}
	}()
	for _, month := range months {
		// An event is at most a little newer than its arrival.
		until := before.Add(24 * time.Hour)
		if month.To.Before(until) {
			until = month.To
		}
		n, left, err := w.deleteDetailsOf(ctx, month.From, until, before)
		deleted, skipped = deleted+n, skipped+left
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) deleteDetailsOf(ctx context.Context, from, until, before time.Time) (deleted, skipped int, err error) {
	if !from.Before(until) {
		return 0, 0, nil
	}
	var site int32
	var id string
	at := from
	step, smallest := detailsStep, max(detailsStep/4, 1)
	slow := false // the smallest step was too slow the last time
	for {
		found := 0
		var siteIDs []int32
		var ids []string
		var times []time.Time
		err := w.detailsStatement(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, findBodiesSQL, from, until, site, id, at, step).Scan(&found, &site, &id, &at, &siteIDs, &ids, &times)
		})
		if tooLong(ctx, err) && step > smallest {
			step = max(step/2, smallest)
			continue
		}
		last := found < step
		if tooLong(ctx, err) {
			pass := step
			if slow { // it is not about a few bodies
				pass = detailsStep
			}
			skipped, slow, last = skipped+pass, true, false
			err = w.detailsStatement(ctx, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, passBodiesSQL, from, until, site, id, at, pass).Scan(&site, &id, &at)
			})
		} else {
			step, slow = min(step*2, detailsStep), false
		}
		if errors.Is(err, pgx.ErrNoRows) { // no more bodies
			return deleted, skipped, nil
		}
		if err != nil {
			return deleted, skipped, fmt.Errorf("find details without an event: %w", err)
		}
		if len(ids) > 0 {
			var n int
			err := w.detailsStatement(ctx, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, deleteBodiesSQL, siteIDs, ids, times, before, int64(oldestReport/time.Second)).Scan(&n)
			})
			if tooLong(ctx, err) {
				skipped += len(ids)
			} else if err != nil {
				return deleted, skipped, fmt.Errorf("delete details without an event: %w", err)
			}
			deleted += n
		}
		if last {
			return deleted, skipped, nil
		}
		select {
		case <-ctx.Done():
			return deleted, skipped, ctx.Err()
		case <-time.After(detailsPause):
		}
	}
}

func tooLong(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && querylimit.IsTimeout(err)
}

// detailsStatement runs one statement with a time limit. It must read along the indexes:
// without statistics PostgreSQL would read a whole month for each key, or sort one to find
// the next keys.
func (w *Writer) detailsStatement(ctx context.Context, run func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		if err := querylimit.SetTimeout(ctx, tx, detailsLimit); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "set local enable_seqscan = off; set local enable_bitmapscan = off"); err != nil {
			return err
		}
		return run(tx)
	})
}
