package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// unreadableStore refuses deletions, and some of its files cannot be read.
type unreadableStore struct {
	*refusingStore
	bad []string
}

func (s *unreadableStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if slices.Contains(s.bad, key) {
		return nil, errors.New("read error")
	}
	return s.refusingStore.Open(ctx, key)
}

func shownOld(t *testing.T, server *MovingStore) *OldStorage {
	t.Helper()
	shown := &OldStorage{State: OldNotBegun}
	shown.Look(context.Background(), server)
	return shown
}

func wantShown(t *testing.T, when string, server *MovingStore, state OldState, notCopied int64) *OldStorage {
	t.Helper()
	shown := shownOld(t, server)
	if shown.State != state || shown.NotCopied == nil || *shown.NotCopied != notCopied || shown.CanStop() != (state == OldRefuses) {
		count := "unknown"
		if shown.NotCopied != nil {
			count = fmt.Sprint(*shown.NotCopied)
		}
		t.Errorf("%s: state %s, %s files not copied, stop offered %v; want %s and %d", when, shown.State, count, shown.CanStop(), state, notCopied)
	}
	return shown
}

// One refused deletion says nothing about the files that are not copied yet.
func TestTheUseCannotStopWhileFilesAreNotCopied(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := &refusingStore{DiskStore: newMigrationDiskStore(t), refuses: true}, newMigrationDiskStore(t)
	var keys []string
	for i := range 10 {
		keys = append(keys, fmt.Sprintf("replay/1/2026-10-08/%d.gz", i+1))
	}
	putBlobs(t, from, "text", keys...)
	mustIndex(t, pool, from)
	other := newMoving(pool, &MoveRequest{}, from, to)
	copies := 0
	var server *MovingStore
	server = newMoving(pool, &MoveRequest{}, from, afterCopy{to, func(string) {
		if copies++; copies == 3 {
			wantShown(t, "during the first run", server, OldMoving, 10)
			wantShown(t, "during the first run, another server", other, OldMoving, 10)
			if copied, err := shownOld(t, server).StillCopied(ctx, server); copied || err != nil {
				t.Errorf("during the first run: all copied: %v, %v", copied, err)
			}
		}
	}})
	if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), "Stop using the old storage") {
		t.Fatalf("error = %v, want one with the way out", err)
	}
	wantShown(t, "after the first run", server, OldRefuses, 0)
	wantShown(t, "after the first run, another server", other, OldRefuses, 0)
	wantShown(t, "after a restart", newMoving(pool, &MoveRequest{}, from, to), OldRefuses, 0)
	if copied, err := shownOld(t, other).StillCopied(ctx, other); !copied || err != nil {
		t.Errorf("all copied: %v, %v", copied, err)
	}

	// While the next run reads all of them again, nothing has changed.
	copies = 0
	other = newMoving(pool, &MoveRequest{}, from, afterCopy{to, func(string) {
		if copies++; copies == 3 {
			wantShown(t, "during the next run", server, OldRefuses, 0)
		}
	}})
	if err := other.Move(ctx); err == nil || copies != 10 {
		t.Fatalf("%d copies, error = %v", copies, err)
	}
	wantShown(t, "after the next run", server, OldRefuses, 0)

	// A server that is still stopping writes there.
	putBlobs(t, from, "text", "difs/1/abc")
	shown := shownOld(t, server)
	if copied, err := shown.StillCopied(ctx, server); copied || err != nil {
		t.Errorf("with a new file: all copied: %v, %v", copied, err)
	}
	if shown = shownOld(t, other); shown.CanStop() || shown.NotCopied != nil {
		t.Errorf("with a new file: %+v", shown)
	}
	if server.isPaused() {
		t.Error("the next run waits, although there is a new file")
	}
	if err := server.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	wantShown(t, "after the run with the new file", other, OldRefuses, 0)
	assertBlob(t, ctx, to, "difs/1/abc", "text")
}

// What cannot be copied is counted and named, also when it could be copied before.
func TestFilesThatCannotBeReadKeepTheOldStorage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from := &unreadableStore{refusingStore: &refusingStore{DiskStore: newMigrationDiskStore(t), refuses: true}}
	to := newMigrationDiskStore(t)
	putBlobs(t, from.DiskStore, "text", firstRecording, secondRecording, "difs/1/abc", "chunks/abc")
	mustIndex(t, pool, from)
	server := newMoving(pool, &MoveRequest{}, from, to)
	run := func() error {
		t.Helper()
		server.paused = time.Time{}
		err := server.Move(ctx)
		if err == nil {
			t.Fatal("no error")
		}
		return err
	}
	run()
	wantShown(t, "all are copied", server, OldRefuses, 0)

	from.bad = []string{firstRecording, "difs/1/abc"}
	if err := run(); strings.Contains(err.Error(), "Stop using") || !strings.Contains(err.Error(), "2 files are not in the new one yet") {
		t.Errorf("error = %v, want none that recommends the stop", err)
	}
	for _, server := range []*MovingStore{server, newMoving(pool, &MoveRequest{}, from, to)} {
		shown := wantShown(t, "two cannot be read", server, OldMoving, 2)
		if shown.RefusedFiles != 2 || shown.FailedFiles != 2 || !slices.Contains(shown.FailedNames, "difs/1/abc") || !slices.Contains(shown.FailedNames, "replay/1/2026-10-08/") || len(shown.FailedNames) != 2 {
			t.Errorf("failed: %d, %q", shown.FailedFiles, shown.FailedNames)
		}
	}

	// Without the refusals, the two stay the only ones.
	from.refuses = false
	if err := run(); !strings.Contains(err.Error(), "2 files were not moved") {
		t.Errorf("error = %v", err)
	}
	if shown := wantShown(t, "the others are moved", server, OldMoving, 2); shown.FailedFiles != 2 {
		t.Errorf("failed: %d", shown.FailedFiles)
	}
	from.bad = nil
	if err := server.Move(ctx); err != nil || !finished(t, pool) {
		t.Errorf("the move does not end: %v", err)
	}
	if checkpoint, err := loadMigrationCheckpoint(ctx, pool); err != nil || checkpoint.Run != nil {
		t.Errorf("the finished move keeps %+v, %v", checkpoint.Run, err)
	}
}

// A recording without an entry stays, and so nobody may give the storage up as empty.
func TestAFileThatIsLeftOverKeepsTheOldStorage(t *testing.T) {
	ctx := context.Background()
	for name, age := range map[string]time.Duration{"left over": 48 * time.Hour, "too young": 0} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := &refusingStore{DiskStore: newMigrationDiskStore(t), refuses: true}, newMigrationDiskStore(t)
			putBlobs(t, from, "text", firstRecording)
			mustIndex(t, pool, from)
			putBlobs(t, from, "text", secondRecording)
			at := time.Now().Add(-age)
			if err := os.Chtimes(filepath.Join(from.dir, secondRecording), at, at); err != nil {
				t.Fatal(err)
			}
			server := newMoving(pool, &MoveRequest{}, from, to)
			if err := server.Move(ctx); err == nil || strings.Contains(err.Error(), "Stop using") {
				t.Errorf("error = %v, want one that does not recommend the stop", err)
			}
			wantShown(t, name, server, OldMoving, 1)
		})
	}
}

// changingTarget stores something else than it was given, of the same size.
type changingTarget struct {
	taker
	change func(key string)
}

func (s changingTarget) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error) {
	had, err := s.taker.take(ctx, key, source, size, mode)
	if err == nil {
		s.change(key)
	}
	return had, err
}

func TestAChangedCopyDoesNotReplaceTheOldFile(t *testing.T) {
	ctx := context.Background()
	for _, key := range []string{firstRecording, "replay/1/css/abcdef.gz", "bundles/1/abc/app.js.map", "difs/1/abc", "chunks/abc"} {
		for name, target := range map[string]func(*testing.T) (taker, func(string)){
			"disk": func(t *testing.T) (taker, func(string)) {
				disk := newMigrationDiskStore(t)
				return disk, func(key string) {
					if err := os.WriteFile(filepath.Join(disk.dir, key), []byte("tex!"), 0o600); err != nil {
						t.Error(err)
					}
				}
			},
			"S3": func(t *testing.T) (taker, func(string)) {
				f := newPartsFixture(t)
				return f.S3Store, func(key string) {
					f.fake.mu.Lock()
					defer f.fake.mu.Unlock()
					f.fake.objects[f.objectKey(key)] = []byte("tex!")
				}
			},
		} {
			t.Run(name+" "+key, func(t *testing.T) {
				pool, _ := testpg.New(t)
				from := newMigrationDiskStore(t)
				to, change := target(t)
				putBlobs(t, from, "text", key)
				mustIndex(t, pool, from)
				for range 2 { // the second run must not take the copy for an older file either
					if err := moveNowTo(ctx, pool, from, changingTarget{to, change}); err == nil {
						t.Error("no error")
					}
					assertBlob(t, ctx, from, key, "text")
				}
				if isRecording(key) {
					return // a new part can have come to it, so it is not deleted
				}
				if err := moveNowTo(ctx, pool, from, to); err != nil {
					t.Fatal(err)
				}
				assertBlob(t, ctx, to, key, "text")
				assertBlobMissing(t, ctx, from, key)
			})
		}
	}
}

func moveNowTo(ctx context.Context, pool *pgxpool.Pool, from BlobStore, to taker) error {
	return newMoving(pool, &MoveRequest{}, from, to).Move(ctx)
}
