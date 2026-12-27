package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/detailremoval"
)

// A connection that has just been closed is visible for a moment longer.
var restoreSessionGrace = 10 * time.Second

const (
	restoreApplicationName = "supermetry restore"
	restoreCommitCheck     = time.Minute
	// Locks on catalogs and shared objects, and a margin.
	restoreOtherLocks = 400
	// Entries of the backup in one step, if there are not enough locks for all.
	restoreStep = 200
)

// errRestoreIncomplete means that a restore in steps has stopped after the first.
var errRestoreIncomplete = errors.New("the database, which was empty before, now has only a part of the backup. " +
	"Do not use it: delete it, create a new, empty one and restore again")

// errRestoreUnclear means that the connection was lost while the database
// finished, and that it does not answer whether it did.
var errRestoreUnclear = errors.New("the connection was lost at the last step, and the database does not answer")

type restore struct {
	conn   *pgx.Conn
	plan   restorePlan
	output io.Writer

	applied  map[int]bool // migrations in the target database
	tables   []uint32     // Supermetry's own ones there, with their partitions
	version  int
	locks    int      // that the restore needs, at most
	replaced bool     // the database had tables of Supermetry
	steps    bool     // the database is empty and gets the backup in more than one transaction
	partial  bool     // the first of them is in the database
	lost     []string // rights in the backup that this server cannot give
}

// replaceDatabase replaces Supermetry's own objects by those of the backup in one
// transaction. It drops nothing else, and nothing that something else depends on.
// Only a database without Supermetry's tables may get the backup in steps.
func replaceDatabase(ctx context.Context, dsn string, plan restorePlan, output io.Writer) (err error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return errors.New("target database is not reachable")
	}
	config.ConnConfig.RuntimeParams["application_name"] = restoreApplicationName
	// When this command ends early, the server ends its work at once, too.
	config.ConnConfig.BuildContextWatcherHandler = func(conn *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: conn, DeadlineDelay: 5 * time.Second}
	}
	conn, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		return errors.New("target database is not reachable")
	}
	defer func() {
		// Closing also rolls back.
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	r := &restore{conn: conn, plan: plan, output: output}
	defer func() {
		if err != nil && r.partial {
			err = fmt.Errorf("%w\n%w", err, errRestoreIncomplete)
		}
	}()
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&r.version); err != nil {
		return fmt.Errorf("read the PostgreSQL version: %w", err)
	}
	if err := r.refuseWhileRunning(ctx); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `begin; set local statement_timeout = 0; set local idle_in_transaction_session_timeout = 0; set local lock_timeout = '30s'`); err != nil {
		return fmt.Errorf("begin the restore: %w", err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_xact_lock(hashtext('supermetry:migrate:' || current_schema()))`); err != nil {
		return r.explain(ctx, err, "wait for another Supermetry process that changes the database")
	}
	if err := r.inspect(ctx); err != nil {
		return err
	}
	r.replaced = len(r.tables) > 0
	before, err := r.extras(ctx)
	if err != nil {
		return err
	}
	owners, err := r.otherOwners(ctx)
	if err != nil {
		return err
	}
	if err := r.drop(ctx); err != nil {
		return err
	}
	if err := r.createExtension(ctx); err != nil {
		return err
	}
	if err := plan.load(ctx, func(commands io.Reader) error { return r.load(ctx, commands) }); err != nil {
		return r.explain(ctx, err, "load the backup")
	}
	if _, err := conn.Exec(ctx, `set client_encoding = 'UTF8'`); err != nil { // the backup sets its own
		return fmt.Errorf("finish the restore: %w", err)
	}
	var loaded int
	if err := conn.QueryRow(ctx, `select count(*) from `+pgx.Identifier{plan.schema, "schema_migrations"}.Sanitize()).Scan(&loaded); err != nil || loaded != len(plan.versions) {
		return errors.Join(errors.New("the backup was not loaded completely"), err)
	}
	// Together with the list of migrations, without which no server uses the database.
	if err := detailremoval.PauseRestored(ctx, conn, plan.schema); err != nil {
		return err
	}
	after, err := r.extras(ctx)
	if err != nil {
		return err
	}
	if err := r.commit(ctx, config.ConnConfig); err != nil {
		return err
	}
	r.report(before, after, owners)
	return nil
}

// sessions describes other connections to the database, one line for each host and
// program, so that a person finds what is behind them.
func (r *restore) sessions(ctx context.Context, where string) (lines []string, pids []int32, err error) {
	rows, err := r.conn.Query(ctx, `
select coalesce(nullif(split_part(application_name, '/', 1), ''), 'a program without a name') || ' from ' || coalesce('address ' || host(client_addr), 'this server or an unknown address')
    || ': connections: ' || count(*) || ', last active ' || coalesce(date_trunc('second', min(now() - state_change))::text || ' ago', 'at an unknown time')
    || ', PostgreSQL processes ' || string_agg(pid::text, ', ' order by pid), array_agg(pid order by pid)
from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and `+where+`
group by split_part(application_name, '/', 1), client_addr order by 1`)
	if err != nil {
		return nil, nil, fmt.Errorf("list the connections to the database: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		var some []int32
		if err := rows.Scan(&line, &some); err != nil {
			return nil, nil, err
		}
		lines, pids = append(lines, "  "+line), append(pids, some...)
	}
	return lines, pids, rows.Err()
}

func (r *restore) refuseWhileRunning(ctx context.Context) error {
	for deadline := time.Now().Add(restoreSessionGrace); ; {
		lines, pids, err := r.sessions(ctx, `application_name ~ '^supermetry($|[ /])'`)
		if err != nil || len(lines) == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Supermetry is still running on this database, or another restore. Stop it on every server that uses this database:\n%s\n"+
				"If a server in this list does not exist any more, for example after a crash, end its connections as the database user and run the restore again:\n"+
				"  SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid IN (%s);", strings.Join(lines, "\n"), strings.Trim(strings.ReplaceAll(fmt.Sprint(pids), " ", ", "), "[]"))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// inspect finds what the restore would replace, and refuses what it must not.
func (r *restore) inspect(ctx context.Context) error {
	r.applied = map[int]bool{}
	var kind string
	err := r.conn.QueryRow(ctx, `select format_type(a.atttypid, null) from pg_attribute a join pg_class c on c.oid = a.attrelid
where c.relnamespace = $1::text::regnamespace and c.relname = 'schema_migrations' and c.relkind = 'r' and a.attname = 'version' and not a.attisdropped`, quoteIfNeeded(r.plan.schema)).Scan(&kind)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("look for Supermetry's tables: %w", err)
	}
	if kind == "integer" || kind == "bigint" {
		rows, err := r.conn.Query(ctx, `select version::int from `+pgx.Identifier{r.plan.schema, "schema_migrations"}.Sanitize()+` order by 1`)
		if err != nil {
			return fmt.Errorf("read the migrations of the database: %w", err)
		}
		versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return fmt.Errorf("read the migrations of the database: %w", err)
		}
		for _, version := range versions {
			if !r.plan.objects.Versions[version] {
				latest, _ := db.LatestMigrationVersion()
				return fmt.Errorf("the database was used by a newer version of Supermetry: it has migration %d, which this program does not know (its latest is %d). "+
					"Use the newer program, or restore into an empty database", version, latest)
			}
			r.applied[version] = true
		}
		if len(versions) == 0 {
			return errors.New("the database has an empty list of migrations, as after a restore that did not finish. Restore into a new, empty database")
		}
	}
	if err := r.refuseOtherProgram(ctx); err != nil {
		return err
	}
	if err := r.findTables(ctx); err != nil {
		return err
	}
	if err := r.refuseConflicts(ctx); err != nil {
		return err
	}
	return r.checkLocks(ctx)
}

// refuseOtherProgram makes sure that the list of migrations is Supermetry's. Other
// programs number theirs 1, 2, 3 too, and may have a table of the same name.
func (r *restore) refuseOtherProgram(ctx context.Context) error {
	if len(r.applied) == 0 {
		return nil
	}
	const advice = "Nothing in it is replaced. Restore into a new, empty database"
	latest := slices.Max(slices.Collect(maps.Keys(r.applied)))
	if latest == 1 {
		// Migration 1 makes only the list itself, so there is no table to look for.
		return errors.New("the database has a list with only the first migration. No release of Supermetry leaves that, so it belongs to another program or is not complete. " + advice)
	}
	for version := range r.plan.objects.Versions {
		if version < latest && !r.applied[version] {
			return fmt.Errorf("the database has a list of migrations up to %d without number %d, so it belongs to another program or is not complete. "+advice, latest, version)
		}
	}
	names := []string{}
	for name, version := range r.plan.objects.Tables {
		if r.applied[version] {
			names = append(names, name)
		}
	}
	rows, err := r.conn.Query(ctx, `select name from unnest($2::text[]) name where not exists (select 1 from pg_class c
where c.relnamespace = $1::text::regnamespace and c.relname = name and c.relkind in ('r','p')) order by 1`, quoteIfNeeded(r.plan.schema), names)
	if err != nil {
		return fmt.Errorf("look for Supermetry's tables: %w", err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("look for Supermetry's tables: %w", err)
	}
	if len(missing) > 0 {
		return fmt.Errorf("the database has a list of migrations, but not the tables of Supermetry that belong to it (missing: %s), so it belongs to another program or is not complete. "+advice, shortList(missing, 5))
	}
	return nil
}

// others names the tables, views and sequences of the whole database that are not
// Supermetry's and not part of an extension.
func (r *restore) others(ctx context.Context) ([]string, error) {
	rows, err := r.conn.Query(ctx, `
select n.nspname || '.' || c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
where c.relkind in ('r','p','v','m','f','S') and not c.relispartition and n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and not c.oid = any($1)
  and not exists (select 1 from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid
    and (d.deptype = 'e' or c.relkind = 'S' and d.refclassid = 'pg_class'::regclass and d.deptype in ('a','i')))
order by 1`, r.tables)
	if err != nil {
		return nil, fmt.Errorf("look for other tables: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("look for other tables: %w", err)
	}
	return names, nil
}

// findTables lists the tables of the applied migrations and their partitions.
func (r *restore) findTables(ctx context.Context) error {
	var names []string
	for name, version := range r.plan.objects.Tables {
		if r.applied[version] {
			names = append(names, name)
		}
	}
	rows, err := r.conn.Query(ctx, `
with recursive own(oid) as (
  select oid from pg_catalog.pg_class where relnamespace = $1::text::regnamespace and relkind in ('r','p') and not relispartition and relname = any($2)
  union
  select c.oid from own join pg_catalog.pg_inherits i on i.inhparent = own.oid join pg_catalog.pg_class c on c.oid = i.inhrelid and c.relispartition
) select oid from own`, quoteIfNeeded(r.plan.schema), names)
	if err == nil {
		r.tables, err = pgx.CollectRows(rows, pgx.RowTo[uint32])
	}
	if err != nil {
		return fmt.Errorf("list Supermetry's tables: %w", err)
	}
	return nil
}

// refuseConflicts names what has a name that the backup needs, but does not
// belong to Supermetry.
func (r *restore) refuseConflicts(ctx context.Context) error {
	rows, err := r.conn.Query(ctx, `
select c.relname::text from pg_class c
where c.relnamespace = $1::text::regnamespace and c.relname = any($2) and not c.oid = any($3)
  and not exists (select 1 from pg_index i where i.indexrelid = c.oid and i.indrelid = any($3))
  and not exists (select 1 from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.refclassid = 'pg_class'::regclass
    and d.refobjid = any($3) and d.deptype in ('a','i') and c.relkind = 'S')
order by 1`, quoteIfNeeded(r.plan.schema), r.plan.relations, r.tables)
	if err != nil {
		return fmt.Errorf("look for other tables: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("look for other tables: %w", err)
	}
	if len(names) > 0 {
		return fmt.Errorf("the database has tables, indexes or sequences that Supermetry has not created there, with names that the backup needs: %s. "+
			"Restore into an empty database, or rename them", shortList(names, 10))
	}
	return nil
}

// checkLocks compares the locks for the whole restore with those that the server
// can keep. PostgreSQL locks each object that is dropped or created until the end
// of the transaction. If there are too few, an empty database gets the backup in
// steps, because it has nothing to lose, and any other is refused, also one that
// has only tables of someone else.
func (r *restore) checkLocks(ctx context.Context) error {
	workers := "autovacuum_max_workers"
	if r.version >= 180000 {
		workers = "autovacuum_worker_slots"
	}
	var drops, used, perTransaction, transactions int
	err := r.conn.QueryRow(ctx, `
with recursive own(classid, objid) as (
  select 'pg_class'::regclass::oid, unnest($1::oid[])
  union
  select d.classid, d.objid from own join pg_depend d on d.refclassid = own.classid and d.refobjid = own.objid and d.deptype in ('a','i','P','S')
)
select (select count(*) from own), (select count(*) from pg_locks where not fastpath and pid <> pg_backend_pid()),
  current_setting('max_locks_per_transaction')::int,
  current_setting('max_connections')::int + current_setting('max_prepared_transactions')::int + current_setting('max_worker_processes')::int
    + current_setting('max_wal_senders')::int + current_setting($2)::int`, r.tables, workers).Scan(&drops, &used, &perTransaction, &transactions)
	if err != nil {
		return fmt.Errorf("count the needed locks: %w", err)
	}
	needed := drops + r.plan.locks + restoreOtherLocks
	r.locks = needed
	if needed+used <= perTransaction*transactions {
		return nil
	}
	others, err := r.others(ctx)
	if err != nil {
		return err
	}
	if len(r.tables) == 0 && len(others) == 0 {
		// The lock for the transaction would end with the first step.
		if _, err := r.conn.Exec(ctx, `select pg_advisory_lock(hashtext('supermetry:migrate:' || current_schema()))`); err != nil {
			return r.explain(ctx, err, "wait for another Supermetry process that changes the database")
		}
		r.steps = true
		fmt.Fprintln(r.output, "The database is empty and gets the backup in steps, because PostgreSQL cannot keep enough locks for all of it at once. Do not start Supermetry before the end.")
		return nil
	}
	setting := (needed+used)*5/4/transactions + 1 // the database grows until the next restore
	setting = (setting + 63) / 64 * 64
	return fmt.Errorf("this PostgreSQL server cannot keep enough locks to restore into a database that is not empty: it needs about %d, and there is room for %d. "+
		"There are two ways. The deployment guide, deploy/README.md, has the steps under \"When PostgreSQL cannot keep enough locks\":\n"+
		"  1. Restore into a new, empty database, which works with the present setting, and then use that one.\n"+
		"  2. Or raise the setting, which is %d now. As a superuser of PostgreSQL, run this, and then restart PostgreSQL:\n"+
		"     ALTER SYSTEM SET max_locks_per_transaction = %d;\n     Managed databases have a page for this setting instead", needed+used, perTransaction*transactions, perTransaction, setting)
}

// extra is one thing that someone has added, as text before and after the name of
// the table.
type extra struct{ before, table, after string }

// extras are what someone has added to Supermetry's tables. A backup from before
// that does not have them.
func (r *restore) extras(ctx context.Context) (map[extra]bool, error) {
	var functions []string
	for name := range r.plan.objects.Functions {
		functions = append(functions, name)
	}
	rows, err := r.conn.Query(ctx, `
with own as (
  select unnest($1::oid[]) oid
  union select d.objid from pg_catalog.pg_depend d join pg_catalog.pg_class s on s.oid = d.objid and s.relkind = 'S'
    where d.classid = 'pg_catalog.pg_class'::regclass and d.refclassid = 'pg_catalog.pg_class'::regclass and d.refobjid = any($1) and d.deptype in ('a','i')
), rights as (
  select c.relname::text object, c.relowner owner, a.* from own join pg_catalog.pg_class c using (oid), pg_catalog.aclexplode(c.relacl) a
  union all
  select c.relname || '.' || t.attname, c.relowner, a.* from own join pg_catalog.pg_class c using (oid) join pg_catalog.pg_attribute t on t.attrelid = c.oid, pg_catalog.aclexplode(t.attacl) a
)
select 'right ' || privilege_type || ' on ', object, ' for ' || case grantee when 0 then 'PUBLIC' else 'role ' || pg_catalog.pg_get_userbyid(grantee) end from rights where grantee <> owner
union select 'trigger ' || t.tgname || ' of table ', c.relname, '' from own join pg_catalog.pg_trigger t on t.tgrelid = own.oid and not t.tgisinternal and t.tgparentid = 0
  join pg_catalog.pg_class c on c.oid = own.oid join pg_catalog.pg_proc p on p.oid = t.tgfoid where p.proname <> all($2)
union select 'policy ' || p.polname || ' of table ', c.relname, '' from own join pg_catalog.pg_policy p on p.polrelid = own.oid join pg_catalog.pg_class c on c.oid = own.oid
union select 'place in publication ' || p.pubname || ' of table ', c.relname, '' from own join pg_catalog.pg_publication_rel m on m.prrelid = own.oid
  join pg_catalog.pg_publication p on p.oid = m.prpubid join pg_catalog.pg_class c on c.oid = own.oid`, r.tables, functions)
	if err != nil {
		return nil, fmt.Errorf("read the rights of other roles: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (extra, error) {
		var e extra
		return e, row.Scan(&e.before, &e.table, &e.after)
	})
	if err != nil {
		return nil, fmt.Errorf("read the rights of other roles: %w", err)
	}
	extras := make(map[extra]bool, len(list))
	for _, e := range list {
		extras[e] = true
	}
	return extras, nil
}

func (r *restore) otherOwners(ctx context.Context) ([]string, error) {
	rows, err := r.conn.Query(ctx, `select pg_get_userbyid(relowner)::text from pg_class where oid = any($1) and pg_get_userbyid(relowner) <> current_user group by 1 order by 1`, r.tables)
	if err != nil {
		return nil, fmt.Errorf("read the owners of the tables: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *restore) drop(ctx context.Context) error {
	var tables, functions []string
	err := r.conn.QueryRow(ctx, `
select coalesce((select array_agg(format('%I.%I', $1::text, relname) order by relname) from pg_class where oid = any($2) and not relispartition), '{}'),
  coalesce((select array_agg(p.oid::regprocedure::text) from pg_proc p where p.pronamespace = $3::text::regnamespace and p.proname = any($4)
    and not exists (select 1 from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')), '{}')`,
		r.plan.schema, r.tables, quoteIfNeeded(r.plan.schema), r.appliedFunctions()).Scan(&tables, &functions)
	if err != nil {
		return fmt.Errorf("list Supermetry's tables: %w", err)
	}
	if len(tables) > 0 {
		if _, err := r.conn.Exec(ctx, "drop table "+strings.Join(tables, ", ")); err != nil {
			return r.explain(ctx, err, "replace Supermetry's tables")
		}
	}
	if len(functions) > 0 {
		if _, err := r.conn.Exec(ctx, "drop function "+strings.Join(functions, ", ")); err != nil {
			return r.explain(ctx, err, "replace Supermetry's functions")
		}
	}
	return nil
}

func (r *restore) appliedFunctions() []string {
	names := []string{}
	for name, version := range r.plan.objects.Functions {
		if r.applied[version] {
			names = append(names, name)
		}
	}
	return names
}

// createExtension creates pg_trgm where the backup expects it. It never drops it:
// other programs may use it, and the role may not own it.
func (r *restore) createExtension(ctx context.Context) error {
	if r.plan.extensionSchema == "" {
		return nil
	}
	var schema string
	err := r.conn.QueryRow(ctx, `select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where e.extname = 'pg_trgm'`).Scan(&schema)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if _, err := r.conn.Exec(ctx, "create extension pg_trgm with schema "+pgx.Identifier{r.plan.extensionSchema}.Sanitize()); err != nil {
			return fmt.Errorf("create the extension pg_trgm: %w", err)
		}
	case err != nil:
		return fmt.Errorf("look for the extension pg_trgm: %w", err)
	case schema != r.plan.extensionSchema:
		return fmt.Errorf("the extension pg_trgm is in schema %s of this database, and the backup needs it in %s. As its owner, run: ALTER EXTENSION pg_trgm SET SCHEMA %s",
			schema, r.plan.extensionSchema, quoteIfNeeded(r.plan.extensionSchema))
	}
	return nil
}

// load runs the commands that pg_restore writes. psql is not needed for that, and
// the commands of psql in a backup have no effect.
func (r *restore) load(ctx context.Context, commands io.Reader) error {
	lines := bufio.NewReaderSize(commands, 1<<20)
	conn := r.conn.PgConn()
	var sql strings.Builder
	item, entries, rights, granting := "", 0, false, false // pg_restore writes the rights last
	run := func() error {
		if strings.TrimSpace(sql.String()) == "" {
			sql.Reset()
			return nil
		}
		_, err := conn.Exec(ctx, sql.String()).ReadAll()
		sql.Reset()
		if err != nil && item != "" {
			return fmt.Errorf("%s: %w", item, err)
		}
		return err
	}
	for {
		line, err := lines.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		switch {
		case strings.HasPrefix(line, "-- Name: ") || strings.HasPrefix(line, "-- Data for Name: "):
			if err := run(); err != nil {
				return err
			}
			name, kind, _ := strings.Cut(line[strings.Index(line, "Name: ")+len("Name: "):], "; Type: ")
			kind, _, _ = strings.Cut(kind, ";")
			item, rights = strings.ToLower(kind)+" "+name, kind == "ACL" || kind == "DEFAULT ACL"
			// The list of migrations and all that follows belong to the last step:
			// without it, Supermetry does not take the database for a complete one.
			last := kind == "TABLE DATA" && name == "schema_migrations"
			if entries++; r.steps && (last || entries%restoreStep == 0) {
				if err := r.endStep(ctx); err != nil {
					return err
				}
				r.steps = !last
			}
			if rights && !granting {
				granting = true
				if err := r.revokeDefaults(ctx); err != nil {
					return err
				}
			}
		case strings.HasPrefix(line, `\restrict `) || strings.HasPrefix(line, `\unrestrict `):
		case line == "SET transaction_timeout = 0;\n" && r.version < 170000:
		case strings.HasPrefix(line, "COPY ") && strings.HasSuffix(line, " FROM stdin;\n"):
			if err := run(); err != nil {
				return err
			}
			if _, err := conn.CopyFrom(ctx, &copyRows{lines: lines, start: true}, strings.TrimSuffix(line, ";\n")); err != nil {
				return fmt.Errorf("%s: %w", item, err)
			}
		case rights && strings.HasSuffix(line, ";\n"):
			if err := r.grant(ctx, strings.TrimSuffix(line, "\n")); err != nil {
				return fmt.Errorf("%s: %w", item, err)
			}
		default:
			sql.WriteString(line)
		}
		if err != nil {
			if err := run(); err != nil || granting {
				return err
			}
			return r.revokeDefaults(ctx)
		}
	}
}

func (r *restore) endStep(ctx context.Context) error {
	if err := r.revokeDefaults(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.partial = true // also if the answer gets lost
	tag, err := r.conn.Exec(ctx, "commit")
	if err == nil && tag.String() != "COMMIT" {
		err = errors.New("the database rolled a step of the restore back")
	}
	if err == nil {
		_, err = r.conn.Exec(ctx, "begin")
	}
	return err
}

// revokeDefaults takes back what default privileges of this database have given
// on the new tables. The backup says who had which right; a role that could read
// two tables must not be able to read all of them after a restore.
func (r *restore) revokeDefaults(ctx context.Context) error {
	r.applied = r.plan.versions
	if err := r.findTables(ctx); err != nil {
		return err
	}
	rows, err := r.conn.Query(ctx, `
select distinct format('revoke all on %s %I.%I from %s', case c.relkind when 'S' then 'sequence' else 'table' end, $2::text, c.relname,
  case a.grantee when 0 then 'public' else quote_ident(pg_get_userbyid(a.grantee)) end)
from pg_catalog.pg_class c, pg_catalog.aclexplode(c.relacl) a
where a.grantee <> c.relowner and (c.oid = any($1) or c.relkind = 'S' and exists (select 1 from pg_catalog.pg_depend d
  where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.refclassid = d.classid and d.refobjid = any($1) and d.deptype in ('a','i')))`,
		r.tables, r.plan.schema)
	if err != nil {
		return fmt.Errorf("read the default privileges: %w", err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the default privileges: %w", err)
	}
	if len(statements) == 0 {
		return nil
	}
	_, err = r.conn.PgConn().Exec(ctx, strings.Join(statements, ";\n")).ReadAll()
	return err
}

// grant gives a right from the backup. A role that this server does not have must
// not stop the restore.
func (r *restore) grant(ctx context.Context, statement string) error {
	if _, err := r.conn.Exec(ctx, "savepoint rights"); err != nil {
		return err
	}
	_, err := r.conn.Exec(ctx, statement)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42704" || pgErr.Code == "42501" || pgErr.Code == "22023") {
		// Without the role that granted a right, the one of the restore grants it.
		if !strings.HasPrefix(statement, "SET SESSION AUTHORIZATION ") {
			r.lost = append(r.lost, statement+" ("+pgErr.Message+")")
		}
		_, err = r.conn.Exec(ctx, "rollback to savepoint rights")
	}
	if err != nil {
		return err
	}
	_, err = r.conn.Exec(ctx, "release savepoint rights")
	return err
}

// copyRows reads the rows of one table up to the line that ends them.
type copyRows struct {
	lines *bufio.Reader
	rest  []byte
	start bool // of a line
	done  bool
}

// Read fills p with as many rows as are there, because each call becomes a
// message to the server.
func (c *copyRows) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) && !c.done && (n == 0 || len(c.rest) > 0 || c.lines.Buffered() > 0) {
		if len(c.rest) == 0 {
			part, err := c.lines.ReadSlice('\n')
			if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
				if errors.Is(err, io.EOF) {
					err = io.ErrUnexpectedEOF
				}
				return n, err
			}
			if c.start && string(part) == "\\.\n" {
				c.done = true
				break
			}
			c.rest, c.start = part, err == nil
		}
		copied := copy(p[n:], c.rest)
		c.rest, n = c.rest[copied:], n+copied
	}
	if n == 0 && c.done {
		return 0, io.EOF
	}
	return n, nil
}

// commit ends the transaction. If the connection breaks at this moment, it asks
// the database what became of it.
func (r *restore) commit(ctx context.Context, config *pgx.ConnConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var id string
	if err := r.conn.QueryRow(ctx, `select pg_catalog.pg_current_xact_id()::text`).Scan(&id); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	tag, err := r.conn.Exec(ctx, "commit")
	if err == nil && tag.String() == "COMMIT" {
		return nil
	}
	if err == nil {
		return errors.New("the database rolled the restore back")
	}
	if !r.conn.IsClosed() {
		return fmt.Errorf("finish the restore: %w", err)
	}
	for deadline := time.Now().Add(restoreCommitCheck); time.Now().Before(deadline); time.Sleep(time.Second) {
		conn, connectErr := pgx.ConnectConfig(ctx, config)
		if connectErr != nil {
			continue
		}
		var status *string
		statusErr := conn.QueryRow(ctx, `select pg_xact_status($1::text::xid8)`, id).Scan(&status)
		_ = conn.Close(ctx)
		if statusErr != nil || status == nil || *status == "in progress" {
			continue
		}
		if *status == "committed" {
			return nil
		}
		return fmt.Errorf("finish the restore: %w", err)
	}
	otherwise := "nothing was changed"
	if r.partial {
		r.partial, otherwise = false, "the database has only a part of it and must not be used"
	}
	return fmt.Errorf("%w. When it does, this tells whether the backup is in place (committed) or %s (aborted):\n  SELECT pg_xact_status('%s')", errRestoreUnclear, otherwise, id)
}

// explain adds what a person can do about an error of the database.
func (r *restore) explain(ctx context.Context, err error, doing string) error {
	var pgErr *pgconn.PgError
	if ctx.Err() == nil && r.conn.IsClosed() {
		return fmt.Errorf("the connection to the database was lost; look at the log of PostgreSQL: %s: %w", doing, err)
	}
	if !errors.As(err, &pgErr) || ctx.Err() != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	switch pgErr.Code {
	case "2BP01": // dependent_objects_still_exist
		return fmt.Errorf("other objects in the database use Supermetry's tables, and a restore would remove them:\n  %s\nRemove them yourself and create them again after the restore, or restore into an empty database",
			strings.ReplaceAll(pgErr.Detail, "\n", "\n  "))
	case "55P03": // lock_not_available
		_, _ = r.conn.Exec(ctx, "rollback")
		lines, _, listErr := r.sessions(ctx, `(xact_start is not null or exists (select 1 from pg_locks l where l.pid = pg_stat_activity.pid and l.locktype = 'advisory'))`)
		if listErr != nil || len(lines) == 0 {
			break
		}
		return fmt.Errorf("another program is using the database. Stop it and run the restore again:\n%s", strings.Join(lines, "\n"))
	case "53200": // out_of_memory
		return fmt.Errorf("%s: %w. If PostgreSQL ran out of locks, set a higher max_locks_per_transaction and restart it", doing, err)
	}
	if pgErr.Detail != "" {
		return fmt.Errorf("%s: %w (%s)", doing, err, pgErr.Detail)
	}
	return fmt.Errorf("%s: %w", doing, err)
}

func (r *restore) report(before, after map[extra]bool, owners []string) {
	difference := func(a, b map[extra]bool) string {
		tables := map[extra][]string{}
		for e := range a {
			if !b[e] {
				group := extra{before: e.before, after: e.after}
				tables[group] = append(tables[group], e.table)
			}
		}
		var lines []string
		for group, names := range tables {
			slices.Sort(names)
			lines = append(lines, "\n  "+group.before+shortList(names, 10)+group.after)
		}
		slices.Sort(lines)
		return strings.Join(lines, "")
	}
	if lost := difference(before, after); lost != "" {
		fmt.Fprintf(r.output, "No longer there after the restore; add it again if you still need it:%s\n", lost)
	}
	if back := difference(after, before); back != "" && r.replaced {
		fmt.Fprintf(r.output, "There again from the backup; remove it if it is no longer wanted:%s\n", back)
	}
	if len(r.lost) > 0 {
		fmt.Fprintf(r.output, "Rights in the backup that this server could not give:\n  %s\n", strings.Join(r.lost, "\n  "))
	}
	if len(owners) > 0 {
		fmt.Fprintf(r.output, "The tables now belong to the role %s. Before, they or some of them belonged to %s.\n", r.conn.Config().User, strings.Join(owners, ", "))
	}
}

func shortList(names []string, limit int) string {
	if len(names) > limit {
		return strings.Join(names[:limit], ", ") + fmt.Sprintf(" and %d more", len(names)-limit)
	}
	return strings.Join(names, ", ")
}
