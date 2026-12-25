package db_test

import (
	"context"
	"slices"
	"testing"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// A restore replaces exactly the objects in this list.
func TestOwnObjectsAreThoseOfAMigratedDatabase(t *testing.T) {
	t.Parallel()
	pool, schema := testpg.New(t)
	if err := db.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	objects, err := db.OwnObjects()
	if err != nil {
		t.Fatal(err)
	}
	var found, want []string
	for name := range objects.Tables {
		want = append(want, "table "+name)
	}
	for name := range objects.Functions {
		want = append(want, "function "+name)
	}
	// Everything else in the schema belongs to one of these tables.
	rows, err := pool.Query(context.Background(), `
select 'table ' || relname from pg_class c where relnamespace = $1::regnamespace and relkind in ('r','p')
  and (not relispartition or relname = any($2))
union all select 'function ' || proname from pg_proc p where pronamespace = $1::regnamespace
  and not exists (select 1 from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
union all select 'other relation ' || relname from pg_class c where relnamespace = $1::regnamespace and relkind not in ('r','p','i','I','S')
union all select 'sequence without a table ' || relname from pg_class c where relnamespace = $1::regnamespace and relkind = 'S'
  and not exists (select 1 from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.refclassid = 'pg_class'::regclass and d.deptype in ('a','i'))
union all select 'type ' || typname from pg_type t where typnamespace = $1::regnamespace and typrelid = 0 and typelem = 0
  and not exists (select 1 from pg_depend d where d.classid = 'pg_type'::regclass and d.objid = t.oid and d.deptype = 'e')
union all select 'policy ' || polname from pg_policy
union all select 'statistics ' || stxname from pg_statistic_ext where stxnamespace = $1::regnamespace`, schema, tableNames(objects))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		found = append(found, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	slices.Sort(want)
	if len(found) == 0 || !slices.Equal(found, want) {
		for _, name := range found {
			if !slices.Contains(want, name) {
				t.Errorf("%s is in the database, but not in the list", name)
			}
		}
		for _, name := range want {
			if !slices.Contains(found, name) {
				t.Errorf("%s is in the list, but not in the database", name)
			}
		}
	}
}

func tableNames(objects db.Objects) []string {
	var names []string
	for name := range objects.Tables {
		names = append(names, name)
	}
	return names
}
