// Package feedbackcopy gives user feedback from before migration 0345 the hash of its user,
// which is the one of the event that it is about. It does so once, in the order of the IDs.
// instance_settings has app_feedback_user_copy with the last ID it looked at, stored with
// each batch, and the time of its first start; at the end the key is removed.
package feedbackcopy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/scheduler"
)

const (
	period     = 10 * time.Minute // also how soon another server takes over
	batchSize  = 500
	batchPause = 50 * time.Millisecond
	// lockWait is shorter than PostgreSQL by default waits before it looks for a
	// deadlock, so that the copy gives way and not an erasure.
	lockWait  = "500ms"
	lockRetry = 5 * time.Second
)

// MaxWait is how long after its first start expired events are kept for the copy.
const MaxWait = 7 * 24 * time.Hour

// Open reports whether the copy is not done, and when it first started. If no usable time
// is stored, or one in the future because the clock was wrong, that is now.
func Open(ctx context.Context, pool *pgxpool.Pool, now time.Time) (open bool, started time.Time, err error) {
	var stored *string
	err = pool.QueryRow(ctx, `
select settings ? 'app_feedback_user_copy', settings->'app_feedback_user_copy'->>'started'
from instance_settings where id`).Scan(&open, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, fmt.Errorf("read the position of the feedback copy: %w", err)
	}
	if !open {
		return false, time.Time{}, nil
	}
	if stored != nil {
		if started, err := time.Parse(time.RFC3339, *stored); err == nil && !started.After(now) {
			return true, started, nil
		}
	}
	if _, err := pool.Exec(ctx, `
update instance_settings set settings = jsonb_set(settings, '{app_feedback_user_copy}',
  case when jsonb_typeof(settings->'app_feedback_user_copy') = 'object' then settings->'app_feedback_user_copy' else '{"after": 0}' end
  || jsonb_build_object('started', $1::text))
where id and settings ? 'app_feedback_user_copy'
  and settings->'app_feedback_user_copy'->>'started' is not distinct from $2::text`, now.UTC().Format(time.RFC3339Nano), stored); err != nil {
		return false, time.Time{}, fmt.Errorf("store the start of the feedback copy: %w", err)
	}
	return true, now, nil
}

// Job runs the copy. When it is done, a run is one read of one row.
func Job(pool *pgxpool.Pool) scheduler.Job {
	return scheduler.Job{Name: "app-feedback-users", Every: period, RunOnStart: true, Run: func(ctx context.Context) error {
		err := run(ctx, pool, batchSize, batchPause)
		if locked(err) {
			return scheduler.Again(lockRetry, nil)
		}
		return err
	}}
}

func locked(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03" // lock_not_available
}

func run(ctx context.Context, pool *pgxpool.Pool, batch int, pause time.Duration) error {
	open, _, err := Open(ctx, pool, time.Now())
	if err != nil || !open {
		return err
	}
	for {
		more, err := Batch(ctx, pool, batch)
		if err != nil {
			return fmt.Errorf("copy the users of feedback: %w", err)
		}
		if !more {
			slog.InfoContext(ctx, "app feedback: the users of stored feedback are copied")
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// Batch does the next batch and moves the position with it. The primary key
// of the event's body finds the event, as when feedback is stored. Feedback of an erased
// person stays without a hash or is gone: the erasure clears the hash of an event
// and deletes the feedback about it in one statement, so either this one sees no hash,
// or the update finds no row, or the erasure waits for it and then deletes the row.
func Batch(ctx context.Context, pool *pgxpool.Pool, batch int) (more bool, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '`+lockWait+`'`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
with batch as materialized (
  select id, site_id, event_id, user_hash from app_feedback
  where id > (select (settings->'app_feedback_user_copy'->>'after')::bigint from instance_settings where id)
  order by id limit $1
), found as materialized (
  select r.id, (
    select e.user_hash from app_events e
    join app_event_bodies b on b.site_id = e.site_id and b.ts = e.ts and b.event_id = e.event_id
    where b.site_id = r.site_id and b.event_id = r.event_id and e.user_hash is not null limit 1) as user_hash
  from batch r where r.event_id is not null and r.user_hash is null
), copied as (
  update app_feedback f set user_hash = found.user_hash from found
  where f.id = found.id and found.user_hash is not null and f.user_hash is null
)
update instance_settings set settings = case when (select count(*) from batch) < $1 then settings - 'app_feedback_user_copy'
  else jsonb_set(settings, '{app_feedback_user_copy,after}', to_jsonb((select max(id) from batch))) end
where id returning settings ? 'app_feedback_user_copy'`, batch).Scan(&more)
	})
	return more, err
}
