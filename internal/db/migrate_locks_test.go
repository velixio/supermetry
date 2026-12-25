package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// databaseAt returns a database with the migrations up to version.
func databaseAt(t *testing.T, version int) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, migration := range migrations {
		if migration.version > version {
			break
		}
		if err := applyMigration(context.Background(), conn, migration); err != nil {
			t.Fatal(err)
		}
	}
	return pool
}

func appliedVersion(t *testing.T, pool *pgxpool.Pool) (version int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select max(version) from schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

// An update during a backup or a long query stops in time and lets other requests
// pass, says what to do, and goes on with the next start.
func TestUpdateWhileTablesAreInUse(t *testing.T) {
	t.Parallel()
	const before = 335 // v0.1.39
	latest, err := LatestMigrationVersion()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, lock string
		stopsAfter int
	}{
		// As pg_dump: ACCESS SHARE on every table until it is done.
		{"backup", `do $$ declare t text; begin
			for t in select oid::regclass::text from pg_class where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p') loop
				execute 'lock table ' || t || ' in access share mode';
			end loop; end $$`, before},
		{"reader of users", `select count(*) from users`, 347},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := databaseAt(t, before)
			long, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = long.Rollback(ctx) }()
			if _, err := long.Exec(ctx, tt.lock); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			err = Migrate(ctx, pool)
			took := time.Since(start)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != lockNotAvailable || !strings.Contains(err.Error(), "start the new version again, never the previous one") {
				t.Errorf("error: %v", err)
			}
			if took < migrationLockTimeout-time.Second || took > migrationLockTimeout+10*time.Second {
				t.Errorf("stopped after %s", took)
			}
			if got := appliedVersion(t, pool); got != tt.stopsAfter {
				t.Errorf("applied up to %d, want %d", got, tt.stopsAfter)
			}
			// Nothing is left waiting that would hold up others.
			requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if _, err := pool.Exec(requestCtx, `select 1 from site_drop_daily, users limit 1`); err != nil {
				t.Errorf("a request after the stop: %v", err)
			}
			if err := long.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := Migrate(ctx, pool); err != nil {
				t.Fatalf("second start: %v", err)
			}
			if got := appliedVersion(t, pool); got != latest {
				t.Errorf("second start: applied up to %d, want %d", got, latest)
			}
		})
	}
}

// The limit is for waiting only, a migration can choose its own, and the connection
// keeps none of it.
func TestMigrationLockTimeout(t *testing.T) {
	ctx := context.Background()
	pool := databaseAt(t, 1)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	setting := func(from string) (value string) {
		t.Helper()
		if err := conn.QueryRow(ctx, from).Scan(&value); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return value
	}
	session := setting(`select current_setting('lock_timeout')`)
	for _, m := range []migration{
		{version: 9001, name: "default", sql: `create table waits as select current_setting('lock_timeout') as value`},
		{version: 9002, name: "own", sql: `set local lock_timeout = '100ms'; select pg_sleep(1); insert into waits values (current_setting('lock_timeout'))`},
	} {
		if err := applyMigration(ctx, conn, m); err != nil {
			t.Fatal(err)
		}
	}
	if got := setting(`select string_agg(value, ' ' order by value desc) from waits`); got != "15s 100ms" {
		t.Errorf("limits: %s", got)
	}
	if got := setting(`select current_setting('lock_timeout')`); got != session {
		t.Errorf("the connection keeps %s, had %s", got, session)
	}
}
