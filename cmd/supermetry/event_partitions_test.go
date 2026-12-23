package main

import (
	"context"
	"fmt"
	"testing"
	"time"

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
