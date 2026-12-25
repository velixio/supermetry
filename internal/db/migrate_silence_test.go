package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// The server that migrates vanishes without a word to the database. The next one gets its
// turn soon and finishes the work, whatever the first one was doing.
func TestMigrationsAfterASilentServer(t *testing.T) {
	t.Parallel()
	const runs = 5 * time.Second
	all, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		silentAt   string // empty: while the statement of the migration runs
		migrations []migration
		extra      time.Duration
	}{
		"between two migrations":  {"to_regclass('schema_migrations')", all, 0},
		"before a commit":         {string(testpg.Commit), all, 0},
		"while a statement works": {"", append(all[:1:1], sleeping(runs)), runs},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			direct, _ := testpg.New(t)
			pool, link := testpg.Linked(t, direct)
			first, vanish := context.WithCancel(t.Context())
			defer vanish()
			if tt.silentAt != "" {
				link.WhenSilent(vanish)
				link.SilenceAt([]byte(tt.silentAt))
			} else {
				go func() {
					for working := false; !working && first.Err() == nil; time.Sleep(50 * time.Millisecond) {
						_ = direct.QueryRow(first, `select exists(select from pg_stat_activity where datname = current_database() and state = 'active' and wait_event = 'PgSleep')`).Scan(&working)
					}
					link.Silence()
					vanish()
				}()
			}
			if err := migrate(first, pool, tt.migrations); err == nil {
				t.Fatal("the first server did not vanish")
			}
			// The migrations themselves take a few seconds.
			limit := migrationSilence + tt.extra + 20*time.Second
			second, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			began := time.Now()
			if err := migrate(second, direct, tt.migrations); err != nil {
				t.Fatalf("the second server, after %s: %v", time.Since(began).Round(time.Second), err)
			}
			if got, want := appliedVersion(t, direct), tt.migrations[len(tt.migrations)-1].version; got != want {
				t.Errorf("applied up to %d, want %d", got, want)
			}
			t.Logf("after %s", time.Since(began).Round(time.Second))
		})
	}
}

// sleeping is a migration that works for the time and leaves a table.
func sleeping(d time.Duration) migration {
	return migration{version: 9000, name: "9000_long.sql", sql: fmt.Sprintf(`create table long_work (n int); select pg_sleep(%d); insert into long_work values (1)`, int(d.Seconds()))}
}

// A migration works for longer than every limit, and so does the wait of a second server for
// its turn. Neither of the two is ended, and the work is done once.
func TestLongMigrationIsNotEnded(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	all, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	long := max(migrationSilence, migrationLockTimeout) + 6*time.Second
	migrations := append(all[:1:1], sleeping(long))
	began := time.Now()
	done := make(chan error, 2)
	for range cap(done) {
		go func() { done <- migrate(t.Context(), pool, migrations) }()
	}
	for range cap(done) {
		if err := <-done; err != nil {
			t.Errorf("after %s: %v", time.Since(began).Round(time.Second), err)
		}
	}
	if took := time.Since(began); took < long {
		t.Errorf("the migration took only %s", took)
	}
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from long_work`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d rows, %v", rows, err)
	}
	if n := connsWithoutLimits(t, pool); n < 2 {
		t.Errorf("%d connections to look at", n)
	}
}

// connsWithoutLimits looks at the connections that stay in the pool, and returns how many.
func connsWithoutLimits(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	conns := pool.AcquireAllIdle(t.Context())
	for _, conn := range conns {
		var transaction, session string
		if err := conn.QueryRow(t.Context(), `select current_setting('idle_in_transaction_session_timeout'), current_setting('idle_session_timeout')`).Scan(&transaction, &session); err != nil || transaction != "0" || session != "0" {
			t.Errorf("left on the connection: %s and %s, %v", transaction, session, err)
		}
		conn.Release()
	}
	return len(conns)
}

// The limits also go when the server does not get its turn.
func TestNoLimitsStayWithoutTheMigrationLock(t *testing.T) {
	t.Parallel()
	direct, _ := testpg.New(t)
	other, err := direct.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if _, err := other.Exec(t.Context(), `select pg_advisory_lock(hashtext('supermetry:migrate:' || current_schema()))`); err != nil {
		t.Fatal(err)
	}
	defer other.Exec(context.Background(), `select pg_advisory_unlock_all()`)
	config := direct.Config()
	config.ConnConfig.RuntimeParams["lock_timeout"] = "200ms"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := Migrate(t.Context(), pool); err == nil || !strings.Contains(err.Error(), "lock migrations") {
		t.Fatalf("the lock was free: %v", err)
	}
	if n := connsWithoutLimits(t, pool); n != 1 {
		t.Errorf("%d connections to look at", n)
	}
}
