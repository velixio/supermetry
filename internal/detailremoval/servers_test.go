package detailremoval

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

type serversFixture struct {
	t    *testing.T
	pool *pgxpool.Pool // of a program of PostgreSQL, for the test itself
}

func newServersFixture(t *testing.T) *serversFixture {
	t.Helper()
	base, _ := testpg.New(t)
	f := &serversFixture{t: t}
	f.pool = f.named(base, "psql")
	base.Close() // it has no name
	f.gone("")
	return f
}

func (f *serversFixture) named(like *pgxpool.Pool, name string) *pgxpool.Pool {
	f.t.Helper()
	config := like.Config()
	config.ConnConfig.RuntimeParams["application_name"] = name
	pool, err := pgxpool.NewWithConfig(f.t.Context(), config)
	if err == nil {
		err = pool.Ping(f.t.Context())
	}
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(pool.Close)
	return pool
}

func (f *serversFixture) server(id, version string) *Servers {
	return &Servers{Pool: f.named(f.pool, db.ApplicationName), Version: version, ID: id}
}

func (f *serversFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *serversFixture) show(servers ...*Servers) {
	f.t.Helper()
	for _, s := range servers {
		if err := s.Show(f.t.Context()); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *serversFixture) want(what string, s *Servers, want Reason) {
	f.t.Helper()
	if got, err := s.Reason(f.t.Context()); err != nil || got != want {
		f.t.Errorf("%s: %q, %v, want %q", what, got, err, want)
	}
}

// dayLater moves the notes of the servers 24 hours into the past.
func (f *serversFixture) dayLater() {
	f.t.Helper()
	f.exec(`update server_state set changed_at=changed_at-interval '24 hours', older_at=older_at-interval '24 hours'`)
}

func TestServersOfOneVersion(t *testing.T) {
	f := newServersFixture(t)
	one := f.server("one", "0.3.0")
	f.want("without a sign", one, ServersUnknown)
	f.show(one)
	f.want("right after the update", one, UpdateRecent)
	f.exec(`update server_state set changed_at=changed_at-interval '23 hours 59 minutes'`)
	f.want("a minute before", one, UpdateRecent)
	f.exec(`update server_state set changed_at=changed_at-interval '1 minute'`)
	f.want("a day later", one, "")

	// It crashes, and the same version starts again, on a second server as well.
	again, two := f.server("again", "0.3.0"), f.server("two", "0.3.0")
	f.show(again, two)
	f.want("started again", again, "")

	// The sign of the server itself is too old: its renewals do not get through.
	f.exec(`update server_signs set seen_at=seen_at-interval '10 minutes' where id='two'`)
	f.want("no sign for 10 minutes", two, ServersUnknown)
	f.want("the other one", again, "")
	f.show(again)
	var left int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from server_signs where id='two'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d expired signs are left, %v", left, err)
	}
}

func TestServersOfTwoVersions(t *testing.T) {
	f := newServersFixture(t)
	one, two := f.server("one", "0.3.0"), f.server("two", "0.3.1")
	f.show(one)
	f.dayLater()
	f.want("one version", one, "")
	f.show(two)
	f.want("another version has started", one, UpdateRecent)
	f.dayLater()
	f.want("both run for a day", one, UpdateRecent)
	f.want("and the other", two, UpdateRecent)
	f.show(one, two)
	f.exec(`delete from server_signs where id='one'`)
	f.want("the first one stops", two, UpdateRecent)
	f.dayLater()
	f.want("a day later", two, "")

	// A server that has a sign but understands less.
	f.exec(`insert into server_signs values ('less','0.3.1',0,false,clock_timestamp(),clock_timestamp())`)
	f.want("one that does not know the marks", two, OlderServer)
	f.exec(`delete from server_signs where id='less'`)
	f.exec(`update server_state set changed_at=clock_timestamp()+interval '3 days'`)
	f.want("a time in the future", two, UpdateRecent)
	f.show(two)
	f.dayLater()
	f.want("a day after it was seen", two, "")
}

// Older servers have no sign, only the name of their connections.
func TestOlderServersAreSeenByTheirConnections(t *testing.T) {
	f := newServersFixture(t)
	one := f.server("one", "0.3.0")
	f.show(one)
	f.dayLater()
	for _, name := range []string{db.ApplicationName + "/scheduler", db.ApplicationName + " - 10.0.0.7:4711", "supermetry/2", "psql - 10.0.0.7:4711",
		"psql", "pg_isready", "pg_dump", "pg_dumpall", "pg_restore", "pg_amcheck", "pg_basebackup", "pg_receivewal", "pg_recvlogical",
		"clusterdb", "reindexdb", "vacuumdb", "createdb", "dropdb", "createuser", "dropuser"} {
		pool := f.named(f.pool, name)
		f.want("beside "+name, one, "")
		pool.Close()
	}
	for _, name := range []string{"supermetry", "supermetry/scheduler", "supermetry - 10.0.0.7:4711", "supermetry restore", "", "PgCat", "psqlx", "pg_isready2", "grafana", "pgAdmin 4 - DB:supermetry"} {
		pool := f.named(f.pool, name)
		f.want(fmt.Sprintf("beside %q", name), one, OlderServer)
		pool.Close()
		f.gone(name)
		f.want(fmt.Sprintf("after %q", name), one, OlderServer)
		f.dayLater()
		f.want(fmt.Sprintf("a day after %q", name), one, "")

		// It was there only between two runs, when a server renewed its sign.
		pool = f.named(f.pool, name)
		f.show(one)
		pool.Close()
		f.gone(name)
		f.want(fmt.Sprintf("seen %q", name), one, OlderServer)
		f.dayLater()
	}
	state := ServersState{OlderNames: []string{"", "PgCat"}}
	if got := state.OlderList(); got != `a program without a name, "PgCat"` {
		t.Errorf("names: %s", got)
	}

	// Names do not get through to the database.
	hidden := &Servers{Pool: f.named(f.pool, "psql"), Version: "0.3.0", ID: "one"}
	f.want("without its own name", hidden, ServersUnknown)
}

func (f *serversFixture) gone(name string) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var there bool
		if err := f.pool.QueryRow(f.t.Context(), `select exists (select 1 from pg_stat_activity where datname=current_database() and application_name=$1)`, name).Scan(&there); err != nil {
			f.t.Fatal(err)
		}
		if !there {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("the connection %q is still there", name)
		}
	}
}

// A role without rights on the statistics sees less of the connections of other roles, but enough.
func TestOlderServersOfAnotherRole(t *testing.T) {
	f := newServersFixture(t)
	suffix := fmt.Sprint(os.Getpid(), "_", time.Now().UnixNano())
	server, reader, writer := "fleet_server_"+suffix, "fleet_reader_"+suffix, "fleet_writer_"+suffix
	for _, role := range []string{server, reader, writer} {
		if _, err := f.pool.Exec(t.Context(), `create role `+role+` login password 'test' nosuperuser`); err != nil {
			t.Skipf("the test role cannot create roles: %v", err)
		}
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `drop owned by `+role+` cascade`)
			_, _ = f.pool.Exec(context.Background(), `drop role `+role)
		})
	}
	var schema string
	if err := f.pool.QueryRow(t.Context(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	f.exec(`grant usage on schema ` + pgx.Identifier{schema}.Sanitize() + ` to ` + server + `,` + writer)
	f.exec(`grant all on all tables in schema ` + pgx.Identifier{schema}.Sanitize() + ` to ` + server + `,` + writer)
	as := func(role, name string) *pgxpool.Pool {
		config := f.pool.Config()
		config.ConnConfig.User, config.ConnConfig.Password = role, "test"
		config.ConnConfig.RuntimeParams["application_name"] = name
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err == nil {
			err = pool.Ping(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	one := &Servers{Pool: as(server, db.ApplicationName), Version: "0.3.0", ID: "one"}
	f.show(one)
	f.dayLater()
	f.want("beside the superuser", one, "")
	statistics, dashboards := as(reader, ""), as(reader, "grafana")
	f.want("beside a role that can only read", one, "")
	statistics.Close()
	dashboards.Close()
	for role, name := range map[string]string{reader: "supermetry", writer: ""} {
		other := as(role, name)
		f.want(fmt.Sprintf("beside %q", name), one, OlderServer)
		other.Close()
		f.gone(name)
		f.dayLater()
	}
}

// Behind a pooler nothing is removed. SUPERMETRY_TEST_POOLER_DSN is a PgBouncer in front of the
// database of SUPERMETRY_TEST_POOLER_DIRECT_DSN, which has no tables yet.
func TestServersBehindAPooler(t *testing.T) {
	pooled, direct := os.Getenv("SUPERMETRY_TEST_POOLER_DSN"), os.Getenv("SUPERMETRY_TEST_POOLER_DIRECT_DSN")
	if pooled == "" || direct == "" {
		t.Skip("SUPERMETRY_TEST_POOLER_DSN and SUPERMETRY_TEST_POOLER_DIRECT_DSN are not set")
	}
	open := func(dsn, name string) *pgxpool.Pool {
		t.Helper()
		config, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		config.ConnConfig.RuntimeParams["application_name"] = name
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err == nil {
			err = pool.Ping(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	f := &serversFixture{t: t, pool: open(direct, "psql")}
	if err := db.Migrate(t.Context(), f.pool); err != nil {
		t.Fatal(err)
	}
	// The pooler keeps connections, with their names, for some minutes.
	f.exec(`select pg_terminate_backend(pid) from pg_stat_activity where datname=current_database() and pid<>pg_backend_pid()`)
	behind := &Servers{Pool: open(pooled, db.ApplicationName), Version: "0.3.0", ID: "behind"}
	beside := &Servers{Pool: open(direct, db.ApplicationName), Version: "0.3.0", ID: "beside"}
	f.show(beside)
	f.dayLater()
	f.want("without a pooler", beside, "")

	// An older server behind the pooler is seen from beside it, and stays seen.
	older := open(pooled, "supermetry")
	f.want("beside an older server behind the pooler", beside, OlderServer)
	f.dayLater()

	// A new one behind the pooler takes over its connection, and the name with it.
	seen := 0
	for range 20 {
		if _, err := older.Exec(t.Context(), `select 1`); err != nil {
			t.Fatal(err)
		}
		f.show(behind)
		var there bool
		if err := f.pool.QueryRow(t.Context(), `select older_at>clock_timestamp()-interval '1 hour' from server_state`).Scan(&there); err != nil {
			t.Fatal(err)
		}
		if there {
			seen++
		}
		f.dayLater()
	}
	t.Logf("from behind the pooler the older server was seen in %d of 20 looks", seen)
	f.want("behind the pooler", behind, ServersUnknown)
	f.want("beside one behind the pooler", beside, ServersUnknown)
}
