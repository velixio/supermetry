package replay

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/testpg"
)

// Retention and the erasure of a project, while the move waits for its start and in the
// middle of it. The entry of a recording goes only with its file.
func TestExpiredAndErasedRecordingsDuringTheMove(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, test := range map[string]struct {
		quota int64
		erase bool
		keeps bool // the later recording
	}{
		"expired day":    {quota: 1 << 20, keeps: true},
		"over the quota": {quota: 15, keeps: true},
		"project":        {quota: 1 << 20, erase: true},
	} {
		for _, during := range []string{"the wait", "the wait, then a restart", "the copy"} {
			t.Run(name+", during "+during, func(t *testing.T) {
				pool, to, siteID, now := newRetentionFixture(t, 30, test.quota)
				from := newGatedStore(t, "")
				age := -31
				if test.quota == 15 {
					age = -2
				}
				gone := addReplaySession(t, pool, from, siteID, 1, now.AddDate(0, 0, age), 10, nil)
				kept := addReplaySession(t, pool, from, siteID, 2, now.AddDate(0, 0, -1), 10, nil)
				want := []int64(nil)
				if test.keeps {
					want = []int64{2}
				}
				moving := newMoving(pool, &MoveRequest{}, from, to)
				clean := func() error {
					if test.erase {
						return EraseSite(ctx, pool, moving, siteID)
					}
					return RunRetention(ctx, pool, moving, now)
				}

				if during == "the copy" {
					from.key = gone
					moved := make(chan error, 1)
					go func() { moved <- moving.Move(ctx) }()
					<-from.reached
					cleaned := make(chan error, 1)
					go func() { cleaned <- clean() }()
					waitUntilUnwanted(t, moving)
					close(from.gate)
					if err := <-cleaned; err != nil {
						t.Fatal(err)
					}
					if err := <-moved; err != nil {
						t.Fatal(err)
					}
				} else {
					if err := clean(); err == nil {
						t.Fatal("no error although the old storage was not cleaned")
					}
					assertReplaySessions(t, pool, siteID, []int64{1, 2})
					if during != "the wait" {
						moving = newMoving(pool, &MoveRequest{}, from, to)
					}
					if err := moving.Move(ctx); err != nil {
						t.Fatal(err)
					}
					if err := clean(); err != nil {
						t.Fatal(err)
					}
				}
				if err := moving.Move(ctx); err != nil {
					t.Fatal(err)
				}
				assertReplaySessions(t, pool, siteID, want)
				for _, store := range []BlobStore{from.DiskStore, to} {
					assertRetainedBlobMissing(t, store, gone)
				}
				if test.keeps {
					assertBlobPresent(t, to, kept)
				} else {
					assertRetainedBlobMissing(t, to, kept)
				}
				assertLeft(t, pool, 0)
			})
		}
	}
}

func waitUntilUnwanted(t *testing.T, store *MovingStore) {
	t.Helper()
	for range 1000 {
		store.turns.mu.Lock()
		turn := store.turns.moving
		store.turns.mu.Unlock()
		if turn != nil && turn.unwanted.Load() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no deletion waits for the file")
}

// A missing entry alone is no proof that a recording has expired: the entry can be late.
func TestALateEntryIsFound(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	moving := newMoving(pool, &MoveRequest{}, from, to)
	if err := moving.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, from, firstRecording, "text")
	mustIndex(t, pool, from)
	if err := moving.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, firstRecording, "text")
	assertLeft(t, pool, 0)
}
