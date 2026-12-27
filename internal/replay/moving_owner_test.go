package replay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"supermetry/internal/testpg"
)

// Another installation can have taken the old place over, with the marker of the move in it.
func TestAnOldStorageWithTheIDOfAnotherInstallation(t *testing.T) {
	ctx := context.Background()
	const checkpoint = `{"id":"move-id","started":true,"from":{"dir":"A"},"to":{"dir":"B"}}`
	for name, foreign := range map[string]bool{"ours": false, "another one": true} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_storage_owner}', '{"id":"own-id"}')`); err != nil {
				t.Fatal(err)
			}
			setMigration(t, pool, checkpoint)
			old, now := newMigrationDiskStore(t), newMigrationDiskStore(t)
			const second = "replay/1/2026-10-08/2.gz"
			putBlobs(t, old, "text", markerKey("move-id"), leftFile, second)
			putBlobs(t, now, "text", leftFile)
			id := "own-id\n"
			if foreign {
				id = "id-of-another\n"
			}
			putBlobs(t, old, id, installationKey)
			store := newMoving(pool, &MoveRequest{from: json.RawMessage(`{"dir": "A"}`), to: json.RawMessage(`{"dir": "B"}`)}, old, now)

			_, err := store.Delete(ctx, leftFile)
			assertBlobMissing(t, ctx, now, leftFile)
			reader, openErr := store.Open(ctx, second)
			if openErr == nil {
				_ = reader.Close()
			}
			shown := &OldStorage{State: OldMoving}
			shown.Look(ctx, store)
			if !foreign {
				if err != nil || openErr != nil || shown.State != OldMoving {
					t.Errorf("delete %v, open %v, state %s", err, openErr, shown.State)
				}
				assertBlobMissing(t, ctx, old, leftFile)
				return
			}
			if !errors.As(err, new(*OldStorageError)) || !strings.Contains(err.Error(), errLeftOther.Error()) {
				t.Errorf("delete: %v", err)
			}
			if !errors.Is(openErr, errLeftOther) {
				t.Errorf("open: %v", openErr)
			}
			if err := store.Move(ctx); !errors.Is(err, errLeftOther) {
				t.Errorf("move: %v", err)
			}
			if shown.State != OldUnreachable || !shown.CanStop() {
				t.Errorf("state %s", shown.State)
			}
			assertBlob(t, ctx, old, leftFile, "text")
			assertBlob(t, ctx, old, second, "text")
			assertBlobMissing(t, ctx, now, second)
			// The files that a finished move has left are not counted there either.
			setMigration(t, pool, `{"id":"move-id","started":true,"complete":true,"version":1000,"left":2,"from":{"dir":"A"},"to":{"dir":"B"}}`)
			if err := store.Move(ctx); !errors.Is(err, errLeftOther) {
				t.Errorf("count: %v", err)
			}
		})
	}
}

// A move that a version without the ID has begun gets it once. After that, a storage without it is
// another one.
func TestAMoveOfAnOlderVersionGetsTheIDOnce(t *testing.T) {
	ctx := context.Background()
	for name, finished := range map[string]bool{"during the move": false, "with files left": true} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			setMigration(t, f.pool, moveOfAB)
			if finished {
				setMigration(t, f.pool, `{"id":"move-id","started":true,"complete":true,"version":1000,"left":2,"from":{"dir":"A"},"to":{"dir":"B"}}`)
			}
			old := newMigrationDiskStore(t)
			const second = "replay/1/2026-10-08/2.gz"
			putBlobs(t, old, "text", markerKey("move-id"), leftFile, second)
			store := newMoving(f.pool, requestAB(), old, f.now)
			if _, err := store.Delete(ctx, leftFile); !OnlyOld(err) || !strings.Contains(err.Error(), errNotBegun.Error()) {
				t.Errorf("a deletion before the ID: %v", err)
			}
			assertBlob(t, ctx, old, leftFile, "text")
			_ = store.Move(ctx) // the files are young, or stay
			assertBlob(t, ctx, old, installationKey, "own-id\n")
			if _, err := store.Delete(ctx, leftFile); err != nil {
				t.Error(err)
			}
			assertBlobMissing(t, ctx, old, leftFile)
			if _, err := old.Delete(ctx, installationKey); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Delete(ctx, second); !OnlyOld(err) || !strings.Contains(err.Error(), errOldID.Error()) {
				t.Errorf("a deletion without the ID: %v", err)
			}
			if err := store.Move(ctx); !errors.Is(err, errOldID) {
				t.Errorf("move: %v", err)
			}
			assertBlob(t, ctx, old, second, "text")
			assertBlobMissing(t, ctx, old, installationKey)
		})
	}
}
