package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// Closing a day by hand says so when the day is left alone, and still closes the others.
func TestCloseDaysNamesTheDaysWithFinalTotals(t *testing.T) {
	pool, _ := testpg.New(t)
	if err := db.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into day_close(site_id,day,status,version,detail_removed_at) values (1,'2026-10-06','done',3,now())`); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "sites.json")
	if err := os.WriteFile(file, []byte(`[{"id":1,"public_id":"one","timezone":"UTC","retention_days":30}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	// ConnString of the pool names the database that all tests share.
	var name, schema string
	if err := pool.QueryRow(t.Context(), `select current_database(), current_schema()`).Scan(&name, &schema); err != nil {
		t.Fatal(err)
	}
	own := &restoreDB{t: t, pool: pool, name: name, schema: schema}
	t.Setenv("SUPERMETRY_DATABASE_URL", own.getenv("SUPERMETRY_DATABASE_URL"))
	t.Setenv("SUPERMETRY_SITES_FILE", file)
	t.Setenv("SUPERMETRY_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("SUPERMETRY_SECRET_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	err := closeDays(t.Context(), []string{"--site", "1", "--from", "2026-10-05", "--to", "2026-10-07"})
	if err == nil || !strings.Contains(err.Error(), "not closed again: 2026-10-06. ") {
		t.Errorf("close-days: %v", err)
	}
	var closed string
	if err := pool.QueryRow(t.Context(), `select string_agg(day||':'||version, ' ' order by day) from day_close`).Scan(&closed); err != nil || closed != "2026-10-05:1 2026-10-06:3 2026-10-07:1" {
		t.Errorf("closed days and versions %q, %v", closed, err)
	}
	if err := closeDays(t.Context(), []string{"--site", "1", "--from", "2026-10-07", "--to", "2026-10-07"}); err != nil {
		t.Errorf("a day with its visits: %v", err)
	}
}
