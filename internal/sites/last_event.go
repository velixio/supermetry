package sites

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/rawclass"
)

// LastEventAt reads the compact last-event projection. A missing projection
// row can only predate migration 0049 (or mean the site has never received an
// accepted event), so it is recovered once from the raw events that are left,
// also those from before a change of the retention. Future accepted events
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
	err = pool.QueryRow(ctx, `select max(ts) from events where site_id=$1 and retention_class=any($2)`, siteID, classes).Scan(&recovered)
	if err != nil {
		return nil, fmt.Errorf("recover site last event: %w", err)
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
