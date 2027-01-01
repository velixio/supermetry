package replay

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// whileLooking runs look, and change once a statement of look about old_storage_kinds waits. hold
// makes it wait, and is rolled back or committed by change.
func whileLooking[T any](t *testing.T, pool *pgxpool.Pool, hold string, change func(commit func()), look func(context.Context) (T, error)) (T, error) {
	t.Helper()
	ctx := t.Context()
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	if _, err := other.Exec(ctx, hold); err != nil {
		t.Fatal(err)
	}
	type result struct {
		got T
		err error
	}
	done := make(chan result, 1)
	go func() {
		got, err := look(ctx)
		done <- result{got, err}
	}()
	for waits, deadline := false, time.Now().Add(10*time.Second); !waits; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity
			where datname=current_database() and wait_event_type='Lock' and query like '%old_storage_kinds%')`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		if !waits && time.Now().After(deadline) {
			t.Fatal("the look does not wait")
		}
	}
	change(func() {
		if err := other.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
	got := <-done
	return got.got, got.err
}

// The notes about the last files of a kind can change while a deletion looks at it.
func TestTheNoteOfADeletionChangesMeanwhile(t *testing.T) {
	for name, test := range map[string]struct {
		change string
		want   kindState
	}{
		"the move forgets the emptied kind": {`delete from old_storage_kinds where emptying`, kindForgotten},
		"the move sees files":               {`update old_storage_kinds set emptying=false`, kindVanished},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			if _, err := pool.Exec(t.Context(), `insert into old_storage_kinds (storage, kind, emptying) values ('old', 'replay', true)`); err != nil {
				t.Fatal(err)
			}
			kinds, store := newFileKinds(pool, "old", time.Minute), newMigrationDiskStore(t)
			state, err := whileLooking(t, pool, test.change, func(commit func()) { commit() }, func(ctx context.Context) (kindState, error) {
				return kinds.settle(ctx, kinds.of("replay"), store, false)
			})
			if err != nil || state != test.want {
				t.Errorf("state %d, error %v; want %d", state, err, test.want)
			}
		})
	}
}

// Another server notes that it empties the kind right after the statement that found no such note.
func TestALaterNoteOfAnotherServerHidesNoMissingDisk(t *testing.T) {
	ctx := t.Context()
	pool, _ := testpg.New(t)
	// The trigger holds the end of each statement that deletes, also of one that finds no row.
	if _, err := pool.Exec(ctx, `
		insert into old_storage_kinds (storage, kind) values ('old', 'replay');
		create function hold_kinds() returns trigger language plpgsql as
			$$ begin perform pg_advisory_xact_lock_shared(7); return null; end $$;
		create trigger hold_kinds after delete on old_storage_kinds for each statement execute function hold_kinds()`); err != nil {
		t.Fatal(err)
	}
	kinds, store := newFileKinds(pool, "old", time.Minute), newMigrationDiskStore(t)
	state, err := whileLooking(t, pool, `select pg_advisory_xact_lock(7)`, func(commit func()) {
		if _, err := pool.Exec(ctx, `update old_storage_kinds set emptying=true`); err != nil {
			t.Fatal(err)
		}
		commit()
	}, func(ctx context.Context) (kindState, error) {
		return kinds.settle(ctx, kinds.of("replay"), store, false)
	})
	if err != nil || state != kindVanished {
		t.Errorf("state %d, error %v; want %d", state, err, kindVanished)
	}
}

// The disk goes away after the copy, and another server ends its note about the last files: the copy
// can be the only one.
func TestTheCopyStaysWhenAnotherServerForgetsTheKind(t *testing.T) {
	ctx := t.Context()
	pool, from, to, server := begunMove(t, firstRecording)
	putBlobs(t, to, "text", firstRecording)
	checkpoint, err := loadMigrationCheckpoint(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into old_storage_kinds (storage, kind, emptying) values ($1, 'replay', true)
		on conflict (storage, kind) do update set emptying=true`, checkpoint.ID); err != nil {
		t.Fatal(err)
	}
	unmount(t, from, "replay")
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	result, err := whileLooking(t, pool, `delete from old_storage_kinds where emptying`, func(commit func()) { commit() }, func(ctx context.Context) (moveResult, error) {
		return server.deleteCopy(ctx, conn, checkpoint, from, to, firstRecording)
	})
	if result != blobStays || !errors.Is(err, errVanished) {
		t.Errorf("result %d, error %v", result, err)
	}
	assertBlob(t, ctx, to, firstRecording, "text")
}
