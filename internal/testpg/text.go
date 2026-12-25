package testpg

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TablesWithText lists the tables of the test database that hold the text in any
// column, ignoring case. Partitions are read through their parent table.
func TablesWithText(t testing.TB, pool *pgxpool.Pool, text string) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `select c.relname from pg_class c
		where c.relnamespace=current_schema()::regnamespace and c.relkind in ('r','p') and not c.relispartition order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("the test database has no tables")
	}
	var found []string
	for _, table := range tables {
		var has bool
		if err := pool.QueryRow(ctx, "select exists(select 1 from "+identifier(table)+" x where strpos(lower(x::text),lower($1))>0)", text).Scan(&has); err != nil {
			t.Fatalf("search table %s: %v", table, err)
		}
		if has {
			found = append(found, table)
		}
	}
	return found
}
