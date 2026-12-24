package sites

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/querylimit"
	"supermetry/internal/rawclass"
)

// eventsLimit bounds the search in the raw events.
const eventsLimit = 200 * time.Millisecond

// LastEventAt reads the compact last-event projection. A missing projection
// row can only predate migration 0049 (or mean the site has never received an
// accepted event), so it is recovered once from the raw events that are left,
// also those from before a change of the retention. The visits come first: they
// have an index on the site. The table events has none, and pages ask again every
// few seconds while a site waits, so the search there ends after eventsLimit. The
// site then counts as Waiting too. Future accepted events
// maintain the row in the batch writer transaction. A truly empty site remains
// absent and therefore Waiting.
func LastEventAt(ctx context.Context, pool *pgxpool.Pool, siteID int32, retention db.RetentionClass) (*time.Time, error) {
	var last time.Time
	err := pool.QueryRow(ctx, `select last_event_at from site_last_event where site_id=$1`, siteID).Scan(&last)
	if err == nil {
		return &last, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read site last event: %w", err)
	}

	classes, err := rawclass.For(pool).Classes(ctx, siteID, retention)
	if err != nil {
		return nil, fmt.Errorf("recover site last event: %w", err)
	}
	var recovered *time.Time
	if err := pool.QueryRow(ctx, `select max(last) from sessions where site_id=$1 and retention_class=any($2)`, siteID, classes).Scan(&recovered); err != nil {
		return nil, fmt.Errorf("recover site last event from its visits: %w", err)
	}
	if recovered == nil {
		if recovered, err = lastRawEvent(ctx, pool, siteID, classes); err != nil {
			return nil, fmt.Errorf("recover site last event: %w", err)
		}
	}
	if recovered == nil {
		return nil, nil
	}
	if err := pool.QueryRow(ctx, `
insert into site_last_event(site_id,last_event_at) values($1,$2)
on conflict (site_id) do update set
last_event_at=greatest(site_last_event.last_event_at,excluded.last_event_at)
returning last_event_at`, siteID, *recovered).Scan(&last); err != nil {
		return nil, fmt.Errorf("store recovered site last event: %w", err)
	}
	return &last, nil
}

// lastRawEvent returns nil if there is no event, or if the search takes too long.
func lastRawEvent(ctx context.Context, pool *pgxpool.Pool, siteID int32, classes []int16) (*time.Time, error) {
	var last *time.Time
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout',$1,true)`, strconv.FormatInt(eventsLimit.Milliseconds(), 10)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select max(ts) from events where site_id=$1 and retention_class=any($2)`, siteID, classes).Scan(&last)
	})
	if ctx.Err() == nil && querylimit.IsTimeout(err) {
		return nil, nil
	}
	return last, err
}
