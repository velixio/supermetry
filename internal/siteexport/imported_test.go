package siteexport_test

import (
	"slices"
	"testing"

	"supermetry/internal/imports"
)

func TestExportChoosesNewestCompletedImportPerDay(t *testing.T) {
	e, ctx, pool := newAppExportPool(t)
	if _, err := pool.Exec(ctx, `
		create table rollup_day_export_test partition of rollup_day for values from ('2026-10-01') to ('2026-10-04');
		insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n)
		values (8,'2026-10-02',3,4,8,1,12000,0,0,0);
		insert into imports(id,site_id,source,status,file_name,completed_at) overriding system value values
		  (2,8,'plausible','completed','older.zip','2026-10-05 10:00Z'),
		  (1,8,'plausible','completed','newer.zip','2026-10-05 11:00Z'),
		  (3,8,'plausible','pending','pending.zip',null);
		insert into imported_day(site_id,import_id,day,visitors) values
		  (8,2,'2026-10-01',10),(8,1,'2026-10-01',20),(8,3,'2026-10-03',50),
		  (8,2,'2026-10-02',80),(8,2,'2026-10-03',7);
		insert into imported_day_dim(site_id,import_id,day,dim,value,visitors) values
		  (8,2,'2026-10-01',2,'search',10),(8,1,'2026-10-01',2,'search',20),
		  (8,2,'2026-10-01',1,'/old',5),(8,2,'2026-10-02',2,'search',80),
		  (8,2,'2026-10-03',2,'search',7)
	`); err != nil {
		t.Fatal(err)
	}
	files, _, _ := exportFiles(t, e, ctx, 8)
	checkExportRows(t, files, "daily_totals.csv", [][]string{
		{"2026-10-01", "20", "0", "0", "0", "0"},
		{"2026-10-02", "3", "4", "8", "1", "12"},
		{"2026-10-03", "7", "0", "0", "0", "0"},
	})
	checkExportRows(t, files, "sources.csv", [][]string{
		{"2026-10-01", "search", "20", "0", "0", "0", "0", "0"},
		{"2026-10-03", "search", "7", "0", "0", "0", "0", "0"},
	})
	checkExportRows(t, files, "pages.csv", nil)
}

func TestExportSeparatesImportedEventsFromPages(t *testing.T) {
	e, ctx, pool := newAppExportPool(t)
	if _, err := pool.Exec(ctx, `
		insert into imports(id,site_id,source,status,file_name) overriding system value values
		  (1,8,'umami','completed','older.csv'),(2,8,'umami','completed','newer.csv');
		insert into imported_day(site_id,import_id,day,visitors) values (8,1,'2026-10-01',10)
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into imported_day_dim(site_id,import_id,day,dim,value,pageviews,events) values
		  (8,1,'2026-10-01',1,$1,0,9),(8,2,'2026-10-01',1,$1,0,5),
		  (8,2,'2026-10-01',1,'/pricing',1,0)
	`, imports.EventValuePrefix+"Signup"); err != nil {
		t.Fatal(err)
	}
	files, _, _ := exportFiles(t, e, ctx, 8)
	checkExportRows(t, files, "daily_totals.csv", nil)
	checkExportRows(t, files, "pages.csv", [][]string{
		{"2026-10-01", "/pricing", "0", "0", "1", "0", "0", "0"},
	})
	checkExportRows(t, files, "custom_events.csv", [][]string{
		{"2026-10-01", "Signup", "", "{}", "5", "", ""},
	})
}

func checkExportRows(t *testing.T, files map[string][][]string, name string, want [][]string) {
	t.Helper()
	rows := files[name]
	if len(rows) == 0 || !slices.EqualFunc(rows[1:], want, slices.Equal[[]string]) {
		t.Errorf("%s = %q, want header followed by %q", name, rows, want)
	}
}

func TestExportUsesFinalOwnershipAfterDetailsAreGone(t *testing.T) {
	e, ctx, pool := newAppExportPool(t)
	if _, err := pool.Exec(ctx, `
 insert into imports(id,site_id,source,status,file_name) overriding system value values (1,8,'umami','completed','history.csv');
 insert into imported_day(site_id,import_id,day,visitors) values (8,1,'2026-10-01',10),(8,1,'2026-10-02',20);
 insert into day_close(site_id,day,status,version,detail_removed_at) values (8,'2026-10-01','done',1,now()),(8,'2026-10-02','done',1,now());
 insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,version,program,checksum,marked_with,own_day)
 select site_id,day,now(),'job',now()+interval '168 hours',version,'test','','{}',day='2026-10-01' from day_close where site_id=8`); err != nil {
		t.Fatal(err)
	}
	files, _, _ := exportFiles(t, e, ctx, 8)
	checkExportRows(t, files, "daily_totals.csv", [][]string{{"2026-10-02", "20", "0", "0", "0", "0"}})
}
