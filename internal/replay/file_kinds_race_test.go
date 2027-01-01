package replay

import (
	"testing"
	"time"

	"supermetry/internal/testpg"
)

// The notes about the last files of a kind can change while a deletion looks at it.
func TestTheNoteOfADeletionChangesMeanwhile(t *testing.T) {
	for name, test := range map[string]struct {
		emptying bool // before
		change   string
		waits    bool
		want     kindState
	}{
		"the move forgets the emptied kind": {true, `delete from old_storage_kinds where emptying`, true, kindUnknown},
		"the move sees files":               {true, `update old_storage_kinds set emptying=false`, true, kindVanished},
		"another server begins to empty it": {false, `update old_storage_kinds set emptying=true`, false, kindVanished},
		"nothing changes":                   {false, `select 1`, false, kindVanished},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool, _ := testpg.New(t)
			if _, err := pool.Exec(ctx, `insert into old_storage_kinds (storage, kind, emptying) values ('old', 'replay', $1)`, test.emptying); err != nil {
				t.Fatal(err)
			}
			kinds, store := newFileKinds(pool, "old", time.Minute), newMigrationDiskStore(t)
			other, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Rollback(ctx) }()
			if _, err := other.Exec(ctx, test.change); err != nil {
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
			for waits, deadline := !test.waits, time.Now().Add(10*time.Second); !waits; {
				if err := pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity
					where datname=current_database() and wait_event_type='Lock' and query like '%old_storage_kinds%')`).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				if !waits && time.Now().After(deadline) {
					t.Fatal("the look does not wait for the change")
				}
				time.Sleep(5 * time.Millisecond)
			}
			var got result
			if test.waits {
				if err := other.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				got = <-settled
			} else { // it does not wait for the other server, and does not count its note
				got = <-settled
				if err := other.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if got.err != nil || got.state != test.want {
				t.Errorf("state %d, error %v; want %d", got.state, got.err, test.want)
			}
		})
	}
}
