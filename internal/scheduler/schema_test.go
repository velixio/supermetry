package scheduler

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// inSchema returns a pool of an installation that has a schema of its own in the database.
func inSchema(t *testing.T, pool *pgxpool.Pool, schema string) *pgxpool.Pool {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `create schema if not exists `+schema); err != nil {
		t.Fatal(err)
	}
	config := pool.Config()
	config.MaxConns = 1                                                     // so that the next run gets the same session
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error { // the test pool sets its schema here too
		_, err := conn.Exec(ctx, "set search_path to "+schema)
		return err
	}
	own, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(own.Close)
	var current string
	if err := own.QueryRow(t.Context(), "select current_schema()").Scan(&current); err != nil || current != schema {
		t.Fatalf("the schema is %q: %v", current, err)
	}
	return own
}

// tryJob returns whether the job ran on a server with this pool. during runs inside it.
func tryJob(t *testing.T, pool *pgxpool.Pool, during func()) bool {
	t.Helper()
	called := false
	ran, err := New(pool, nil).tryRun(t.Context(), pool, Job{Name: "daily", Run: func(context.Context) error {
		called = true
		during()
		return nil
	}})
	if err != nil || ran != called {
		t.Fatalf("ran %v, called %v: %v", ran, called, err)
	}
	return ran
}

// Two installations with different schemas in one database run a job at the same time. Two
// servers of one installation do not.
func TestInstallationsInOneDatabaseDoNotShareJobs(t *testing.T) {
	pool, _ := testpg.New(t)
	first, sameFirst, second := inSchema(t, pool, "one"), inSchema(t, pool, "one"), inSchema(t, pool, "two")
	none := func() {}
	if !tryJob(t, first, func() {
		if tryJob(t, sameFirst, none) {
			t.Error("two servers of one installation run the job at the same time")
		}
		if !tryJob(t, second, none) {
			t.Error("the job of another installation does not run")
		}
	}) {
		t.Fatal("the job does not run")
	}
	if !tryJob(t, sameFirst, none) {
		t.Error("the job does not run after the other server has finished")
	}
	noLocksLeft(t, pool)
}

// During an update an old server can run beside a new one, in every schema. Whichever has a
// job, the other one leaves it out, and nothing stays locked.
func TestOldAndNewServersDoNotRunAJobTogether(t *testing.T) {
	for _, schema := range []string{"public", "one"} {
		t.Run(schema, func(t *testing.T) {
			pool, _ := testpg.New(t)
			server, another := inSchema(t, pool, schema), inSchema(t, pool, schema)
			unlock := lockJob(t, pool, "daily")
			for range 3 {
				if tryJob(t, server, func() {}) {
					t.Error("a new server runs the job of an old one")
				}
			}
			unlock()
			if !tryJob(t, another, func() {
				var got bool
				if err := pool.QueryRow(t.Context(), `select pg_try_advisory_lock(hashtext('supermetry:job:' || 'daily'))`).Scan(&got); err != nil || got {
					t.Errorf("an old server gets the job of a new one: %v, %v", got, err)
				}
			}) {
				t.Error("the job does not run after the old server has finished")
			}
			lockJob(t, pool, "daily")()
			noLocksLeft(t, pool)
		})
	}
}

func noLocksLeft(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var left int
	if err := pool.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d locks are left, %v", left, err)
	}
}
