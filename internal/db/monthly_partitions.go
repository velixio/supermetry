package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ListMonthlyPartitions returns the direct date-range partitions of table.
func ListMonthlyPartitions(ctx context.Context, pool *pgxpool.Pool, table string) ([]Partition, error) {
	var partitions []Partition
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local datestyle = 'ISO, YMD'`); err != nil {
			return fmt.Errorf("set partition listing date style: %w", err)
		}
		var err error
		partitions, err = listMonthlyPartitions(ctx, tx, table)
		return err
	})
	if err != nil {
		return nil, err
	}
	return partitions, nil
}

// listMonthlyPartitions skips dropped partitions like listPartitions.
func listMonthlyPartitions(ctx context.Context, tx pgx.Tx, table string) ([]Partition, error) {
	rows, err := tx.Query(ctx, `
SELECT child.relname, pg_get_expr(child.relpartbound, child.oid)
FROM pg_class AS root
JOIN pg_inherits AS inherit ON inherit.inhparent = root.oid
JOIN pg_class AS child ON child.oid = inherit.inhrelid
WHERE root.oid = to_regclass($1)
ORDER BY child.relname`, table)
	if err != nil {
		return nil, fmt.Errorf("list %s monthly partitions: %w", table, err)
	}
	defer rows.Close()

	partitions := make([]Partition, 0)
	for rows.Next() {
		var name string
		var bound *string
		if err := rows.Scan(&name, &bound); err != nil {
			return nil, fmt.Errorf("scan %s monthly partition: %w", table, err)
		}
		if bound == nil {
			continue
		}
		from, to, err := ParseRangeBound(*bound)
		if err != nil {
			return nil, fmt.Errorf("partition %s: %w", name, err)
		}
		partitions = append(partitions, Partition{Name: name, Parent: table, From: from, To: to})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s monthly partitions: %w", table, err)
	}
	return partitions, nil
}
