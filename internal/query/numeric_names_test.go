package query_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	panelimports "supermetry/internal/imports"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestNumericBreakdownNames(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day("2026-10-05"), day("2026-10-09")); err != nil {
		t.Fatal(err)
	}
	loadTinyRows(t, pool)
	if _, err := pool.Exec(ctx, `
insert into dict(kind,id,value) values (14,17,'18'),(14,18,'19'),(2,17,'18'),(2,18,'Other source');
update sessions set os_ver_id=case source_id when 10 then 17 else 18 end,
                    source_id=case source_id when 10 then 17 else 18 end;
update events set source_id=case source_id when 10 then 17 else 18 end`); err != nil {
		t.Fatal(err)
	}
	for _, date := range []string{"2026-10-06", "2026-10-07"} {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day(date)); err != nil {
			t.Fatal(err)
		}
	}
	importID := insertImport(t, pool, "completed")
	insertImportedDimension(t, pool, importID, "2026-10-05", panelimports.DimSource, "18", 5, 5, 5, 0, 0, 0)
	insertImportedDimension(t, pool, importID, "2026-10-05", panelimports.DimSource, "Other source", 2, 2, 2, 0, 0, 0)
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	engine := identifiedEngine(pool, dictionary, registry{site: sites.Site{ID: 1, PublicID: "tiny", TZ: time.UTC, Retention: db.Ret30}})
	engine.SetClock(func() time.Time { return day("2026-10-08").Add(15 * time.Hour) })

	request := func(from, to, dimension string) api.QueryRequest {
		req := queryRequestRange(from, to, []string{dimension}, nil)
		req.Metrics = []api.Metric{api.Visits}
		return req
	}
	check := func(t *testing.T, got api.QueryResponse, dimension, other string, numericVisits, otherVisits float64) {
		t.Helper()
		rows := rowsByDimension(got, dimension)
		if len(got.Rows) != 2 || rows["18"]["visits"] != numericVisits || rows[other]["visits"] != otherVisits {
			t.Fatalf("%s rows = %v, want 18 with %v visits and %s with %v", dimension, got.Rows, numericVisits, other, otherVisits)
		}
	}

	t.Run("closed day", func(t *testing.T) {
		got := mustQuery(t, engine, request("2026-10-06", "2026-10-06", "os_version"))
		if !containsString(got.Meta.SourcesUsed, "rollup") {
			t.Fatalf("sources = %v, want rollup", got.Meta.SourcesUsed)
		}
		check(t, got, "os_version", "19", 2, 1)
	})
	t.Run("import", func(t *testing.T) {
		got := mustQuery(t, engine, request("2026-10-05", "2026-10-05", "source"))
		check(t, got, "source", "Other source", 5, 2)
	})
	t.Run("import, closed days and today", func(t *testing.T) {
		got := mustQuery(t, engine, request("2026-10-05", "2026-10-08", "source"))
		for _, source := range []string{"rollup", "hot", "imported"} {
			if !containsString(got.Meta.SourcesUsed, source) {
				t.Fatalf("sources = %v, want %s", got.Meta.SourcesUsed, source)
			}
		}
		check(t, got, "source", "Other source", 9, 5)
	})
	t.Run("previous period", func(t *testing.T) {
		req := request("2026-10-08", "2026-10-08", "os_version")
		req.Compare = ptr(api.PreviousPeriod)
		got := mustQuery(t, engine, req)
		if got.Comparison == nil {
			t.Fatal("missing comparison")
		}
		check(t, api.QueryResponse{Rows: got.Comparison.Rows}, "os_version", "19", 1, 1)
	})
	t.Run("filter by breakdown name", func(t *testing.T) {
		req := request("2026-10-06", "2026-10-06", "os_version")
		all := rowsByDimension(mustQuery(t, engine, req), "os_version")
		req.Filters = ptr([]api.Filter{filter("os_version", api.Is, "18")})
		got := mustQuery(t, engine, req)
		if len(got.Rows) != 1 || got.Rows[0]["os_version"] != "18" || got.Rows[0]["visits"] != float64(2) || got.Rows[0]["visits"] != all["18"]["visits"] {
			t.Fatalf("filtered rows = %v, want the breakdown row for 18 with two visits in %v", got.Rows, all)
		}
	})
}
