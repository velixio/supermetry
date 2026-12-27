package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/rawcoverage"
)

// A detached table no longer has a catalog bound. Only accept the exact
// day or month that Supermetry would have created under this name.
func removalRange(name string) (table, column string, p db.Partition, ok bool) {
	table = partitionParent(name)
	if table == "" {
		return
	}
	suffix := name[len(table)+1:]
	column = "ts"
	daily := false
	switch table {
	case "logs", "metric_points":
		daily = true
	case "spans":
		daily, column = true, "start_ts"
	case "app_events", "app_event_bodies", "app_event_attachments", "app_checkins":
	case "app_sessions":
		column = "started"
	case "heatmap_cells":
		column = "day"
	case "metric_hourly":
		column = "hour"
	case "replay_sessions":
		column = "started_at"
	default:
		for _, class := range db.RetentionClasses() {
			if class == db.RetForever {
				continue
			}
			if table == db.RawParentName("events", class) {
				table, p.Class = "events", class
				break
			}
			if table == db.RawParentName("sessions", class) {
				table, column, p.Class = "sessions", "start", class
				break
			}
		}
		if p.Class == db.RetForever {
			return
		}
		daily = true
	}
	layout := "200601"
	if daily {
		layout = "20060102"
	}
	from, err := time.Parse(layout, suffix)
	if err != nil {
		return
	}
	p.Name, p.From, p.To = name, from, from.AddDate(0, 1, 0)
	if daily {
		p.To = from.AddDate(0, 0, 1)
	}
	return table, column, p, true
}

type relation struct {
	schema                   string
	namespace, parent, child uint32
}

// Binding the comment to the OIDs also rejects a copy made with LIKE INCLUDING COMMENTS.
func (r relation) mark(p db.Partition) string {
	return fmt.Sprintf("supermetry:retention:v1 %d %s %d %d %s %s", r.namespace, partitionParent(p.Name), r.parent, r.child, p.From.Format(time.DateOnly), p.To.Format(time.DateOnly))
}

var warnedDetached sync.Map

func warnDetached(ctx context.Context, r relation, name string) {
	if _, seen := warnedDetached.LoadOrStore(r, true); !seen {
		slog.WarnContext(ctx, "keeping detached table without a valid retention mark", "schema", r.schema, "table", name)
	}
}

func detachedPartitions(ctx context.Context, pool *pgxpool.Pool) (map[string][]db.Partition, error) {
	rows, err := pool.Query(ctx, `
		select n.nspname, n.oid, parent.oid, c.oid, c.relname, coalesce(obj_description(c.oid,'pg_class'),'')
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		join pg_class parent on parent.relnamespace=n.oid and parent.relkind='p'
			and parent.relname=regexp_replace(c.relname, '_[0-9]+$', '')
		where n.nspname=current_schema() and c.relkind='r' and not c.relispartition
			and c.relname ~ '_[0-9]{6}([0-9]{2})?$'
			and not exists (select from pg_inherits where inhrelid=c.oid)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]db.Partition)
	for rows.Next() {
		var r relation
		var name, comment string
		if err := rows.Scan(&r.schema, &r.namespace, &r.parent, &r.child, &name, &comment); err != nil {
			return nil, err
		}
		table, _, p, ok := removalRange(name)
		if !ok {
			continue
		}
		if comment != r.mark(p) {
			warnDetached(ctx, r, name)
			continue
		}
		out[table] = append(out[table], p)
	}
	return out, rows.Err()
}

// DETACH CONCURRENTLY must run outside a transaction. Hold the same session
// lock across marking, detaching and dropping, including on a second server.
func removePartitions(ctx context.Context, pool *pgxpool.Pool, expired []db.Partition, pending map[string][]db.Partition) (dropped []string, err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	var schema string
	var locked bool
	if err := conn.QueryRow(ctx, `select current_schema(), pg_try_advisory_lock(hashtext('supermetry:retention:' || current_schema()))`).Scan(&schema, &locked); err != nil {
		_ = conn.Conn().Close(ctx)
		return nil, err
	}
	if !locked {
		return nil, nil
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var unlocked bool
		if e := conn.QueryRow(cleanup, `select pg_advisory_unlock(hashtext('supermetry:retention:' || current_schema()))`).Scan(&unlocked); e != nil || !unlocked {
			err = errors.Join(err, fmt.Errorf("release partition retention lock: %v", e), conn.Conn().Close(cleanup))
		}
	}()
	first, err := unfinished(ctx, conn, schema, expired)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(expired, func(a, b db.Partition) int {
		if first[a.Name] == first[b.Name] {
			return 0
		}
		if first[a.Name] {
			return -1
		}
		return 1
	})
	for _, p := range expired {
		table, column, want, ok := removalRange(p.Name)
		if !ok || !matchesPartition(p, want) {
			continue
		}
		retry := slices.ContainsFunc(pending[table], func(old db.Partition) bool { return old.Name == p.Name })
		gone, e := removePartition(ctx, conn, schema, want, table, column, retry)
		if e != nil {
			var pgErr *pgconn.PgError
			if errors.As(e, &pgErr) && pgErr.Code == "42P01" {
				continue
			}
			return dropped, fmt.Errorf("remove expired partition %s: %w", p.Name, e)
		}
		if gone {
			dropped = append(dropped, p.Name)
		}
	}
	return dropped, nil
}

func matchesPartition(p, want db.Partition) bool {
	parent := partitionParent(p.Name)
	if p.Class != want.Class || p.Parent != "" && p.Parent != parent {
		return false
	}
	// Replay bounds are checked in the database time zone before detaching.
	return parent == "replay_sessions" || p.From.Equal(want.From) && p.To.Equal(want.To)
}

func removePartition(ctx context.Context, conn *pgxpool.Conn, schema string, p db.Partition, table, column string, retry bool) (bool, error) {
	parent := partitionParent(p.Name)
	childSQL := pgx.Identifier{schema, p.Name}.Sanitize()
	parentSQL := pgx.Identifier{schema, parent}.Sanitize()
	if !retry {
		detached, err := detachExpired(ctx, conn, table, parentSQL, childSQL, p)
		if err != nil || !detached {
			return false, err
		}
	}

	dropped := false
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "LOCK TABLE ONLY "+childSQL+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return err
		}
		var r relation
		var comment string
		err := tx.QueryRow(ctx, `
			select c.relnamespace,parent.oid,c.oid,coalesce(obj_description(c.oid,'pg_class'),'')
			from pg_class c join pg_class parent on parent.relnamespace=c.relnamespace
			where c.oid=to_regclass($1) and parent.oid=to_regclass($2) and parent.relkind='p'
			and c.relkind='r' and not c.relispartition and c.relpartbound is null
			and not exists(select from pg_inherits where inhrelid=c.oid or inhparent=c.oid)`, childSQL, parentSQL).Scan(&r.namespace, &r.parent, &r.child, &comment)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if comment != r.mark(p) {
			return nil
		}
		// Even on the first attempt the constraint can disappear before the lock.
		// Let PostgreSQL exclude the table when valid checks prove the bounds.
		if retry || p.Class != db.RetForever || parent == "replay_sessions" {
			if _, err := tx.Exec(ctx, "set local row_security = off; set local constraint_exclusion = on; set local plan_cache_mode = force_custom_plan"); err != nil {
				return err
			}
			query := "select not exists(select from " + childSQL
			var args []any
			if parent != "replay_sessions" {
				key := pgx.Identifier{column}.Sanitize()
				query += fmt.Sprintf(" where %[1]s is null or %[1]s < $1 or %[1]s >= $2", key)
				args = []any{p.From, p.To}
				if p.Class != db.RetForever {
					query += " or retention_class is null or retention_class <> $3"
					args = append(args, int16(p.Class))
				}
			}
			var safe bool
			if err := tx.QueryRow(ctx, query+")", args...).Scan(&safe); err != nil {
				return err
			}
			if !safe && parent == "replay_sessions" {
				return attachRecordings(ctx, tx, parentSQL, childSQL, p)
			}
			if !safe {
				return nil
			}
		}
		if _, err := tx.Exec(ctx, "DROP TABLE "+childSQL); err != nil {
			return err
		}
		dropped = true
		return nil
	})
	return dropped, err
}

func detachExpired(ctx context.Context, conn *pgxpool.Conn, table, parentSQL, childSQL string, p db.Partition) (bool, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "LOCK TABLE ONLY "+childSQL+" IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `set local datestyle='ISO, YMD'; set local row_security = off`); err != nil {
		return false, err
	}
	var r relation
	var bound, comment string
	var pending bool
	err = tx.QueryRow(ctx, `
			select c.relnamespace, i.inhparent,c.oid,pg_get_expr(c.relpartbound,c.oid),
			       coalesce(obj_description(c.oid,'pg_class'),''),i.inhdetachpending
			from pg_class c join pg_inherits i on i.inhrelid=c.oid join pg_class parent on parent.oid=i.inhparent
			where c.oid=to_regclass($1) and parent.oid=to_regclass($2) and c.relkind='r'
			and c.relispartition and c.relnamespace=parent.relnamespace`, childSQL, parentSQL).Scan(&r.namespace, &r.parent, &r.child, &bound, &comment, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	from, to, err := db.ParseRangeBound(bound)
	if err != nil {
		return false, err
	}
	mark := r.mark(p)
	if comment != mark && (pending || comment != "") {
		return false, nil
	}
	if partitionParent(p.Name) == "replay_sessions" {
		if !pending {
			var valid bool
			if err := tx.QueryRow(ctx, "select $1::timestamptz=$3::date::timestamptz and $2::timestamptz=$4::date::timestamptz", from, to, p.From, p.To).Scan(&valid); err != nil || !valid {
				return false, err
			}
			var empty bool
			if err := tx.QueryRow(ctx, "select not exists(select from "+childSQL+")").Scan(&empty); err != nil || !empty {
				return false, err
			}
		}
	} else if !from.Equal(p.From) || !to.Equal(p.To) {
		return false, nil
	}
	switch table {
	case "spans", "metric_points", "events", "app_events", "app_sessions":
		// This has to be stored before the rows can disappear. If detaching then fails, the
		// partition is past its period all the same, and the next run removes it.
		if err := rawcoverage.Expire(ctx, tx, table, p.To); err != nil {
			// Keep this partition for the next run. Other tables, including
			// event attachments, can expire without writing instance settings.
			slog.ErrorContext(ctx, "keeping partition after failed rollup expiry", "partition", p.Name, "error", err)
			return false, ctx.Err()
		}
	}
	err = markAndDetach(ctx, tx, conn, parentSQL, childSQL, mark, pending)
	return err == nil, err
}

type partitionExec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func markAndDetach(ctx context.Context, tx pgx.Tx, conn partitionExec, parent, name, mark string, pending bool) error {
	// The mark contains only OIDs, an allowlisted parent name and ISO dates.
	if _, err := tx.Exec(ctx, "COMMENT ON TABLE "+name+" IS '"+mark+"'"); err != nil {
		return fmt.Errorf("mark before detach: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	mode := " CONCURRENTLY"
	if pending {
		mode = " FINALIZE"
	}
	_, err := conn.Exec(ctx, "ALTER TABLE "+parent+" DETACH PARTITION "+name+mode)
	return err
}
