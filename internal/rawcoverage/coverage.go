// Package rawcoverage checks whether a rollup can still be replaced from raw data.
package rawcoverage

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/db"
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

// Complete also checks every partition touched by [from,to), including gaps
// left by retention before the first recorded expiry.
func Complete(ctx context.Context, tx pgx.Tx, table string, from, to time.Time) (bool, error) {
	start, err := Start(ctx, tx, table)
	if err != nil || from.Before(start) {
		return false, err
	}
	parents, children := partitions(table, from, to)
	var ok bool
	err = tx.QueryRow(ctx, `
select not exists (
  select from unnest($1::text[], $2::text[]) p(parent, child)
  where not exists (select from pg_inherits i
    where i.inhparent = to_regclass(p.parent) and i.inhrelid = to_regclass(p.child)
      and not i.inhdetachpending)
)`, parents, children).Scan(&ok)
	return ok, err
}

func partitions(table string, from, to time.Time) (parents, children []string) {
	for d := from.UTC().Truncate(24 * time.Hour); d.Before(to); {
		switch table {
		case "events":
			for _, class := range db.RetentionClasses() {
				parents = append(parents, db.RawParentName(table, class))
				children = append(children, db.RawPartitionName(table, class, d))
			}
			d = d.AddDate(0, 0, 1)
		case "app_events", "app_sessions":
			parents = append(parents, table)
			children = append(children, table+"_"+d.Format("200601"))
			d = time.Date(d.Year(), d.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		default:
			parents = append(parents, table)
			children = append(children, table+"_"+d.Format("20060102"))
			d = d.AddDate(0, 0, 1)
		}
	}
	return parents, children
}
