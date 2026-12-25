package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// A suspended machine keeps its process, so the hourly job has to create the
// days it missed: no start does it, and a later one would find no gap.
func TestEnsureEventPartitionsAfterAPause(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	after := before.AddDate(0, 0, 20)
	for _, now := range []time.Time{before, after, after.Add(time.Hour)} {
		if err := ensureEventPartitions(ctx, pool, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"events", "sessions"} {
		partitions, err := db.ListPartitions(ctx, pool, table)
		if err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, partition := range partitions {
			have[fmt.Sprint(partition.Class, partition.From.Format(time.DateOnly))] = true
		}
		for day := before.Truncate(24 * time.Hour); day.Before(after.Add(partitionLookahead)); day = day.AddDate(0, 0, 1) {
			if !have[fmt.Sprint(db.Ret90, day.Format(time.DateOnly))] {
				t.Errorf("%s has no partition for %s", table, day.Format(time.DateOnly))
			}
		}
	}
}

// On a new server, an app may still send the events of the days before the first
// start, as many as it accepts.
func TestEnsureEventPartitionsForLateAppEvents(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`,
		`insert into sites(id,org_id,public_id,name,timezone,retention_class,kind,settings) overriding system value values
			(1,1,'late00000001','App','UTC',90,'app','{"app":{"max_report_age_days":20}}'),
			(2,1,'late00000002','App 2','UTC',7,'app','{"app":{"max_report_age_days":30}}'),
			(3,1,'late00000003','App 3','UTC',30,'app','{}'),
			(4,1,'late00000004','Web','UTC',365,'web','{}')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	if err := ensureEventPartitions(ctx, pool, now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"events", "sessions"} {
		partitions, err := db.ListPartitions(ctx, pool, table)
		if err != nil {
			t.Fatal(err)
		}
		first := map[db.RetentionClass]string{}
		for _, partition := range partitions {
			if day := partition.From.Format(time.DateOnly); first[partition.Class] == "" || day < first[partition.Class] {
				first[partition.Class] = day
			}
		}
		for class, want := range map[db.RetentionClass]string{db.Ret90: "2026-10-11", db.Ret7: "2026-10-24", db.Ret30: "2026-10-24", db.Ret365: "2026-10-29"} {
			if first[class] != want {
				t.Errorf("%s of class %d begin on %s, want %s", table, class, first[class], want)
			}
		}
	}
}

// A backup can hold a lock on the tables for long. The server starts all the same
// when the partitions that it needs now exist.
func TestStartWhileThePartitionsAreLocked(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	if err := ensureStartupPartitions(ctx, pool, now); err != nil {
		t.Fatal(err)
	}
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(hashtext('supermetry:partitions:' || current_schema()))`); err != nil {
		t.Fatal(err)
	}
	if err := ensureStartupPartitions(ctx, pool, now.Add(time.Hour)); err != nil {
		t.Errorf("with the partitions of today and tomorrow: %v", err)
	}
	if err := ensureStartupPartitions(ctx, pool, now.AddDate(0, 0, 20)); !db.IsLockError(err) {
		t.Errorf("without them: %v, want a lock timeout", err)
	}

	// A connection that fell silent is no reason to stay down either; other faults are.
	for name, tt := range map[string]struct {
		fault  error
		starts bool
	}{
		"attempt out of time":    {fmt.Errorf("create: %w", context.DeadlineExceeded), true},
		"ended by the database":  {fmt.Errorf("create: %w", &pgconn.PgError{Code: "25P03"}), true},
		"no right to create one": {fmt.Errorf("create: %w", &pgconn.PgError{Code: "42501"}), false},
	} {
		if err := startWithoutNewPartitions(ctx, pool, now, tt.fault); (err == nil) != tt.starts {
			t.Errorf("%s, with the partitions of today and tomorrow: %v", name, err)
		}
		if err := startWithoutNewPartitions(ctx, pool, now.AddDate(0, 0, 20), tt.fault); !errors.Is(err, tt.fault) {
			t.Errorf("%s, without them: %v", name, err)
		}
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if err := startWithoutNewPartitions(stopped, pool, now, context.DeadlineExceeded); err == nil {
		t.Error("the start goes on although the server is told to stop")
	}

	// Late app reports wait for the lock instead: their writer gives up after two errors.
	short, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	released := make(chan struct{})
	time.AfterFunc(14*time.Second, func() { defer close(released); _ = lock.Rollback(ctx) })
	if err := db.EnsureAppEventPartitions(short, pool, now.AddDate(0, -8, 0), now.AddDate(0, -7, 0)); err != nil {
		t.Errorf("a partition for late app reports: %v", err)
	}
	<-released
}
