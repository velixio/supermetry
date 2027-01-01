package replay

import (
	"testing"
	"time"

	"supermetry/internal/testpg"
)

// The move ends the note about the last files while a deletion looks at the same kind: then the
// server has deleted them, and no disk is missing.
func TestTheMoveEndsTheNoteOfADeletion(t *testing.T) {
	ctx := t.Context()
	pool, _ := testpg.New(t)
	for _, kind := range []string{"replay", "bundles"} {
		if _, err := pool.Exec(ctx, `insert into old_storage_kinds (storage, kind, emptying) values ('old', $1, $1 = 'replay')`, kind); err != nil {
			t.Fatal(err)
		}
	}
	kinds, store := newFileKinds(pool, "old", time.Minute), newMigrationDiskStore(t)

	move, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = move.Rollback(ctx) }()
	if _, err := move.Exec(ctx, `delete from old_storage_kinds where storage='old' and emptying`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		state kindState
		err   error
	}
	settled := make(chan result, 1)
	go func() {
		state, err := kinds.settle(ctx, kinds.of("replay"), store, false)
		settled <- result{state, err}
	}()
	for waits, deadline := false, time.Now().Add(10*time.Second); !waits; {
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity
			where datname=current_database() and wait_event_type='Lock' and query like '%old_storage_kinds%')`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		if !waits && time.Now().After(deadline) {
			t.Fatal("the look does not wait for the move")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := move.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-settled; got.err != nil || got.state == kindVanished {
		t.Errorf("state %d, error %v; the files are not missing", got.state, got.err)
	}

	// Without such a note they are.
	if state, err := kinds.settle(ctx, kinds.of("bundles"), store, false); err != nil || state != kindVanished {
		t.Errorf("state %d, error %v; want %d", state, err, kindVanished)
	}
}
