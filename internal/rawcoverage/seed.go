package rawcoverage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Seed recovers expiry boundaries left unrecorded by earlier versions.
func Seed(ctx context.Context, pool *pgxpool.Pool) error {
	var errs []error
	for _, t := range []struct {
		raw, totals, column string
		span                time.Duration // how long before the first raw rows a total can begin that has them
	}{
		{"spans", "span_hourly", "local_hour", time.Hour},
		{"metric_points", "metric_hourly", "hour", time.Hour},
		{"events", "app_active_day", "day", 0}, // expired days can still get higher numbers
		{"app_events", "app_issue_daily", "day", 25 * time.Hour},
		{"app_events", "app_release_daily", "day", 25 * time.Hour}, // an app without issues
		{"app_sessions", "app_session_daily", "day", 25 * time.Hour},
	} {
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// Skip even the partition probes for unused products.
			var saved bool
			if err := tx.QueryRow(ctx, "select exists(select from "+t.totals+")").Scan(&saved); err != nil || !saved {
				return err
			}
			bound, err := oldestRaw(ctx, tx, t.raw)
			if err != nil {
				return err
			}
			if bound.IsZero() && t.raw == "app_sessions" {
				// Session totals can come from summaries in app_events alone.
				return nil
			}
			if bound.IsZero() {
				var newest *time.Time
				if err := tx.QueryRow(ctx, "select max("+t.column+") from "+t.totals).Scan(&newest); err != nil || newest == nil {
					return err
				}
				bound = newest.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
				// The totals of the last days still change.
				if last := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2); bound.After(last) {
					bound = last
				}
			} else {
				// A local date or wall hour can precede the first UTC partition.
				var older bool
				q := "select exists(select from " + t.totals + " where " + t.column + " < $1)"
				if err := tx.QueryRow(ctx, q, bound.AddDate(0, 0, -1)).Scan(&older); err != nil || !older {
					return err
				}
				// A total of local time can begin before the partition and still have
				// all its raw rows: after a quiet time nothing older has expired.
				bound = bound.Add(-t.span)
			}
			return Expire(ctx, tx, t.raw, bound)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("seed %s: %w", t.raw, err))
		}
	}
	return errors.Join(errs...)
}

func oldestRaw(ctx context.Context, tx pgx.Tx, table string) (time.Time, error) {
	// Events have one range-partitioned parent per retention class.
	rows, err := tx.Query(ctx, `
select format('%I.%I', n.nspname, c.relname),
       split_part(pg_get_expr(c.relpartbound, c.oid), '''', 2)::timestamptz
from pg_inherits i
join pg_class c on c.oid = i.inhrelid
join pg_namespace n on n.oid = c.relnamespace
where not i.inhdetachpending and i.inhparent in (
    select $1::text::regclass::oid where $1 <> 'events'
    union all
    select inhrelid from pg_inherits
    where $1 = 'events' and inhparent = $1::text::regclass and not inhdetachpending
)
order by 2`, table)
	if err != nil {
		return time.Time{}, err
	}
	type partition struct {
		Name string
		From time.Time
	}
	parts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[partition])
	if err != nil {
		return time.Time{}, err
	}
	for _, p := range parts {
		var found bool
		if err := tx.QueryRow(ctx, "select exists(select from only "+p.Name+")").Scan(&found); err != nil {
			return time.Time{}, err
		}
		if found {
			return p.From.UTC(), nil
		}
	}
	return time.Time{}, nil
}
