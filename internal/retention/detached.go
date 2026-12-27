package retention

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

// partitionOverlaps is the SQLSTATE invalid_object_definition, with which PostgreSQL refuses a
// partition for a range that another one has.
const partitionOverlaps = "42P17"

// rowOutsidePartition is the SQLSTATE check_violation, with which PostgreSQL refuses a table
// that has a row outside the range.
const rowOutsidePartition = "23514"

var expiringTables = []string{"events", "sessions", "heatmap_cells", "replay_sessions", "app_events", "app_sessions",
	"app_event_bodies", "app_event_attachments", "app_checkins", "spans", "logs", "metric_points", "metric_hourly"}

// PostgreSQL blocks the next detach on a parent until the previous one is finalized.
// Finish manual detaches too, but only put marked expired partitions through removal.
func unfinished(ctx context.Context, conn *pgxpool.Conn, schema string, expired []db.Partition) (map[string]bool, error) {
	rows, err := conn.Query(ctx, `
 select parent.relname, child.relname, child.relnamespace, parent.oid, child.oid, coalesce(obj_description(child.oid,'pg_class'),'')
 from pg_inherits i join pg_class parent on parent.oid=i.inhparent join pg_class child on child.oid=i.inhrelid
 where i.inhdetachpending and child.relnamespace=parent.relnamespace and child.relnamespace=current_schema()::regnamespace
 and pg_partition_root(parent.oid)=any(select to_regclass(name) from unnest($1::text[]) name)`, expiringTables)
	if err != nil {
		return nil, err
	}
	type pair struct {
		Parent, Name                 string
		Namespace, ParentID, ChildID uint32
		Comment                      string
	}
	pairs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pair])
	if err != nil {
		return nil, err
	}
	first := map[string]bool{}
	for _, part := range pairs {
		_, _, want, ok := removalRange(part.Name)
		r := relation{schema: schema, namespace: part.Namespace, parent: part.ParentID, child: part.ChildID}
		managed := ok && part.Comment == r.mark(want)
		if managed && part.Parent == partitionParent(part.Name) && slices.ContainsFunc(expired, func(p db.Partition) bool {
			return p.Name == part.Name && matchesPartition(p, want)
		}) {
			first[part.Name] = true
			continue
		}
		parent := pgx.Identifier{schema, part.Parent}.Sanitize()
		child := pgx.Identifier{schema, part.Name}.Sanitize()
		if _, err := conn.Exec(ctx, "ALTER TABLE "+parent+" DETACH PARTITION "+child+" FINALIZE"); err != nil {
			return nil, err
		}
		if ok && !managed {
			warnDetached(ctx, r, part.Name)
		}
	}
	return first, nil
}

// A concurrent write can reach a month between the empty check and detach.
// Reattach with the same local dates used at creation. A conflicting partition
// or a change of time zone leaves the mark in place for the next run.
func attachRecordings(ctx context.Context, tx pgx.Tx, parent, child string, p db.Partition) error {
	err := pgx.BeginFunc(ctx, tx, func(save pgx.Tx) error {
		if _, err := save.Exec(ctx, "ALTER TABLE "+parent+" ATTACH PARTITION "+child+
			" FOR VALUES FROM ('"+p.From.Format(time.DateOnly)+"') TO ('"+p.To.Format(time.DateOnly)+"')"); err != nil {
			return err
		}
		_, err := save.Exec(ctx, "COMMENT ON TABLE "+child+" IS NULL")
		return err
	})
	var refused *pgconn.PgError
	if errors.As(err, &refused) && (refused.Code == partitionOverlaps || refused.Code == rowOutsidePartition) {
		slog.ErrorContext(ctx, "cannot reattach recordings, check overlapping partitions and the database time zone", "table", p.Name, "code", refused.Code)
		return nil
	}
	return err
}
