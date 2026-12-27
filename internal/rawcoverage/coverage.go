// Package rawcoverage checks whether a rollup can still be replaced from raw data.
package rawcoverage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const lockKey = "hashtext('supermetry:raw:' || current_schema() || ':' || $1::text)"

// Expire records the first safe instant before DETACH CONCURRENTLY. Startup and
// late writers can recreate a partition with the same name but without its data.
// Commit this with the retention mark: even an interrupted detach can hide rows.
func Expire(ctx context.Context, tx pgx.Tx, table string, to time.Time) error {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock("+lockKey+")", table); err != nil {
		return err
	}
	var end int64
	err := tx.QueryRow(ctx, `
update instance_settings set settings = jsonb_set(settings, array[$1::text],
    to_jsonb(greatest((settings->>$1)::bigint, $2::bigint))), updated_at = now()
where id returning (settings->>$1)::bigint`, "raw_expired_"+table, to.Unix()).Scan(&end)
	if err != nil {
		return fmt.Errorf("record %s expiry: %w", table, err)
	}
	if end < to.Unix() {
		return fmt.Errorf("expiry of %s did not advance", table)
	}
	return nil
}

// Start holds off expiry until the replacement commits. Read the boundary in
// a separate statement so its snapshot includes a concurrent expiry we waited for.
func Start(ctx context.Context, tx pgx.Tx, table string) (time.Time, error) {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock_shared("+lockKey+")", table); err != nil {
		return time.Time{}, err
	}
	var start *int64
	if err := tx.QueryRow(ctx, `select (settings->>$1::text)::bigint from instance_settings where id`, "raw_expired_"+table).Scan(&start); err != nil {
		return time.Time{}, err
	}
	if start == nil {
		return time.Time{}, nil
	}
	return time.Unix(*start, 0).UTC(), nil
}

// Complete reports whether raw rows from this instant on are all still there.
func Complete(ctx context.Context, tx pgx.Tx, table string, from time.Time) (bool, error) {
	start, err := Start(ctx, tx, table)
	return err == nil && !from.Before(start), err
}
