package db

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// The connection that creates a partition falls silent before its commit. The transaction
// holds locks that stop every reader of the parent table, so the database must end it. It
// does so 10 seconds after the last statement, in every case. Most callers give up as soon as
// their connection is silent, so that readers and the next attempt meet the locks. One caller
// waits for as long as the writers do.
func TestPartitionsAfterASilentConnection(t *testing.T) {
	t.Parallel()
	day := time.Date(2031, 5, 10, 0, 0, 0, 0, time.UTC) // no partition covers it yet
	next := day.AddDate(0, 0, 1)
	const patient = "writer of web events"
	for name, tc := range map[string]struct {
		parent string
		create func(context.Context, *pgxpool.Pool) error
	}{
		"start-up, maintenance job and demo": {"events", func(ctx context.Context, pool *pgxpool.Pool) error { return EnsurePartitions(ctx, pool, day, next) }},
		patient:                              {"events", func(ctx context.Context, pool *pgxpool.Pool) error { return EnsureRawPartition(ctx, pool, Ret30, day) }},
		"writer of heatmaps":                 {"heatmap_cells", func(ctx context.Context, pool *pgxpool.Pool) error { return EnsureHeatmapPartition(ctx, pool, day) }},
		"days before the first start": {"sessions", func(ctx context.Context, pool *pgxpool.Pool) error {
			return EnsureClassPartitions(ctx, pool, Ret90, day, next)
		}},
		"close of a day, and recordings": {"replay_sessions", func(ctx context.Context, pool *pgxpool.Pool) error {
			return EnsureClosedPartitions(ctx, pool, day, next)
		}},
		"spans, logs and metric points": {"spans", func(ctx context.Context, pool *pgxpool.Pool) error {
			return EnsureDailyPartitions(ctx, pool, "spans", day, next)
		}},
		"rollup of metrics": {"metric_hourly", func(ctx context.Context, pool *pgxpool.Pool) error {
			return EnsureMonthlyPartitions(ctx, pool, "metric_hourly", day, next)
		}},
		"writers of app events, details, sessions and check-ins": {"app_events", func(ctx context.Context, pool *pgxpool.Pool) error {
			return EnsureAppEventPartitions(ctx, pool, day, next)
		}},
		"rollup of apps": {"app_active_day", func(ctx context.Context, pool *pgxpool.Pool) error {
			return EnsureAppActiveDayPartitions(ctx, pool, day, next)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			direct, _ := testpg.New(t)
			if err := Migrate(t.Context(), direct); err != nil {
				t.Fatal(err)
			}
			pool, link := testpg.Linked(t, direct)
			link.SilenceAt(testpg.Commit)
			began := time.Now()
			// The writers have about this long for an attempt.
			first, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			silent, wait := make(chan struct{}), 10*time.Second
			if name != patient {
				wait = 15 * time.Second // the 10 seconds of the database have only begun
			}
			link.WhenSilent(func() {
				close(silent)
				if name != patient {
					cancel()
				}
			})
			if err := tc.create(first, pool); err == nil {
				t.Fatal("the connection did not fall silent")
			}
			select {
			case <-silent:
			default:
				t.Fatal("the partition was not created far enough to fall silent")
			}
			var rows int
			read, cancel := context.WithTimeout(t.Context(), wait)
			defer cancel()
			if err := direct.QueryRow(read, `select count(*) from `+tc.parent).Scan(&rows); err != nil {
				t.Errorf("nobody can read %s: %v", tc.parent, err)
			}
			again, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if err := tc.create(again, pool); err != nil {
				t.Errorf("the partition cannot be created: %v", err)
			}
			t.Logf("after %s", time.Since(began).Round(time.Second))
		})
	}
}

// A caller without a limit of its own gets one, and the limits do not stay on the connection.
func TestPartitionCreationTriesAgainByItself(t *testing.T) {
	t.Parallel()
	direct, _ := testpg.New(t)
	if err := Migrate(t.Context(), direct); err != nil {
		t.Fatal(err)
	}
	pool, link := testpg.Linked(t, direct)
	link.SilenceAt(testpg.Commit)
	day := time.Date(2031, 5, 10, 0, 0, 0, 0, time.UTC)
	if err := EnsureDailyPartitions(t.Context(), pool, "logs", day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	conns := pool.AcquireAllIdle(t.Context())
	if len(conns) == 0 {
		t.Fatal("no connection to look at")
	}
	for _, conn := range conns {
		var idle, lock, unanswered string
		if err := conn.QueryRow(t.Context(), `select current_setting('idle_in_transaction_session_timeout'), current_setting('lock_timeout'), current_setting('tcp_user_timeout')`).Scan(&idle, &lock, &unanswered); err != nil {
			t.Error(err)
		}
		if idle != "0" || lock != "0" || unanswered != "0" {
			t.Errorf("left on the connection: idle %s, lock %s, unanswered %s", idle, lock, unanswered)
		}
		conn.Release()
	}
}

// PostgreSQL ends the connection when this server was silent for too long inside the
// transaction, for example because the machine stood still. That attempt is repeated.
func TestPartitionCreationAfterTheDatabaseEndedTheConnection(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	for name, before := range map[string]bool{"before a statement": true, "before the commit": false} {
		attempts := 0
		create := func(ctx context.Context, tx pgx.Tx) error {
			attempts++
			if attempts == 1 {
				if _, err := tx.Exec(ctx, `select set_config('idle_in_transaction_session_timeout', '100', true)`); err != nil {
					return err
				}
				if before {
					time.Sleep(500 * time.Millisecond)
				}
			}
			_, err := tx.Exec(ctx, `create table if not exists made_again (n int)`)
			if attempts == 1 {
				time.Sleep(500 * time.Millisecond)
			}
			return err
		}
		if err := underPartitionLock(t.Context(), pool, 1, create); !endedForSilence(err) || !IsPassing(err) {
			t.Errorf("%s, one attempt: %v", name, err)
		}
		attempts = 0
		if err := createPartitions(t.Context(), pool, create); err != nil || attempts != 2 {
			t.Errorf("%s: %d attempts, %v", name, attempts, err)
		}
		if _, err := pool.Exec(t.Context(), `drop table made_again`); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An attempt that used up its time is a reason that passes, so the server can start.
func TestPartitionAttemptOutOfTime(t *testing.T) {
	t.Parallel()
	direct, _ := testpg.New(t)
	pool, link := testpg.Linked(t, direct)
	link.SilenceAt(testpg.Commit)
	err := underPartitionLock(t.Context(), pool, 1, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create table if not exists made (n int)`)
		return err
	})
	if err == nil || !IsPassing(err) {
		t.Errorf("error: %v", err)
	}
}
