package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// restoreDB is a migrated database of its own, with some data.
type restoreDB struct {
	t      *testing.T
	pool   *pgxpool.Pool
	schema string
	name   string
	dir    string
	rt     backupRuntime
}

func newRestoreDB(t *testing.T) *restoreDB {
	t.Helper()
	for _, client := range []string{"pg_dump", "pg_restore"} {
		if _, err := exec.LookPath(client); err != nil {
			t.Skip(client + " is not installed")
		}
	}
	pool, schema := testpg.New(t)
	d := &restoreDB{t: t, pool: pool, schema: schema, dir: t.TempDir(), rt: defaultBackupRuntime()}
	if err := pool.QueryRow(t.Context(), "select current_database()").Scan(&d.name); err != nil {
		t.Fatal(err)
	}
	if d.name != schema {
		t.Skip("this test needs a database of its own")
	}
	if err := db.EnsurePartitions(t.Context(), pool, time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	d.exec(`insert into orgs(id,name,slug) overriding system value values (1,'Backup','backup');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values (7,1,'restoretest1','Old','UTC',30,'app');
insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n) values (7,'2026-11-11',3,4,8,1,12000,0,0,0)`)
	return d
}

func (d *restoreDB) exec(sql string) {
	d.t.Helper()
	if _, err := d.pool.Exec(d.t.Context(), sql); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
}

func (d *restoreDB) text(sql string) string {
	d.t.Helper()
	var value *string
	if err := d.pool.QueryRow(d.t.Context(), sql).Scan(&value); err != nil {
		d.t.Fatalf("%s: %v", sql, err)
	}
	if value == nil {
		return ""
	}
	return *value
}

func (d *restoreDB) getenv(key string) string {
	if key != "SUPERMETRY_DATABASE_URL" {
		return os.Getenv(key)
	}
	u, err := url.Parse(os.Getenv("SUPERMETRY_TEST_DSN"))
	if err != nil {
		d.t.Fatal(err)
	}
	u.Path = "/" + d.name
	query := u.Query()
	query.Set("search_path", d.schema)
	u.RawQuery = query.Encode()
	return u.String()
}

func (d *restoreDB) backup() string {
	d.t.Helper()
	archive := filepath.Join(d.t.TempDir(), "backup.tar.gz")
	if err := backupCommand(d.t.Context(), []string{"--out", archive}, io.Discard, d.getenv); err != nil {
		d.t.Fatal(err)
	}
	return archive
}

func (d *restoreDB) restore(ctx context.Context, archive string) (string, error) {
	var output strings.Builder
	err := restoreCommandWithRuntime(ctx, []string{archive, "--yes"}, &output, d.getenv, d.rt)
	return output.String(), err
}

func (d *restoreDB) mustRestore(archive string) string {
	d.t.Helper()
	output, err := d.restore(d.t.Context(), archive)
	if err != nil || !strings.HasSuffix(output, "encrypted TOTP secrets.\n") {
		d.t.Fatalf("restore: %v\n%s", err, output)
	}
	return output
}

// state changes with every table, right and row that a restore touches.
func (d *restoreDB) state() string {
	return d.text(`select md5(string_agg(c.oid || c.relname || coalesce(c.relacl::text,''), ',' order by c.oid)) from pg_class c where relnamespace <> 'pg_toast'::regnamespace and c.oid > 16384`) +
		d.text(`select string_agg(s::text, ',' order by id) from sites s`) + d.text(`select string_agg(r::text, ',') from rollup_day r`)
}

// schemaDump leaves out what PostgreSQL writes differently after each restore of
// a CHECK constraint: the brackets around AND.
func (d *restoreDB) schemaDump() string {
	d.t.Helper()
	env, err := postgresEnvironment(d.getenv("SUPERMETRY_DATABASE_URL"))
	if err != nil {
		d.t.Fatal(err)
	}
	out, err := postgresCommand(d.t.Context(), "pg_dump", []string{"--schema-only", "--schema", d.schema}, env).Output()
	if err != nil {
		d.t.Fatal(err)
	}
	var lines []string
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, `\`) {
			continue
		}
		if strings.Contains(line, " CHECK (") {
			line = strings.NewReplacer("(", "", ")", "").Replace(line)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "")
}

func firstDifference(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(x), len(y)) {
		if x[i] != y[i] {
			return fmt.Sprintf("line %d: %q and %q", i, x[i], y[i])
		}
	}
	return fmt.Sprintf("%d and %d lines", len(x), len(y))
}

func TestBackupRestoreIntegration(t *testing.T) {
	d := newRestoreDB(t)
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := errors.Join(db.EnsureAppEventPartitions(t.Context(), d.pool, day, day.AddDate(0, 0, 1)), db.EnsureDailyPartitions(t.Context(), d.pool, "logs", day, day.AddDate(0, 0, 1))); err != nil {
		t.Fatal(err)
	}
	d.exec(`
insert into app_events(site_id,ts,received_at,event_id,kind,release) values (7,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z','bk1','error','1.0');
insert into app_event_bodies(site_id,ts,event_id,body,size) values (7,'2026-11-17T10:00:00Z','bk1','{"message":"tab\tline\n\\. end"}',22);
insert into logs(site_id,ts,rid,observed_at,severity,body,source) select 7,'2026-11-17T10:00:00Z',n,'2026-11-17T10:00:00Z',9,body,'otlp' from unnest(array[
  E'\\.\n' || repeat('long ',4000000), E'\\.', E'\n\\.\n', E'\\\\.\r\n\t\\N', E'\\N', '', E'a\\', E'COPY x (y) FROM stdin;\n\\restrict x\n-- Name: y; Type: ACL', E'\x01\x7f\u200b\U0001F600 \u00e4\u4e2d']) with ordinality t(body, n);
create schema other; create table other.t(value text); insert into other.t values ('old'); create table not_ours(id int primary key)`)
	before, long := d.schemaDump(), d.text("select string_agg(md5(body), ',' order by rid) from logs")
	archive := d.backup()
	d.exec(`update other.t set value = 'new'; delete from app_event_bodies; delete from logs; update sites set name = 'New';
create table rollup_day_later partition of rollup_day for values from ('2030-01-01') to ('2030-02-01')`)

	output := d.mustRestore(archive)
	for query, want := range map[string]string{
		"select name from sites":                                          "Old",
		"select body->>'message' from app_event_bodies":                   "tab\tline\n\\. end",
		"select string_agg(md5(body), ',' order by rid) from logs":        long,
		"select value from other.t":                                       "new",
		"select to_regclass('not_ours')::text":                            "not_ours",
		"select to_regclass('rollup_day_later')::text":                    "",
		"select count(*)::text from rollup_day":                           "1",
		"select nextval('orgs_id_seq')::text":                             "1",
		"select count(*)::text from pg_constraint where not convalidated": "0",
	} {
		if got := d.text(query); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
	if after := d.schemaDump(); after != before {
		t.Errorf("schema: %s", firstDifference(before, after))
	}
	if want := "does not belong to Supermetry: schema other, table not_ours"; strings.Count(output, want) != 2 {
		t.Errorf("want twice %q:\n%s", want, output)
	}
}

// A backup from before an update takes away the tables of the later migrations,
// so that these migrations can run again.
func TestRestoreOfAnOlderBackup(t *testing.T) {
	d := newRestoreDB(t)
	objects, err := db.OwnObjects()
	if err != nil {
		t.Fatal(err)
	}
	newest, since := "", 0
	for table, version := range objects.Tables {
		if version > since {
			newest, since = table, version
		}
	}
	d.exec(fmt.Sprintf("alter table %s rename to kept_table; create table kept_migrations as select * from schema_migrations; delete from schema_migrations where version >= %d", newest, since))
	archive := d.backup()
	d.exec(fmt.Sprintf("alter table kept_table rename to %s; insert into schema_migrations select * from kept_migrations where version >= %d; drop table kept_migrations; update sites set name = 'New'", newest, since))
	d.mustRestore(archive)
	if table, version, name := d.text("select to_regclass('"+newest+"')::text"), d.text("select max(version)::text from schema_migrations"), d.text("select name from sites"); table != "" || version >= fmt.Sprint(since) || name != "Old" {
		t.Fatalf("table %q, migration %s, site %s", table, version, name)
	}
}

func TestRestoreRefusesAndChangesNothing(t *testing.T) {
	grace := restoreSessionGrace
	restoreSessionGrace = 300 * time.Millisecond
	t.Cleanup(func() { restoreSessionGrace = grace })
	d := newRestoreDB(t)
	archive := d.backup()
	d.exec("insert into schema_migrations(version) values (99999)")
	unknown := d.backup()
	d.exec("delete from schema_migrations where version = 99999; delete from schema_migrations where version = 1")
	missing := d.backup()
	d.exec("insert into schema_migrations(version) values (1); update sites set name = 'New'")

	for _, tt := range []struct {
		name, archive, before, after string
		connect                      bool
		want                         []string
	}{
		{name: "newer database", before: "insert into schema_migrations(version) values (99998)", after: "delete from schema_migrations where version = 99998", want: []string{"99998"}},
		{name: "unknown migration in the backup", archive: unknown, want: []string{"newer than this binary"}},
		{name: "missing migration in the backup", archive: missing, want: []string{"migration 1 is missing"}},
		{name: "view", before: "create view other_view as select name from sites", after: "drop view other_view", want: []string{"view other_view depends on table sites"}},
		{name: "foreign key", before: "create table other_table(id int references sites)", after: "drop table other_table", want: []string{"on table other_table depends on table sites"}},
		{name: "connected", connect: true, want: []string{"still running", "supermetry from", "pg_terminate_backend"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d.t = t
			if tt.before != "" {
				d.exec(tt.before)
			}
			if tt.connect {
				config, err := pgx.ParseConfig(d.getenv("SUPERMETRY_DATABASE_URL"))
				if err != nil {
					t.Fatal(err)
				}
				config.RuntimeParams["application_name"] = "supermetry/scheduler"
				conn, err := pgx.ConnectConfig(t.Context(), config)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close(context.Background())
			}
			if tt.archive == "" {
				tt.archive = archive
			}
			before := d.state()
			output, err := d.restore(t.Context(), tt.archive)
			for _, want := range append(tt.want, "\nNothing was changed: the database is as it was before") {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("error %v, want %q\n%s", err, want, output)
				}
			}
			if d.state() != before {
				t.Error("the database was changed")
			}
			if tt.after != "" {
				d.exec(tt.after)
			}
		})
	}
	d.t = t
	d.mustRestore(archive)
}

func TestInterruptedRestoreChangesNothing(t *testing.T) {
	d := newRestoreDB(t)
	archive := d.backup()
	d.exec("update sites set name = 'New'")
	before := d.state()
	for name, script := range map[string]string{
		"pg_restore ends":                  `pg_restore "$@" | head -c 200000; exit 1`,
		"pg_restore ends without an error": `pg_restore "$@" | head -c 200000`,
		"a command fails":                  `pg_restore "$@"; echo 'select 1/0;'`,
		"an early command fails":           `echo 'select 1/0;'; echo '-- Name: x; Type: TABLE'; exec sleep 60`,
		"pg_restore is killed":             `pg_restore "$@" | head -c 200000; kill -9 $$`,
		"Ctrl+C":                           `pg_restore "$@" | head -c 200000; echo; exec sleep 60`,
		"connection lost":                  `echo "select pg_catalog.pg_terminate_backend(pg_catalog.pg_backend_pid());"; pg_restore "$@"`,
	} {
		started := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		d.rt.command = func(cmdCtx context.Context, executable string, args ...string) *exec.Cmd {
			if len(args) > 2 && args[1] == "--use-list" {
				if name == "Ctrl+C" {
					time.AfterFunc(2*time.Second, cancel)
				}
				cmd := exec.CommandContext(cmdCtx, "sh", append([]string{"-c", script, "sh"}, args...)...)
				cmd.WaitDelay = time.Second
				return cmd
			}
			return exec.CommandContext(cmdCtx, executable, args...)
		}
		output, err := d.restore(ctx, archive)
		cancel()
		if err == nil || !strings.HasSuffix(err.Error(), "Nothing was changed: the database is as it was before") || strings.Contains(output, "completed") {
			t.Errorf("%s: %v\n%s", name, err, output)
		}
		// The error ends pg_restore, which would go on for a minute.
		if name == "an early command fails" && (time.Since(started) > 30*time.Second || err != nil && !strings.Contains(err.Error(), "division by zero")) {
			t.Errorf("%s: %v after %s", name, err, time.Since(started))
		}
		if name == "connection lost" && err != nil && !strings.Contains(err.Error(), "the connection to the database was lost") {
			t.Errorf("%s: %v", name, err)
		}
		// Only a signal from outside is a reason.
		if err != nil && strings.Contains(err.Error(), "signal: killed") != (name == "pg_restore is killed") {
			t.Errorf("%s: %v", name, err)
		}
		if d.state() != before {
			t.Errorf("%s: the database was changed", name)
		}
	}
}

func TestRestoreIntoAnEmptyDatabase(t *testing.T) {
	d := newRestoreDB(t)
	archive, want := d.backup(), d.schemaDump()
	d.exec("drop schema " + pgx.Identifier{d.schema}.Sanitize() + " cascade; drop extension pg_trgm; create schema " + pgx.Identifier{d.schema}.Sanitize())
	d.exec("create table users(name text); insert into users values ('not ours')")
	if _, err := d.restore(t.Context(), archive); err == nil || !strings.Contains(err.Error(), "with names that the backup needs: users.") || d.text("select name from users") != "not ours" {
		t.Fatalf("a table with a needed name: %v", err)
	}
	d.exec("drop table users")
	d.mustRestore(archive)
	if got := d.schemaDump(); got != want {
		t.Errorf("schema: %s", firstDifference(want, got))
	}
}

// Other programs number their migrations 1, 2, 3 too.
func TestRestoreLeavesTheDatabaseOfAnotherProgramAlone(t *testing.T) {
	d := newRestoreDB(t)
	archive := d.backup()
	schema := pgx.Identifier{d.schema}.Sanitize()
	for name, tt := range map[string]struct{ setup, want string }{
		"same numbers":              {"insert into schema_migrations select generate_series(1,12)", "not the tables of Supermetry"},
		"all numbers":               {"insert into schema_migrations select version from unnest(array[" + d.text("select string_agg(version::text, ',') from schema_migrations") + "]) version", "not the tables of Supermetry"},
		"a gap":                     {"insert into schema_migrations values (1),(3)", "without number 2"},
		"one number":                {"insert into schema_migrations values (12)", "without number"},
		"only the first number":     {"insert into schema_migrations values (1)", "only the first migration"},
		"golang-migrate":            {"alter table schema_migrations alter version type bigint, add dirty boolean; insert into schema_migrations values (1, false)", "only the first migration"},
		"an empty list":             {"select 1", "an empty list of migrations"},
		"a name that is not a list": {"alter table schema_migrations rename column version to name", "with names that the backup needs"},
	} {
		d.exec("drop schema " + schema + " cascade; create schema " + schema + `; create table schema_migrations(version int); create table users(id int, name text);
insert into users values (1, 'theirs'); create table invitations(id int); ` + tt.setup)
		before := d.text("select md5(string_agg(c.oid || c.relname, ',' order by c.oid)) from pg_class c where c.oid > 16384")
		output, err := d.restore(t.Context(), archive)
		if err == nil || !strings.Contains(err.Error(), tt.want) || strings.Contains(strings.ToLower(err.Error()+output), "delete") || !strings.HasSuffix(err.Error(), "Nothing was changed: the database is as it was before") {
			t.Errorf("%s: %v\n%s", name, err, output)
		}
		if d.text("select md5(string_agg(c.oid || c.relname, ',' order by c.oid)) from pg_class c where c.oid > 16384") != before || d.text("select name from users") != "theirs" {
			t.Errorf("%s: the database was changed", name)
		}
	}
}

// A database with the data of someone else is not empty: it does not get a part of
// a backup, and nobody is told to delete it.
func TestRestoreInStepsOnlyIntoAnEmptyDatabase(t *testing.T) {
	d := newRestoreDB(t)
	archive, schema := d.backup(), pgx.Identifier{d.schema}.Sanitize()
	d.rt.replace = func(ctx context.Context, dsn string, plan restorePlan, output io.Writer) error {
		plan.locks = 50_000_000
		return replaceDatabase(ctx, dsn, plan, output)
	}
	d.exec("drop schema " + schema + " cascade; create schema " + schema + "; create schema shop")
	for _, tt := range []struct{ kind, name, rest string }{
		{"table", "shop.orders", "(id int)"},
		{"view", "shop.orders", " as select 1 id"},
		{"materialized view", "shop.orders", " as select 1 id"},
		{"sequence", "shop.orders", ""},
		{"table", schema + ".customers", "(id int)"},
	} {
		d.exec("create " + tt.kind + " " + tt.name + tt.rest)
		output, err := d.restore(t.Context(), archive)
		if err == nil || !strings.Contains(err.Error(), "1. Restore into a new, empty database") || !strings.Contains(err.Error(), "2. Or raise the setting") || strings.Contains(strings.ToLower(err.Error()+output), "delete") {
			t.Errorf("%s %s: %v\n%s", tt.kind, tt.name, err, output)
		}
		if tables := d.text("select count(*)::text from pg_class where relnamespace = '" + schema + "'::regnamespace and relname <> 'customers'"); tables != "0" {
			t.Errorf("%s %s: %s new relations", tt.kind, tt.name, tables)
		}
		d.exec("drop " + tt.kind + " " + tt.name)
	}
}

// Without enough locks for one transaction, an empty database gets the backup in
// steps. An unfinished one is named, not taken for a complete one.
func TestRestoreInSteps(t *testing.T) {
	d := newRestoreDB(t)
	reader := d.name + "_reader"
	d.exec("create role " + reader)
	t.Cleanup(func() {
		_, _ = d.pool.Exec(context.Background(), "drop owned by "+reader)
		_, _ = d.pool.Exec(context.Background(), "drop role if exists "+reader)
	})
	d.exec("grant select on sites to " + reader)
	archive, want := d.backup(), d.schemaDump()
	empty := func() {
		schema := pgx.Identifier{d.schema}.Sanitize()
		d.exec("drop schema " + schema + " cascade; create schema " + schema + "; alter default privileges in schema " + schema + " grant select on tables to " + reader)
	}
	d.rt.replace = func(ctx context.Context, dsn string, plan restorePlan, output io.Writer) error {
		plan.locks = 50_000_000
		return replaceDatabase(ctx, dsn, plan, output)
	}
	command := d.rt.command
	for name, script := range map[string]string{
		"pg_restore ends":  `pg_restore "$@" | head -c 400000; exit 1`,
		"the last command": `pg_restore "$@"; echo 'select 1/0;'`,
		"Ctrl+C":           `pg_restore "$@" | head -c 400000; echo; exec sleep 60`,
	} {
		empty()
		ctx, cancel := context.WithCancel(t.Context())
		d.rt.command = func(cmdCtx context.Context, executable string, args ...string) *exec.Cmd {
			if len(args) > 2 && args[1] == "--use-list" {
				if name == "Ctrl+C" {
					time.AfterFunc(3*time.Second, cancel)
				}
				cmd := exec.CommandContext(cmdCtx, "sh", append([]string{"-c", script, "sh"}, args...)...)
				cmd.WaitDelay = time.Second
				return cmd
			}
			return exec.CommandContext(cmdCtx, executable, args...)
		}
		output, err := d.restore(ctx, archive)
		cancel()
		if err == nil || !strings.HasSuffix(err.Error(), errRestoreIncomplete.Error()) || strings.Contains(err.Error(), "Nothing was changed") || strings.Contains(output, "completed") {
			t.Errorf("%s: %v\n%s", name, err, output)
		}
		if rows := d.text("select count(*)::text from schema_migrations"); rows != "0" {
			t.Errorf("%s: the unfinished database has %s migrations", name, rows)
		}
		if readable := d.text("select string_agg(relname, ',') from pg_class where relnamespace = '" + d.schema + "'::regnamespace and relkind in ('r','p') and has_table_privilege('" + reader + "', oid, 'select')"); readable != "" {
			t.Errorf("%s: the other role can read %s", name, readable)
		}
		if err := db.Migrate(t.Context(), d.pool); err == nil {
			t.Errorf("%s: Supermetry takes the unfinished database", name)
		}
		if _, err := d.restore(t.Context(), archive); err == nil || !strings.Contains(err.Error(), "an empty list of migrations") {
			t.Errorf("%s: a second restore into it: %v", name, err)
		}
	}
	d.rt.command = command
	empty()
	if output := d.mustRestore(archive); !strings.Contains(output, "in steps") {
		t.Errorf("not in steps:\n%s", output)
	}
	d.exec("alter default privileges in schema " + d.schema + " revoke select on tables from " + reader)
	if got := d.schemaDump(); got != want {
		t.Errorf("schema: %s", firstDifference(want, got))
	}
	if name := d.text("select name from sites"); name != "Old" {
		t.Errorf("site %q", name)
	}
}

// Other roles have the rights that the backup says, no more and no fewer.
func TestRestoreKeepsTheRightsOfOtherRoles(t *testing.T) {
	d := newRestoreDB(t)
	reader, late, gone := d.name+"_reader", d.name+"_late", d.name+"_gone"
	for _, role := range []string{reader, late, gone} {
		d.exec("create role " + role)
		t.Cleanup(func() {
			_, _ = d.pool.Exec(context.Background(), "drop owned by "+role)
			_, _ = d.pool.Exec(context.Background(), "drop role if exists "+role)
		})
	}
	d.exec("grant select on sites, events to " + reader + "; grant select (name) on orgs to " + reader + "; grant usage on sequence goals_id_seq to " + reader + "; grant select on goals to " + reader + ", " + gone)
	want := d.schemaDump()
	archive := d.backup()
	d.exec("revoke select on goals from " + reader + ", " + gone + "; drop owned by " + gone + "; drop role " + gone + "; grant insert on users to " + late +
		"; alter default privileges in schema " + d.schema + " grant select on tables to " + late)

	output := d.mustRestore(archive)
	for _, line := range []string{
		"No longer there after the restore; add it again if you still need it:\n  right INSERT on users for role " + late + "\n",
		"There again from the backup; remove it if it is no longer wanted:\n  right SELECT on goals for role " + reader + "\n",
		"Rights in the backup that this server could not give:\n  GRANT SELECT ON TABLE " + d.schema + ".goals TO " + gone + ";",
	} {
		if !strings.Contains(output, line) {
			t.Errorf("want %q in:\n%s", line, output)
		}
	}
	d.exec("alter default privileges in schema " + d.schema + " revoke select on tables from " + late + "; create role " + gone + "; grant select on goals to " + gone)
	if got := d.schemaDump(); got != want {
		t.Errorf("rights: %s", firstDifference(want, got))
	}
}

// A right that a role has passed on stays, also when that role is gone.
func TestRestoreOfARightFromAMissingRole(t *testing.T) {
	d := newRestoreDB(t)
	reader, granter := d.name+"_reader", d.name+"_granter"
	for _, role := range []string{reader, granter} {
		d.exec("create role " + role)
		t.Cleanup(func() {
			_, _ = d.pool.Exec(context.Background(), "drop owned by "+role+" cascade")
			_, _ = d.pool.Exec(context.Background(), "drop role if exists "+role)
		})
	}
	d.exec("grant usage on schema " + d.schema + " to " + granter + "; grant select on sites to " + granter + " with grant option; set role " + granter +
		"; grant select on " + d.schema + ".sites to " + reader + "; reset role")
	archive := d.backup()
	d.exec("drop owned by " + granter + " cascade; drop role " + granter)
	output := d.mustRestore(archive)
	if !strings.Contains(output, "GRANT SELECT ON TABLE "+d.schema+".sites TO "+granter) || strings.Contains(output, "SESSION AUTHORIZATION") {
		t.Errorf("rights named:\n%s", output)
	}
	if d.text("select has_table_privilege('"+reader+"', 'sites', 'select')::text") != "true" {
		t.Error("the other role cannot read sites any more")
	}
}

// The plan needs more locks than any server has, so this and TestRestoreInSteps do
// not depend on the setting of the test server.
func TestRestoreRefusesTooFewLocks(t *testing.T) {
	d := newRestoreDB(t)
	before := d.state()
	objects, err := db.OwnObjects()
	if err != nil {
		t.Fatal(err)
	}
	plan := restorePlan{schema: d.schema, objects: objects, locks: 50_000_000}
	err = replaceDatabase(t.Context(), d.getenv("SUPERMETRY_DATABASE_URL"), plan, io.Discard)
	for _, part := range []string{"it needs about ", "1. Restore into a new, empty database", "2. Or raise the setting", "ALTER SYSTEM SET max_locks_per_transaction = "} {
		if err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("want %q in: %v", part, err)
		}
	}
	if d.state() != before {
		t.Error("the database was changed")
	}
}

// The estimate must be enough, or a restore fails after a long load.
func TestRestoreLockEstimate(t *testing.T) {
	d := newRestoreDB(t)
	pgRestore, err := exec.LookPath("pg_restore")
	if err != nil {
		t.Fatal(err)
	}
	pgEnv, err := postgresEnvironment(d.getenv("SUPERMETRY_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	_, dump, err := extractBackupArchive(d.backup())
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dump)
	plan, err := readRestorePlan(t.Context(), d.rt, pgRestore, dump, d.schema, pgEnv)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(t.Context(), d.getenv("SUPERMETRY_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	r := &restore{conn: conn, plan: plan, output: io.Discard}
	if _, err := conn.Exec(t.Context(), "begin"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(conn.QueryRow(t.Context(), "select current_setting('server_version_num')::int").Scan(&r.version), r.inspect(t.Context())); err != nil {
		t.Fatal(err)
	}
	needed := r.locks
	if err := errors.Join(r.drop(t.Context()), r.createExtension(t.Context()), plan.load(t.Context(), func(commands io.Reader) error { return r.load(t.Context(), commands) })); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := conn.QueryRow(t.Context(), `select count(distinct (locktype, database, relation, classid, objid, objsubid, virtualxid, transactionid::text)) from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held > needed || needed > held*6/5 {
		t.Errorf("estimated %d locks, held %d", needed, held)
	}
}

func TestCopyRowsEndAtTheEndOfTheirTable(t *testing.T) {
	long := strings.Repeat("x", 100)
	rows := &copyRows{lines: bufio.NewReaderSize(strings.NewReader("a\t\\\\.\n"+long+"\\.\n\\.x\n\\.\nSELECT 1;\n"), 16), start: true}
	got, err := io.ReadAll(rows)
	if err != nil || string(got) != "a\t\\\\.\n"+long+"\\.\n\\.x\n" {
		t.Fatalf("rows %q, error %v", got, err)
	}
	if rest, _ := io.ReadAll(rows.lines); string(rest) != "SELECT 1;\n" {
		t.Fatalf("rest %q", rest)
	}
	if _, err := io.ReadAll(&copyRows{lines: bufio.NewReader(strings.NewReader("a\n")), start: true}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("rows without an end: %v", err)
	}
}

// The rows of a backup are passed on as they are, in the encoding that it names.
func TestRestoreKeepsTheEncodingOfTheBackup(t *testing.T) {
	d := newRestoreDB(t)
	d.exec("update sites set name = 'Zoë – 中'")
	utf8 := d.backup()
	d.exec("update sites set name = 'Café Zoë'")
	encode := func(encoding string) func(context.Context, string, ...string) *exec.Cmd {
		return func(ctx context.Context, executable string, args ...string) *exec.Cmd {
			if filepath.Base(executable) == "pg_dump" && args[0] != "--version" {
				args = append([]string{"--encoding", encoding}, args...)
			}
			return exec.CommandContext(ctx, executable, args...)
		}
	}
	archive := filepath.Join(d.dir, "latin1.tar.gz")
	rt := d.rt
	rt.command = encode("LATIN1")
	if err := backupCommandWithRuntime(t.Context(), []string{"--out", archive}, io.Discard, d.getenv, rt); err != nil {
		t.Fatal(err)
	}
	d.exec("update sites set name = 'New'")
	d.mustRestore(archive)
	if got := d.text("select name from sites"); got != "Café Zoë" {
		t.Errorf("from LATIN1: %q", got)
	}
	d.mustRestore(utf8)
	if got := d.text("select name from sites"); got != "Zoë – 中" {
		t.Errorf("from UTF8: %q", got)
	}

	// Bytes that are no text in the encoding of the backup.
	before := d.state()
	d.rt.command = func(ctx context.Context, executable string, args ...string) *exec.Cmd {
		if len(args) > 2 && args[1] == "--use-list" {
			return exec.CommandContext(ctx, "sh", append([]string{"-c", `pg_restore "$@" | LC_ALL=C sed "s/Caf/$(printf '\377\376')/; s/restoretest1/$(printf '\377')estoretest/"`, "sh"}, args...)...)
		}
		return exec.CommandContext(ctx, executable, args...)
	}
	if _, err := d.restore(t.Context(), utf8); err == nil || !strings.Contains(err.Error(), "invalid byte sequence") || d.state() != before {
		t.Errorf("broken text: %v", err)
	}
}

// A day whose totals are final stays so after each way to restore, also after one from a
// backup that is older than the rule, once the migrations have run.
func TestRestoreKeepsFinalTotals(t *testing.T) {
	d := newRestoreDB(t)
	d.exec(`insert into day_close(site_id,day,status,version,detail_removed_at) values (7,'2026-11-11','done',3,'2026-12-20T00:00:00Z'), (7,'2026-11-12','done',1,null);
insert into dirty_day(site_id,day,reason) values (7,'2026-11-12','late_event')`)
	const days = `select string_agg(day || ' v' || version || ' ' || (detail_removed_at is not null), ', ' order by day) || '; again: ' || (select string_agg(day::text, ',') from dirty_day) from day_close`
	want := "2026-11-11 v3 true, 2026-11-12 v1 false; again: 2026-11-12"
	const paused = `select coalesce(pause_reason,'') from detail_removal_state`
	check := func(name string) {
		t.Helper()
		if got := d.text(paused); name != "before" && name != "from an older backup" && got != "restored" {
			t.Errorf("%s: the removal of single visits is not paused: %q", name, got)
		}
		if got := d.text(days); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
		if _, err := d.pool.Exec(t.Context(), `update day_close set version=version+1 where day='2026-11-11'`); err == nil || !strings.Contains(err.Error(), "are final") {
			t.Errorf("%s: a rebuild of the final day: %v", name, err)
		}
		d.exec(`insert into dirty_day(site_id,day,reason) values (7,'2026-11-11','late_event')`)
		if got := d.text(days); got != want {
			t.Errorf("%s, after a late event: %q, want %q", name, got, want)
		}
	}
	schema := pgx.Identifier{d.schema}.Sanitize()
	empty := func() { d.exec("drop schema " + schema + " cascade; create schema " + schema) }
	check("before")
	archive := d.backup()
	d.exec(`alter table day_close disable trigger user; update day_close set detail_removed_at=null, version=9`)
	d.mustRestore(archive)
	check("into the database in use")
	empty()
	d.mustRestore(archive)
	check("into an empty database")
	empty()
	d.rt.replace = func(ctx context.Context, dsn string, plan restorePlan, output io.Writer) error {
		plan.locks = 50_000_000
		return replaceDatabase(ctx, dsn, plan, output)
	}
	if output := d.mustRestore(archive); !strings.Contains(output, "in steps") {
		t.Errorf("not in steps:\n%s", output)
	}
	check("in steps")

	d.rt.replace = defaultBackupRuntime().replace
	d.exec(`drop trigger day_close_keep_totals on day_close; drop trigger dirty_day_skip_final on dirty_day;
drop function day_close_keep_totals(); drop function dirty_day_skip_final();
alter table day_close drop column detail_removed_at; drop table detail_removal_counted, detail_removal_day_kept, detail_removal_day, detail_removal, detail_removal_state, server_signs, server_state;
drop trigger sites_detail_removal_since on sites; drop function sites_detail_removal_since();
alter table sites drop constraint sites_detail_retention_demo_check, drop column detail_retention, drop column detail_removal_since;
alter table app_ingest_keys drop column ingest_key;
alter table app_saved_views drop column sort;
delete from schema_migrations where version >= 355`)
	older := d.backup()
	empty()
	if err := db.Migrate(t.Context(), d.pool); err != nil {
		t.Fatal(err)
	}
	d.mustRestore(older)
	if err := db.Migrate(t.Context(), d.pool); err != nil {
		t.Fatalf("migrations after an older backup: %v", err)
	}
	d.exec(`update day_close set detail_removed_at=now() where day='2026-11-11'`)
	check("from an older backup")
}

// The records of marked days come back on a server in any time zone. The 7 days before a
// deletion are 168 hours, which are not 7 days of a calendar when the clocks change.
func TestRestoreMarkedDaysInAnotherTimeZone(t *testing.T) {
	for _, zone := range []string{"Europe/Berlin", "America/New_York"} {
		t.Run(zone, func(t *testing.T) {
			d := newRestoreDB(t)
			d.exec(`insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,version,program,checksum,marked_with,own_day)
select 7, at::date, at, 'job', at+interval '168 hours', 1, 'test', '1:', '{}', true from generate_series(timestamptz '2026-10-15 12:00Z', '2026-11-15 12:00Z', '24 hours') at`)
			const records = `select count(*)||' '||extract(epoch from min(marked_at))||' '||extract(epoch from max(due_at)) from detail_removal_day`
			want := d.text(records)
			archive := d.backup()
			d.exec(`alter database ` + pgx.Identifier{d.name}.Sanitize() + ` set timezone to '` + zone + `'`)
			d.mustRestore(archive)
			if got := d.text(records); got != want {
				t.Errorf("records after the restore: %q, want %q", got, want)
			}
		})
	}
}
