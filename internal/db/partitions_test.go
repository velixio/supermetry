package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/testpg"
)

func TestEnsurePartitionsCreatesPerClassAndDay(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 3)
	if err := EnsurePartitions(ctx, pool, from, to); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePartitions(ctx, pool, from, to); err != nil {
		t.Fatal("idempotent:", err)
	}
	ps, err := ListPartitions(ctx, pool, "events")
	if err != nil {
		t.Fatal(err)
	}
	daily := 0
	monthly := 0
	for _, p := range ps {
		if p.Class == RetForever {
			monthly++
		} else {
			daily++
		}
	}
	if daily != 4*3 || monthly != 1 {
		t.Fatalf("daily=%d monthly=%d want 12/1", daily, monthly)
	}

	// A row routes by retention class and timestamp.
	_, err = pool.Exec(ctx, `insert into events(site_id, retention_class, ts, visitor_id, session_id, kind) values (1, 30, '2026-10-02T05:00:00Z', 1, 1, 0)`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestEnsurePartitionsCreatesReplayMonthlyPartitions(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if err := EnsurePartitions(ctx, pool, from, to); err != nil {
		t.Fatal(err)
	}

	partitions, err := ListMonthlyPartitions(ctx, pool, "replay_sessions")
	if err != nil {
		t.Fatal(err)
	}
	if len(partitions) != 3 {
		t.Fatalf("replay partitions = %d, want 3", len(partitions))
	}
	if _, err := pool.Exec(ctx, `insert into replay_sessions
(site_id, session_id, started_at, last_seen_at, day, blob_key)
values (1, 7, '2026-10-08T12:00:00Z', '2026-10-08T12:00:00Z', '2026-10-08', 'replay/1/2026-10-08/7.gz')`); err != nil {
		t.Fatal(err)
	}
}

func TestParsePartitionTimeAcceptsMinuteOffsets(t *testing.T) {
	for _, value := range []string{
		"2026-10-01 05:30:00+05:30",
		"2026-10-01 05:45:00+05:45",
	} {
		got, err := parsePartitionTime(value)
		if err != nil {
			t.Fatalf("parsePartitionTime(%q): %v", value, err)
		}
		if want := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
			t.Fatalf("parsePartitionTime(%q) = %s, want %s", value, got, want)
		}
	}
}

func TestFillRawPartitionGap(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	days := func(table string, class RetentionClass) (days []string) {
		t.Helper()
		partitions, err := ListPartitions(ctx, pool, table)
		if err != nil {
			t.Fatal(err)
		}
		for _, partition := range partitions {
			if partition.Class == class {
				days = append(days, partition.From.Format("0102"))
			}
		}
		return days
	}
	to := time.Date(2026, 10, 20, 15, 0, 0, 0, time.UTC)
	if err := FillRawPartitionGap(ctx, pool, to, 30); err != nil {
		t.Fatal(err)
	}
	if got := days("events", Ret30); len(got) != 0 {
		t.Fatalf("new database: created %v, want nothing", got)
	}
	// The server created partitions until 10 October and starts again on the 22nd.
	if err := EnsurePartitions(ctx, pool, time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePartitions(ctx, pool, to, to.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if err := FillRawPartitionGap(ctx, pool, to, 8); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"events", "sessions"} {
		// Seven days of retention end on the 13th; the others go 8 days back.
		for class, want := range map[RetentionClass]string{
			Ret7:       "[1009 1010 1013 1014 1015 1016 1017 1018 1019 1020 1021]",
			Ret30:      "[1009 1010 1012 1013 1014 1015 1016 1017 1018 1019 1020 1021]",
			RetForever: "[1001]",
		} {
			if got := fmt.Sprint(days(table, class)); got != want {
				t.Errorf("%s class %d = %s, want %s", table, class, got, want)
			}
		}
	}
}

// The hourly jobs list partitions while others drop them. The dropped one is
// still in the transaction's snapshot, but its bounds are already gone.
func TestListPartitionsSkipsDroppedPartition(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if err := EnsurePartitions(ctx, pool, from, from.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var seen int
	if err := tx.QueryRow(ctx, `select count(*) from pg_class`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `drop table events_r30_20261001, heatmap_cells_202610`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select count(*) from pg_class where relname in ('events_r30_20261001','heatmap_cells_202610')`).Scan(&seen); err != nil || seen != 2 {
		t.Fatalf("%d dropped partitions in the snapshot, %v; want 2", seen, err)
	}
	partitions, err := listPartitions(ctx, tx, "events")
	if err != nil {
		t.Fatal(err)
	}
	if len(partitions) != 4*2+1-1 {
		t.Errorf("%d partitions, want the 8 that are left", len(partitions))
	}
	if monthly, err := listMonthlyPartitions(ctx, tx, "heatmap_cells"); err != nil || len(monthly) != 0 {
		t.Errorf("monthly partitions = %v %v, want none", monthly, err)
	}
}
