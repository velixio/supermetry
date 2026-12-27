package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appingest"
	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/retention"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
	"supermetry/internal/writer"
)

// siteColumns says for each column of a project what an erase does with it: the value that
// it has then, or "" if it stays. A new column needs a line here.
var siteColumns = map[string]string{
	"name": `"Erased project"`, "slug": `"erased-1"`, "allowed_hosts": `[]`, "settings": `{}`, "erased_at": "set", "erasure_started_at": "set",
	"id": "", "org_id": "", "public_id": "", "kind": "", "timezone": "", "retention_class": "", "created_at": "", "deleted_at": "", "deleted_with_org": "",
	"deletion_notified_at": "", "deletion_reminded_at": "", "revenue_currency": "", "revenue_currency_state": "",
	"is_demo": "", "demo_seeded_at": "", "demo_live_through": "", "demo_viewed_at": "", "demo_started_at": "",
	"detail_retention": "", "detail_removal_since": "",
}

// checkColumns compares the whole row 1 of sites or orgs with the one before its erase.
func checkColumns(t *testing.T, table string, columns, before, after map[string]string) {
	t.Helper()
	for column, value := range after {
		want, known := columns[column]
		switch {
		case !known:
			t.Errorf("can the new column %s.%s say something about a customer? Then empty it at the end of the erase; add it to the list of columns in any case", table, column)
		case want == "" && value != before[column]:
			t.Errorf("%s.%s changed from %s to %s", table, column, before[column], value)
		case want == "set" && value == "null":
			t.Errorf("%s.%s is empty", table, column)
		case want != "" && want != "set" && value != want:
			t.Errorf("%s.%s = %s, want %s", table, column, value, want)
		}
	}
}

func siteJSON(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	return rowJSON(t, pool, `select key, value::text from sites s, jsonb_each(to_jsonb(s) || jsonb_build_object('settings', s.settings-'erased_at'-'erase_version'-'erase_checked_at'-'recordings_erased')) where s.id = 1`)
}

func rowJSON(t *testing.T, pool *pgxpool.Pool, sql string) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), sql)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var key, value string
	if _, err := pgx.ForEachRow(rows, []any{&key, &value}, func() error { out[key] = value; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// siteTables lists the tables that belong to a project: with a column site_id or
// site_ids or a foreign key to sites, or with a foreign key to such a table, with the
// way that leads there.
func siteTables(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `with recursive t as (
  select oid, relname::text as name from pg_class where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p') and not relispartition and relname <> 'sites'
), linked(oid, name, how) as (
  select t.oid, t.name, a.attname::text from t join pg_attribute a on a.attrelid = t.oid and not a.attisdropped
  where a.attname in ('site_id', 'site_ids') or exists (select 1 from pg_constraint k where k.conrelid = t.oid and k.contype = 'f' and k.confrelid = 'sites'::regclass and a.attnum = any(k.conkey))
  union
  select t.oid, t.name, l.name from linked l join pg_constraint k on k.confrelid = l.oid and k.contype = 'f' join t on t.oid = k.conrelid
) select name, string_agg(distinct how, ', ') from linked group by name`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var name, how string
	if _, err := pgx.ForEachRow(rows, []any{&name, &how}, func() error { out[name] = how; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// fillTable inserts one row for a project. Every number in it is the ID of the project,
// so that all foreign keys point to its own rows.
func fillTable(ctx context.Context, tx pgx.Tx, table string, project int, special map[string]string) error {
	rows, err := tx.Query(ctx, `select attname::text, format_type(atttypid, null), attgenerated <> ''
from pg_attribute where attrelid = $1::regclass and attnum > 0 and not attisdropped order by attnum`, table)
	if err != nil {
		return err
	}
	var columns, values []string
	var column, kind string
	var generated bool
	if _, err := pgx.ForEachRow(rows, []any{&column, &kind, &generated}, func() error {
		if generated {
			return nil
		}
		value, ok := special[table+"."+column]
		if !ok {
			switch base := strings.TrimSuffix(kind, "[]"); base {
			case "smallint", "integer", "bigint", "numeric", "real", "double precision":
				value = strconv.Itoa(project)
			case "boolean":
				value = "true"
			case "timestamp with time zone", "timestamp without time zone", "date":
				value = "'2026-12-01'"
			case "time without time zone":
				value = "'10:00'"
			case "interval":
				value = "'1 hour'"
			case "json", "jsonb":
				value = "'{}'"
			case "bytea":
				value = fmt.Sprintf(`'\x%02d'`, project)
			case "uuid":
				value = fmt.Sprintf("'00000000-0000-4000-8000-%012d'", project)
			case "inet", "cidr":
				value = "'192.0.2.1'"
			default:
				value = fmt.Sprintf("'%c'", 'a'+project)
			}
			if strings.HasSuffix(kind, "[]") {
				value = "array[" + value + "]::" + kind
			}
		}
		columns, values = append(columns, pgx.Identifier{column}.Sanitize()), append(values, value)
		return nil
	}); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`insert into %s (%s) overriding system value values (%s)`, table, strings.Join(columns, ", "), strings.Join(values, ", ")))
	return err
}

// keptTables are the tables that still have rows of a project after its erase, each with
// a reason. A new table with a link to a project is either erased or listed here.
var keptTables = map[string]string{
	"audit_log": "the log of the organization", "memberships": "access of a person in the organization", "invitations": "access of a person in the organization",
}

// otherTables have nothing of a project, by name. A new table that siteTables does not find
// is listed here, or siteTables learns to find it: a link can have any name.
var otherTables = map[string]string{
	"an organization": `orgs app_commit_files app_commits app_repositories deletion_notice_sends import_ga4_connections
		github_star_alert_channels github_star_alert_log github_star_alert_settings github_star_alert_state github_star_annotations
		github_star_erasures github_star_events github_star_repos github_star_snapshots github_star_state github_trending_sightings
		notification_channels notification_settings notification_templates`,
	"a user": `users email_changes password_resets two_factor_exemptions user_identities user_sessions`,
	// dict has the ID of the project that first sent a word, and its words are shared.
	// old_storage_deletions has names of files that an old storage must still delete, also for
	// projects that are erased: a row goes when the file is gone.
	"the server": `app_remote_symbols dict github_trending_list_state github_trending_run instance_settings instance_update_jobs
		old_storage_deletions old_storage_kinds old_storage_looks open_counter_views_daily open_counters detail_removal_state rollup_state salts schema_migrations server_signs server_state setup_state storage_usage_run_work storage_usage_runs used_sign_in_answers`,
}

// checkAllTablesKnown fails for a table that is neither linked to projects nor listed.
func checkAllTablesKnown(t *testing.T, pool *pgxpool.Pool, tables map[string]string) {
	t.Helper()
	others := map[string]bool{"sites": true}
	for _, names := range otherTables {
		for _, name := range strings.Fields(names) {
			others[name] = true
		}
	}
	rows, err := pool.Query(context.Background(), `select relname::text from pg_class where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p') and not relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range all {
		_, linked := tables[name]
		if !linked && !others[name] {
			t.Errorf("does the new table %s have rows of a project? Then siteTables must find it and the erase take it; else add it to otherTables", name)
		}
		if linked && others[name] {
			t.Errorf("otherTables lists %s, which is linked to projects by %s", name, tables[name])
		}
		delete(others, name)
	}
	if len(others) > 1 {
		t.Errorf("otherTables lists tables that do not exist: %v", others)
	}
}

// newFilledProjects returns a database in which every table that belongs to projects has
// a row of project 1, which was deleted 8 days ago, and one of project 2 of another
// organization.
func newFilledProjects(t *testing.T) (*pgxpool.Pool, map[string]string) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	tables := siteTables(t, pool)
	checkAllTablesKnown(t, pool, tables)
	// Without the checks, any value of the right type will do. Rows of partitioned
	// tables go to a default partition.
	if _, err := pool.Exec(ctx, `insert into orgs(id,name,slug) overriding system value values (1,'One','one'),(2,'Two','two');
insert into users(id,email,name,password_hash) overriding system value values (1,'o@example.test','O','h'),(2,'p@example.test','P','h') on conflict do nothing;
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind,allowed_hosts,settings,deleted_at) overriding system value values
 (1,1,'erase0000001','Private shop','UTC',30,'app','{shop.example.test}','{"exclude_ips":["192.0.2.1"]}',now()-interval '8 days'),
 (2,2,'erase0000002','Other','UTC',30,'app','{other.example.test}','{}',null);
do $$ declare c record; begin
  for c in select conrelid::regclass::text as t, conname from pg_constraint
    where contype = 'c' and connamespace = current_schema()::regnamespace and coninhcount = 0 and conrelid not in (0, 'sites'::regclass) loop
    execute format('alter table %s drop constraint %I', c.t, c.conname);
  end loop;
  for c in select relname from pg_class where relnamespace = current_schema()::regnamespace and relkind = 'p' and not relispartition loop
    execute format('create table %I partition of %I default', 'rest_' || c.relname, c.relname);
  end loop;
end $$`); err != nil {
		t.Fatal(err)
	}
	special := map[string]string{"api_keys.scopes": "'{stats:read}'", "app_artifact_bundles.state": "'ok'", "app_dif_uploads.state": "'ok'"}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Foreign keys are not checked here, so the order does not matter.
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for table := range tables {
			for project := 1; project <= 2; project++ {
				if err := fillTable(ctx, tx, table, project, special); err != nil {
					return fmt.Errorf("fill %s: %w", table, err)
				}
			}
		}
		_, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence(t, 'id'), 100) from unnest(array['audit_log', 'goals']) t`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return pool, tables
}

// tableRows returns the rows of each table as text.
func tableRows(t *testing.T, pool *pgxpool.Pool, tables map[string]string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for table := range tables {
		rows, err := pool.Query(context.Background(), `select r::text from `+table+` r order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		if out[table], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func siteRow(t *testing.T, pool *pgxpool.Pool, id int) (row string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select s::text from sites s where id=$1`, id).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

// checkErased compares the tables with those before the erase of project 1.
func checkErased(t *testing.T, before, after map[string][]string, tables map[string]string) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		var gone, others int
		for _, row := range before[table] {
			if !slices.Contains(after[table], row) {
				gone++
			}
		}
		others = len(before[table]) - gone
		reason, kept := keptTables[table]
		switch {
		case len(before[table]) != 2:
			t.Errorf("%s had %d rows before the erase, want 2", table, len(before[table]))
		case kept && len(after[table]) < 2: // a changed row counts, as does an entry about the erase
			t.Errorf("%s loses a row in an erase: remove it from keptTables (%s)", table, reason)
		case !kept && gone == 0:
			t.Errorf("%s (linked by %s) keeps rows of an erased project: erase them, or add it to keptTables with a reason", table, tables[table])
		case !kept && others != 1:
			t.Errorf("%s loses the row of another project", table)
		case !kept && len(after[table]) != 1:
			t.Errorf("%s has %d rows after the erase, want 1", table, len(after[table]))
		}
	}
	for table := range keptTables {
		if _, ok := tables[table]; !ok {
			t.Errorf("keptTables names %s, which is not a table of projects", table)
		}
	}
}

// checkErasedSite checks the row of project 1 and the entry of the audit log.
func checkErasedSite(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var row, log string
	if err := pool.QueryRow(context.Background(), `select concat_ws(' ',org_id,public_id,name,slug,allowed_hosts,settings-'erased_at'-'erase_version'-'erase_checked_at'-'recordings_erased',deleted_at is not null,erased_at is not null),
		(select string_agg(concat_ws(' ',org_id,actor_user_id,target_type,target_id,metadata-'erased_at'),';') from audit_log where action='site.erased' and target_id=1)
		from sites where id=1`).Scan(&row, &log); err != nil {
		t.Fatal(err)
	}
	if want := "1 erase0000001 Erased project erased-1 {} {} t t"; row != want {
		t.Errorf("the project = %q, want %q", row, want)
	}
	if want := "1 site 1 {}"; log != want {
		t.Errorf("audit log = %q, want %q", log, want)
	}
	// The server accepts data only for the projects in this list. The public ID stays, so
	// that no other project can get it.
	active, err := store.ActiveSites(context.Background(), &store.Store{Pool: pool})
	if err != nil || len(active) != 1 || active[0].ID != 2 {
		t.Errorf("active projects = %+v, %v, want only project 2", active, err)
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		return store.RestoreSite(context.Background(), tx, 1, 1, time.Now())
	}); !errors.Is(err, store.ErrNotRestorable) {
		t.Errorf("restore of an erased project = %v, want ErrNotRestorable", err)
	}
}

// TestEraseCoversEveryTable erases a project that has a row in every table that belongs to
// projects, and looks at what is left.
func TestEraseCoversEveryTable(t *testing.T) {
	pool, tables := newFilledProjects(t)
	ctx := context.Background()
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	before, other, site := tableRows(t, pool, tables), siteRow(t, pool, 2), siteJSON(t, pool)
	if err := eraseDeletedSites(ctx, pool, blobs, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkErased(t, before, tableRows(t, pool, tables), tables)
	checkErasedSite(t, pool)
	checkColumns(t, "sites", siteColumns, site, siteJSON(t, pool))
	if siteRow(t, pool, 2) != other {
		t.Error("the other project was changed")
	}
}

// TestEraseLeftoversOfEarlierReleases: what an earlier release left of an erased project
// goes. A project that is deleted, or whose erase is not finished, keeps everything.
func TestEraseLeftoversOfEarlierReleases(t *testing.T) {
	pool, tables := newFilledProjects(t)
	ctx := context.Background()
	before := tableRows(t, pool, tables)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	run := func() {
		t.Helper()
		if err := eraseLeftovers(ctx, pool, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, set := range []string{
		`update sites set deleted_at=null where id=1`,
		`update sites set deleted_at=now() where id=1`,
		`update sites set deleted_at=now()-interval '6 days 23 hours' where id=1`,
		`update sites set deleted_at=now()-interval '30 days' where id=1`,
		`update sites set erasure_started_at=now() where id=1`,
	} {
		exec(set)
		site := siteRow(t, pool, 1)
		run()
		if siteRow(t, pool, 1) != site || !maps.EqualFunc(tableRows(t, pool, tables), before, slices.Equal) {
			t.Fatalf("%s: a project that is not erased was changed", set)
		}
	}
	// As an earlier release marked it.
	exec(`update sites set erased_at=now()-interval '20 days', settings=jsonb_set(settings,'{erased_at}','"2026-12-01T00:00:00Z"') where id=1`)
	run()
	if err := eraseReleaseData(ctx, pool, nil); err != nil { // its own job
		t.Fatal(err)
	}
	after := tableRows(t, pool, tables)
	for _, table := range []string{"replay_sessions", "replay_saved", "site_storage_usage", "storage_usage_run_sites", "storage_usage_stage", "app_artifact_bundles", "app_dif_uploads"} {
		if len(before[table]) == 2 { // earlier releases erased these, with their files
			before[table], after[table] = nil, nil
			delete(tables, table)
		}
	}
	checkErased(t, before, after, tables)
	checkErasedSite(t, pool)

	// After a new erase the server looks again three times.
	exec(`update sites set erased_at=now() where id=1`)
	now = time.Now()
	if err := store.MarkSiteErased(ctx, pool, 1, now, retention.EraseVersion); err != nil {
		t.Fatal(err)
	}
	start := now
	for _, look := range []struct {
		after time.Duration
		gone  bool
	}{
		{5 * time.Minute, false}, {11 * time.Minute, true}, {time.Hour, false}, {3 * time.Hour, true}, {47 * time.Hour, false}, {49 * time.Hour, true}, {50 * time.Hour, false}, {900 * time.Hour, false},
	} {
		exec(`delete from goals where site_id=1; insert into goals(site_id,kind,name,match,value) values (1,'path','x','/x',0)`)
		now = start.Add(look.after)
		run()
		var left bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from goals where site_id=1)`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == look.gone {
			t.Errorf("after %s: a late row is left = %t", look.after, left)
		}
	}
}

// TestEraseInSmallBatches: an issue can be merged into one of an earlier batch, and a row
// can refer to one that is erased before it. Neither stops the erase.
func TestEraseInSmallBatches(t *testing.T) {
	pool, tables := newFilledProjects(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into app_issues(id,site_id,fingerprint,grouping_version,kind,title,error_type,culprit,level,first_seen,last_seen,first_release,last_release,event_count) overriding system value
		select 1000*s+n,s,'f'||n,1,'error','t','e','c','error',now(),now(),'1','1',1 from generate_series(1,2) s, generate_series(1,9) n;
		update app_issues set merged_into=1000*site_id+1 where id%1000 between 2 and 5 and id>1000;
		update app_issues set merged_into=1000*site_id+9 where id%1000 between 6 and 8 and id>1000`); err != nil {
		t.Fatal(err)
	}
	if err := retention.EraseProjects(ctx, pool, []int32{1}, 2, 0); err != nil {
		t.Fatal(err)
	}
	var issues, merged string
	if err := pool.QueryRow(ctx, `select string_agg(distinct site_id::text,','), count(merged_into)::text from app_issues where id>1000`).Scan(&issues, &merged); err != nil || issues != "2" || merged != "7" {
		t.Errorf("issues of projects %s with %s merged, %v; want 7 of project 2", issues, merged, err)
	}
	// Any other foreign key takes the rows along or lets go of them.
	var refuse []string
	if err := pool.QueryRow(ctx, `select array(select conrelid::regclass::text||'.'||(select attname from pg_attribute where attrelid=conrelid and attnum=conkey[1])
		from pg_constraint where contype='f' and coninhcount=0 and confdeltype in ('a','r') and conrelid = any($1::text[]::regclass[]) order by 1)`, slices.Collect(maps.Keys(tables))).Scan(&refuse); err != nil {
		t.Fatal(err)
	}
	if want := []string{"app_issues.merged_into"}; !slices.Equal(refuse, want) {
		t.Errorf("foreign keys that refuse a delete = %v, want %v: look at the order of the erase, then list the new one here", refuse, want)
	}
}

// TestEraseGoesOnAfterAnError: a table that cannot be erased keeps its project unfinished,
// and nothing else.
func TestEraseGoesOnAfterAnError(t *testing.T) {
	pool, tables := newFilledProjects(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,deleted_at) overriding system value values (3,2,'erase0000003','Third','UTC',30,now()-interval '8 days');
		insert into goals(site_id,kind,name,match,value) values (3,'path','x','/x',0);
		create function refuse() returns trigger language plpgsql as $$ begin if old.site_id=1 then raise exception 'refused'; end if; return old; end $$;
		create trigger refuse before delete on app_issue_comments for each row execute function refuse()`); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blobs.Append(ctx, "replay/1/x", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, blobs, time.Now()); err == nil || !strings.Contains(err.Error(), "project 1") || !strings.Contains(err.Error(), "app_issue_comments") {
		t.Errorf("error = %v, want one that names the project and the table", err)
	}
	var erased string
	if err := pool.QueryRow(ctx, `select string_agg(id::text,',') from sites where erased_at is not null`).Scan(&erased); err != nil || erased != "3" {
		t.Errorf("erased projects = %q, %v, want 3", erased, err)
	}
	if files, err := blobs.List(ctx, "replay/1/"); err != nil || len(files) != 0 {
		t.Errorf("recordings = %v, %v, want none", files, err)
	}
	// The issue of the comment cannot go either. The releases wait for the end of the erase.
	var left []string
	for table, rows := range tableRows(t, pool, tables) {
		_, kept := keptTables[table]
		if waits := table == "api_keys" || strings.HasPrefix(table, "app_release") || slices.Contains([]string{"app_artifact_bundles", "app_deploys", "app_dif_uploads"}, table); !kept && !waits && len(rows) > 1 {
			left = append(left, table)
		}
	}
	slices.Sort(left)
	if want := []string{"app_issue_comments", "app_issue_hashes", "app_issues"}; !slices.Equal(left, want) {
		t.Errorf("tables with rows of the project = %v, want %v", left, want)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse on app_issue_comments`); err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, blobs, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkErasedSite(t, pool)
}

// brokenStorage does not delete while down is set.
type brokenStorage struct {
	replay.BlobStore
	down  bool
	calls int
}

func (s *brokenStorage) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	s.calls++
	if s.down {
		return 0, errors.New("the storage is away")
	}
	return s.BlobStore.DeletePrefix(ctx, prefix)
}

// The storage for recordings is away for longer than the time in which something can
// still come. The rest does not wait for it, and the files go once it is back.
func TestEraseLeftoversWhileTheStorageIsAway(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	disk, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	storage := &brokenStorage{BlobStore: disk, down: true}
	now := time.Now().UTC()
	if _, err := disk.Append(ctx, replay.SessionKey(1, now, 1), strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update sites set deleted_at=now()-interval '30 days', erasure_started_at=now()-interval '20 days', erased_at=now()-interval '20 days' where id=1`); err != nil {
		t.Fatal(err)
	}
	figures := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select (select count(*) from site_storage_usage where site_id=1)+(select count(*) from goals where site_id=1)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range 2 {
		if err := eraseLeftovers(ctx, pool, storage, now); err == nil {
			t.Fatal("the error of the storage is not reported")
		}
		checkErasedSite(t, pool)
		if left := figures(); left != 0 {
			t.Fatalf("%d rows are left", left)
		}
	}
	storage.down = false
	for range 2 {
		if err := eraseLeftovers(ctx, pool, storage, now); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := disk.List(ctx, "replay/1/"); err != nil || len(files) != 0 || storage.calls != 3 {
		t.Errorf("%d files are left after %d looks, %v; want none after 3", len(files), storage.calls, err)
	}
}

// A late file comes while the storage is away at the last look at the rows. It goes once the
// storage is back, without another look at them.
func TestEraseLeftoversWhenTheStorageIsAwayAtTheLastLook(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	disk, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	storage := &brokenStorage{BlobStore: disk}
	erasedAt := time.Now().UTC().Truncate(time.Second)
	if err := eraseDeletedSites(ctx, pool, storage, erasedAt); err != nil {
		t.Fatal(err)
	}
	calls := storage.calls
	if _, err := disk.Append(ctx, replay.SessionKey(1, erasedAt, 1), strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	storage.down = true
	if err := eraseLeftovers(ctx, pool, storage, erasedAt.Add(48*time.Hour)); err == nil {
		t.Fatal("the error of the storage is not reported")
	}
	storage.down = false
	lateRow(t, pool)
	for range 2 {
		if err := eraseLeftovers(ctx, pool, storage, erasedAt.Add(50*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := disk.List(ctx, "replay/1/"); err != nil || len(files) != 0 || storage.calls != calls+2 {
		t.Errorf("%d files are left after %d looks, %v; want none after 2", len(files), storage.calls-calls, err)
	}
	if left := lateRows(t, pool); left != 1 {
		t.Errorf("%d late rows, want 1: the server looked at the rows again", left)
	}
}

// While the storage is away, the repeats of a first erase do not read the tables again.
func TestRepeatedEraseAsksTheStorageFirst(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	disk, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	storage := &brokenStorage{BlobStore: disk, down: true}
	now := time.Now().UTC()
	if err := eraseDeletedSites(ctx, pool, storage, now); err == nil {
		t.Fatal("the error of the storage is not reported")
	}
	if left := lateRows(t, pool); left != 0 {
		t.Fatalf("%d rows are left, want none: they do not wait for the storage", left)
	}
	lateRow(t, pool)
	if err := eraseDeletedSites(ctx, pool, storage, now.Add(time.Minute)); err == nil {
		t.Fatal("the error of the storage is not reported again")
	}
	if left := lateRows(t, pool); left != 1 {
		t.Fatalf("%d late rows, want 1: the server read the tables again", left)
	}
	storage.down = false
	if err := eraseDeletedSites(ctx, pool, storage, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	checkErasedSite(t, pool)
	if left := lateRows(t, pool); left != 0 {
		t.Errorf("%d rows are left", left)
	}
}

// hangingStorage does not answer before the time is over.
type hangingStorage struct{ replay.BlobStore }

func (hangingStorage) DeletePrefix(ctx context.Context, _ string) (int64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

// Project 1 waits only for the storage, which does not answer now. The rows of a project
// that is due for the first time do not wait with it.
func TestANewlyDueProjectDoesNotWaitForTheStorage(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	disk, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := eraseDeletedSites(ctx, pool, &brokenStorage{BlobStore: disk, down: true}, now); err == nil {
		t.Fatal("the error of the storage is not reported")
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,deleted_at) overriding system value values (3,2,'erase0000003','Third','UTC',30,now()-interval '8 days');
		insert into dirty_day(site_id,day,reason) values (3,'2026-10-09','late_event')`); err != nil {
		t.Fatal(err)
	}
	if err := eraseAtShutdown(pool, hangingStorage{}, now.Add(time.Minute), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from dirty_day where site_id=3`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows of the new project are left, %v; want none", left, err)
	}
}

func TestShutdownDoesNotWaitForAnErase(t *testing.T) {
	pool, _ := newFilledProjects(t)
	done := make(chan error, 1)
	go func() { done <- eraseAtShutdown(pool, hangingStorage{}, time.Now(), 2*time.Second) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the erase that goes on later is an error: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the shutdown still waits for the storage")
	}
	if due, err := store.SitesDueForErasure(context.Background(), pool, time.Now()); err != nil || !slices.Equal(due, []int32{1}) {
		t.Errorf("projects to erase after the next start = %v, %v; want project 1", due, err)
	}
}

// lateRow stores a row of project 1, and lateRows counts such rows.
func lateRow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into dirty_day(site_id,day,reason) values (1,'2026-10-09','late_event')`); err != nil {
		t.Fatal(err)
	}
}

func lateRows(t *testing.T, pool *pgxpool.Pool) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select count(*) from dirty_day where site_id=1`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An immediate erase can come before the last data of a project is stored: it waits in
// a queue, or a second server that has not heard of the erase accepts it. The repeat
// takes these rows, and the files of a recording.
func TestEraseLeftoversTakesWhatWasOnItsWay(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(id,name,slug) overriding system value values (1,'One','one');
		insert into sites(id,org_id,public_id,name,timezone,retention_class,kind,deleted_at,erasure_started_at) overriding system value values
		(1,1,'late00000001','App','UTC',30,'app',now(),now()),(2,1,'late00000002','Site','UTC',30,'web',now(),now()),
		(3,1,'late00000003','Other app','UTC',30,'app',null,null),(4,1,'late00000004','Other site','UTC',30,'web',null,null)`); err != nil {
		t.Fatal(err)
	}
	disk, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	intake := appingest.NewIntake(appingest.Config{})
	appWriter := appingest.NewWriter(pool, intake, appingest.WriterConfig{})
	visits := session.NewMemory(1, nil)
	webWriter := writer.New(pool, visits, 100, 10*time.Millisecond, 10*time.Millisecond)
	recordings := replay.NewIndexWriter(pool, 10*time.Millisecond, nil)
	for _, site := range []int32{1, 3} {
		app := sites.Site{ID: site, Kind: sites.KindApp, TZ: time.UTC, Retention: db.Ret30, App: &sites.AppConfig{MaxReportAgeDays: 7}}
		event := appingest.Event{ID: "late-event", TS: now, Kind: "error", Release: "1.0", ErrorType: "RuntimeError", Fingerprint: "late", InstallID: "install-1", Occurrences: 1}
		if outcome := intake.Accept(app, "test", now, event); outcome.Reason != "" {
			t.Fatalf("app event: %+v", outcome)
		}
	}
	for _, site := range []int32{2, 4} {
		hit := session.Hit{SiteID: site, Retention: db.Ret30, TS: now, LocalDay: now.Truncate(24 * time.Hour), VisitorID: 1, PathID: 1}
		visit := visits.Touch(hit).SessionID
		if !webWriter.Enqueue(writer.Event{Hit: hit, SessionID: visit}) {
			t.Fatal("the event was refused")
		}
		key := replay.SessionKey(site, now, visit)
		if _, err := disk.Append(ctx, key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		recordings.Add(replay.IndexUpdate{SiteID: site, SessionID: visit, Day: now.Truncate(24 * time.Hour), At: now, Bytes: 1})
	}

	if err := eraseDeletedSites(ctx, pool, nil, now); err != nil {
		t.Fatal(err)
	}
	var erased int
	if err := pool.QueryRow(ctx, `select count(*) from sites where erased_at is not null`).Scan(&erased); err != nil || erased != 2 {
		t.Fatalf("%d projects are erased, %v; want 2", erased, err)
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	var writers sync.WaitGroup
	for _, run := range []func(context.Context) error{appWriter.Run, webWriter.Run, recordings.Run} {
		writers.Go(func() {
			if err := run(running); err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
	}
	tables := []string{"app_events", "app_issues", "app_hash_secrets", "events", "sessions", "replay_sessions"}
	rows := func(deleted bool) (counts []int) {
		t.Helper()
		for _, table := range tables {
			var n int
			if err := pool.QueryRow(ctx, `select count(*) from `+table+` where (site_id in (1,2))=$1`, deleted).Scan(&n); err != nil {
				t.Fatal(err)
			}
			counts = append(counts, n)
		}
		return counts
	}
	one := []int{1, 1, 1, 1, 1, 1}
	for end := time.Now().Add(20 * time.Second); !slices.Equal(rows(true), one) || !slices.Equal(rows(false), one); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%v: the writers stored %v and %v, want a row in each", tables, rows(true), rows(false))
		}
	}
	stop()
	writers.Wait()

	if err := eraseLeftovers(ctx, pool, disk, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := rows(true); !slices.Equal(got, make([]int, len(tables))) {
		t.Errorf("%v: %v rows of the erased projects are left", tables, got)
	}
	if got := rows(false); !slices.Equal(got, one) {
		t.Errorf("%v: %v rows of the other projects are left, want one each", tables, got)
	}
	for site, want := range map[string]int{"2": 0, "4": 1} {
		if files, err := disk.List(ctx, "replay/"+site+"/"); err != nil || len(files) != want {
			t.Errorf("project %s has %d files of recordings, %v; want %d", site, len(files), err, want)
		}
	}
}

// TestEraseSavedRecordings: a recording with several entries goes with its marks, and the
// other project keeps both.
func TestEraseSavedRecordings(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `delete from replay_saved; delete from replay_sessions;
		insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		select s,7,now()-n*interval '1 minute',now(),current_date,1,1,'recording'||s from generate_series(1,2) s, generate_series(1,5) n;
		insert into replay_saved(site_id,user_id,session_id) values (1,1,7),(1,2,7),(2,1,7)`); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, blobs, time.Now()); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := pool.QueryRow(ctx, `select (select string_agg(site_id::text,'' order by site_id) from replay_sessions)||' '||(select string_agg(site_id::text,'' order by site_id) from replay_saved)`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != "22222 2" {
		t.Errorf("entries and marks of projects %q, want only those of project 2", left)
	}
}
