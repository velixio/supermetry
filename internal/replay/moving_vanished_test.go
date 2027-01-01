package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// begunMove returns a move that has taken nothing yet: its new storage fails for each file.
func begunMove(t *testing.T, keys ...string) (pool *pgxpool.Pool, from, to *DiskStore, server *MovingStore) {
	t.Helper()
	pool, _ = testpg.New(t)
	from, to = newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", keys...)
	mustIndex(t, pool, from)
	if err := newMoving(pool, &MoveRequest{}, from, &failAfterStore{taker: to}).Move(t.Context()); err == nil {
		t.Fatal("no error")
	}
	return pool, from, to, newMoving(pool, &MoveRequest{}, from, to)
}

func lookAtOld(t *testing.T, server *MovingStore, want OldState) {
	t.Helper()
	shown := &OldStorage{State: OldNotBegun}
	if shown.Look(t.Context(), server); shown.State != want || shown.CanStop() != (want == OldUnreachable) {
		t.Errorf("state %s, stop offered %v; want %s", shown.State, shown.CanStop(), want)
	}
}

// The marker can be on a disk that is there, and the files on one below it that is not.
func TestDeletionsWaitForTheFilesOfAMove(t *testing.T) {
	ctx := t.Context()
	_, from, _, server := begunMove(t, firstRecording, secondRecording)
	mount := unmount(t, from, "replay")
	for name, remove := range map[string]func(context.Context, string) (int64, error){secondRecording: server.Delete, "replay/1/": server.DeletePrefix} {
		if _, err := remove(ctx, name); !OnlyOld(err) || !strings.Contains(err.Error(), errVanished.Error()) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if server.oldRefuses.Load() {
		t.Error("it counts as a storage that refuses deletions")
	}
	lookAtOld(t, server, OldUnreachable)
	mount()
	lookAtOld(t, server, OldMoving)
	if _, err := server.DeletePrefix(ctx, "replay/"); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, from, firstRecording)
	if _, err := server.Delete(ctx, secondRecording); err != nil {
		t.Errorf("after the last deletion: %v", err)
	}
	lookAtOld(t, server, OldMoving)
}

// A run does not end the move, and does not take the copies back, when the disk goes away.
func TestAMoveDoesNotEndWithoutTheFiles(t *testing.T) {
	for name, at := range map[string]string{"after the first file": firstRecording, "after the last file": secondRecording} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool, from, to, _ := begunMove(t, firstRecording, secondRecording, "difs/1/abc")
			var mount func()
			server := newMoving(pool, &MoveRequest{}, from, afterCopy{to, func(key string) {
				if key == at && mount == nil {
					mount = unmount(t, from, "replay")
				}
			}})
			if err := server.Move(ctx); err == nil || finished(t, pool) {
				t.Fatalf("error = %v, finished %v", err, finished(t, pool))
			}
			assertBlob(t, ctx, to, at, "text")
			if mount == nil {
				t.Fatal("nothing was copied")
			}
			mount()
			if err := server.Move(ctx); err != nil || !finished(t, pool) {
				t.Fatalf("error = %v, finished %v", err, finished(t, pool))
			}
			for _, key := range []string{firstRecording, secondRecording, "difs/1/abc"} {
				assertBlob(t, ctx, to, key, "text")
				assertBlobMissing(t, ctx, from, key)
			}
			var kinds int
			if err := pool.QueryRow(ctx, `select count(*) from old_storage_kinds`).Scan(&kinds); err != nil || kinds != 0 {
				t.Errorf("%d kinds are left, %v", kinds, err)
			}
		})
	}
}

// sortedDisk lists its files by name, and not as the file system has them.
type sortedDisk struct{ *DiskStore }

func (s sortedDisk) listReadable(ctx context.Context, prefix string, skipped func(string, error)) ([]BlobInfo, error) {
	blobs, err := s.DiskStore.listReadable(ctx, prefix, skipped)
	slices.SortFunc(blobs, func(a, b BlobInfo) int { return strings.Compare(a.Key, b.Key) })
	return blobs, err
}

// What a finished move has left is still needed after a count that finds nothing.
func TestTheFilesThatAMoveHasLeftVanish(t *testing.T) {
	const unknown = "replay/1/2026-10-08/0.gz" // stays, and comes before the one that is moved
	ctx := t.Context()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	mustIndex(t, pool, from)
	putBlobs(t, from, "text", unknown)
	old := time.Now().Add(-2 * indexDelay)
	if err := os.Chtimes(filepath.Join(from.dir, unknown), old, old); err != nil {
		t.Fatal(err)
	}
	server := newMoving(pool, &MoveRequest{}, sortedDisk{from}, to)
	if err := server.Move(ctx); err != nil || !finished(t, pool) {
		t.Fatalf("error = %v", err)
	}
	mount := unmount(t, from, "replay")
	server.recount.Store(true)
	if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), errVanished.Error()) {
		t.Errorf("error = %v", err)
	}
	lookAtOld(t, server, OldUnreachable)
	mount()
	if _, err := server.Delete(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	if err := server.Move(ctx); err != nil {
		t.Fatal(err)
	}
	if old, err := server.markedOld(ctx); err != nil || old != nil {
		t.Errorf("the old storage is still needed: %v, %v", old, err)
	}
}

// The move has a list of the files. To look through the folders for each deletion can take long.
func TestAMoveLooksThroughNoFolders(t *testing.T) {
	pool, _ := testpg.New(t)
	var walks atomic.Int32
	from, to := &changedDisk{DiskStore: newMigrationDiskStore(t)}, newMigrationDiskStore(t)
	from.walk = func(ctx context.Context, _ string) error {
		walks.Add(1)
		<-ctx.Done()
		return ctx.Err()
	}
	var names []string
	for i := range 2*witnessLook + 50 {
		names = append(names, fmt.Sprintf("bundles/1/%03d/x", i))
	}
	names = append(names, firstRecording, secondRecording, "difs/1/abc")
	putBlobs(t, from.DiskStore, "text", names...)
	mustIndex(t, pool, from.DiskStore)
	copied := 0
	server := newMoving(pool, &MoveRequest{}, from, &failAfterStore{taker: to, remaining: 200})
	if err := server.Move(t.Context()); err == nil {
		t.Fatal("no error")
	}
	server = newMoving(pool, &MoveRequest{}, from, afterCopy{to, func(string) { copied++ }})
	if err := server.Move(t.Context()); err != nil || !finished(t, pool) {
		t.Fatalf("error = %v", err)
	}
	if walks.Load() != 0 || copied != len(names)-200 {
		t.Errorf("%d walks for %d files", walks.Load(), copied)
	}
	for _, key := range names {
		assertBlobMissing(t, t.Context(), from.DiskStore, key)
	}
	var kinds int
	if err := pool.QueryRow(t.Context(), `select count(*) from old_storage_kinds`).Scan(&kinds); err != nil || kinds != 0 {
		t.Errorf("%d kinds are left, %v", kinds, err)
	}
}

// The list of the move still has what a person deletes meanwhile, so the last file can be another.
func TestAMoveEndsWhenItsLastFilesAreDeleted(t *testing.T) {
	const third = "replay/2/2026-10-08/3.gz"
	for _, name := range []string{third, "replay/2/"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool, from, to, _ := begunMove(t, firstRecording, secondRecording, third)
			var server *MovingStore
			deleted := false
			// By name, so that the files to delete are not the ones being copied.
			server = newMoving(pool, &MoveRequest{}, sortedDisk{from}, afterCopy{to, func(string) {
				if !deleted {
					deleted = true
					remove := server.Delete
					if strings.HasSuffix(name, "/") {
						remove = server.DeletePrefix
					}
					if _, err := remove(ctx, name); err != nil {
						t.Error(err)
					}
				}
			}})
			if err := server.Move(ctx); err != nil || !finished(t, pool) {
				t.Fatalf("error = %v", err)
			}
			assertBlobMissing(t, ctx, to, third)
			assertBlob(t, ctx, to, secondRecording, "text")
		})
	}
}

// An old storage that is slow to look through is not away.
func TestTheStateOfASlowOldStorage(t *testing.T) {
	pool, disk, to, _ := begunMove(t, firstRecording)
	from := &changedDisk{DiskStore: disk, walk: func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }}
	lookAtOld(t, newMoving(pool, &MoveRequest{}, from, to), OldMoving)
}

// refuseOne is an old storage that does not delete one file.
type refuseOne struct {
	sortedDisk
	key string
}

func (s refuseOne) Delete(ctx context.Context, key string) (int64, error) {
	if key == s.key {
		return 0, fs.ErrPermission
	}
	return s.sortedDisk.Delete(ctx, key)
}

// An earlier file stays in the old storage, and the last one is moved. Without its disk, the next
// run must not take the kind for emptied.
func TestAFileThatStayedIsNotForgotten(t *testing.T) {
	for _, how := range []string{"failed", "young", "refused", "last refused", "folder unreadable"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %v", how, restart), func(t *testing.T) {
				t.Parallel()
				if how == "folder unreadable" && os.Geteuid() == 0 {
					t.Skip("root can read every folder")
				}
				ctx := t.Context()
				first := firstRecording
				if how == "folder unreadable" {
					first = "replay/0/2026-10-08/1.gz"
				}
				pool, from, to, _ := begunMove(t, first, secondRecording)
				var source BlobStore = sortedDisk{from}
				var target taker = to
				stays := first
				switch how {
				case "failed":
					target = &failForStore{taker: to, key: first}
				case "young":
					mustExec(t, pool, `delete from replay_sessions where blob_key=$1`, first)
				case "refused":
					source = refuseOne{sortedDisk{from}, first}
				case "last refused":
					source, stays = refuseOne{sortedDisk{from}, secondRecording}, secondRecording
				case "folder unreadable":
					folder := filepath.Join(from.dir, "replay/0")
					if err := os.Chmod(folder, 0); err != nil {
						t.Fatal(err)
					}
					defer func() { _ = os.Chmod(folder, 0o700) }()
				}
				server := newMoving(pool, &MoveRequest{}, source, target)
				_ = server.Move(ctx) // it is not finished, and a young file is no error
				if how == "folder unreadable" {
					if err := os.Chmod(filepath.Join(from.dir, "replay/0"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				assertBlob(t, ctx, from, stays, "text")
				mount := unmount(t, from, "replay")
				if restart {
					server = newMoving(pool, &MoveRequest{}, sortedDisk{from}, to)
				}
				server.paused = time.Time{}
				if err := server.Move(ctx); err == nil || finished(t, pool) {
					t.Errorf("without the disk: error = %v, finished %v", err, finished(t, pool))
				}
				if _, err := server.Delete(ctx, stays); !OnlyOld(err) {
					t.Errorf("a deletion without the disk: %v", err)
				}
				mount()
				if _, err := newMoving(pool, &MoveRequest{}, from, to).Delete(ctx, stays); err != nil {
					t.Error(err)
				}
				assertBlobMissing(t, ctx, from, stays)
			})
		}
	}
}

// A person's deletion has time left after a look that takes too long.
func TestADeletionDuringAMoveWithASlowLook(t *testing.T) {
	t.Parallel()
	pool, disk, to, _ := begunMove(t, firstRecording, secondRecording)
	from := &changedDisk{DiskStore: disk, walk: func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }}
	server := newMoving(pool, &MoveRequest{}, from, to)
	server.oldWait = 8 * time.Second
	if _, err := server.Delete(t.Context(), secondRecording); err != nil {
		t.Error(err)
	}
	assertBlobMissing(t, t.Context(), disk, secondRecording)
	assertBlob(t, t.Context(), disk, firstRecording, "text")
}

// lastDisk is an old storage in which something happens with the deletion of the second recording.
type lastDisk struct {
	sortedDisk
	with func() error
	list func() error
	walk func() error
	open func() error
}

func (s *lastDisk) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.open != nil && isMoved(key) {
		if err := s.open(); err != nil {
			return nil, err
		}
	}
	return s.sortedDisk.Open(ctx, key)
}

func (s *lastDisk) Delete(ctx context.Context, key string) (int64, error) {
	if key == secondRecording {
		if err := s.with(); err != nil {
			return 0, err
		}
	}
	return s.sortedDisk.Delete(context.WithoutCancel(ctx), key)
}

func (s *lastDisk) listReadable(ctx context.Context, prefix string, skipped func(string, error)) ([]BlobInfo, error) {
	if s.list != nil {
		if err := s.list(); err != nil {
			return nil, err
		}
	}
	return s.sortedDisk.listReadable(ctx, prefix, skipped)
}

func (s *lastDisk) Walk(ctx context.Context, prefix string, visit func(BlobInfo) error) error {
	if s.walk != nil && prefix == "replay/" {
		return s.walk()
	}
	return s.sortedDisk.Walk(ctx, prefix, visit)
}

// A run can be stopped before it looks at the old storage again, and a file can come meanwhile.
func TestTheNoteAboutTheLastFileOfAMove(t *testing.T) {
	const other = "replay/0/2026-10-08/3.gz"
	for _, how := range []string{"one failed, stopped", "folder unreadable, stopped", "last refused, stopped", "last refused, slow, stopped", "another comes", "another comes, folder unreadable", "another comes, no list", "noted before, no look"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(how, "unreadable") && os.Geteuid() == 0 {
				t.Skip("root can read every folder")
			}
			keys := []string{firstRecording, secondRecording}
			if how == "folder unreadable, stopped" {
				keys = append(keys, other)
			}
			pool, disk, to, _ := begunMove(t, keys...)
			from := &lastDisk{sortedDisk: sortedDisk{disk}}
			folder := filepath.Join(disk.dir, "replay/0")
			lock := func() error { return os.Chmod(folder, 0) }
			unlock := func() { _ = os.Chmod(folder, 0o700) }
			defer unlock()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var target taker = to
			var deleted atomic.Bool
			from.with = func() error {
				if deleted.Store(true); strings.HasSuffix(how, "stopped") {
					stop()
					if strings.HasPrefix(how, "last refused") {
						return fs.ErrPermission
					}
					return nil
				}
				putBlobs(t, disk, "text", other)
				if how == "another comes, folder unreadable" {
					return lock()
				}
				return nil
			}
			switch how {
			case "one failed, stopped":
				target = &failForStore{taker: to, key: firstRecording}
			case "folder unreadable, stopped":
				if err := lock(); err != nil {
					t.Fatal(err)
				}
			case "last refused, slow, stopped":
				from.open = func() error {
					if deleted.Load() { // the check takes all its time
						time.Sleep(surveyWait + 100*time.Millisecond)
						return errors.New("injected read failure")
					}
					return nil
				}
			case "another comes, no list":
				from.list = func() error {
					if deleted.Load() {
						return errors.New("injected listing failure")
					}
					return nil
				}
			case "noted before, no look":
				mustExec(t, pool, `update old_storage_kinds set emptying=true`)
				var looked atomic.Bool
				from.walk = func() error { looked.Store(true); return errors.New("injected listing failure") }
				from.open = func() error {
					if looked.Load() { // the move has begun with the first file
						stop()
					}
					return errors.New("injected read failure")
				}
			}
			if err := newMoving(pool, &MoveRequest{}, from, target).Move(ctx); err == nil && finished(t, pool) {
				t.Fatal("finished")
			}
			if how != "noted before, no look" && !deleted.Load() {
				t.Error("the last file was not deleted")
			}
			unlock()
			unmount(t, disk, "replay")
			if err := newMoving(pool, &MoveRequest{}, disk, to).Move(t.Context()); err == nil || finished(t, pool) {
				t.Errorf("without the disk: error = %v, finished %v", err, finished(t, pool))
			}
		})
	}
}

// An older version has finished a move that left files, and has not remembered them.
func TestFilesLeftByAnOlderVersionAreRemembered(t *testing.T) {
	t.Parallel()
	const unknown = "replay/1/2026-10-08/0.gz"
	ctx := t.Context()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	mustIndex(t, pool, from)
	putBlobs(t, from, "text", unknown)
	old := time.Now().Add(-2 * indexDelay)
	if err := os.Chtimes(filepath.Join(from.dir, unknown), old, old); err != nil {
		t.Fatal(err)
	}
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `delete from old_storage_kinds`)
	server := newMoving(pool, &MoveRequest{}, from, to)
	if err := server.Move(ctx); err != nil { // the count after the start
		t.Fatal(err)
	}
	mount := unmount(t, from, "replay")
	server.recount.Store(true)
	if err := server.Move(ctx); !errors.Is(err, errVanished) {
		t.Errorf("a count without the disk: %v", err)
	}
	if _, err := server.Delete(ctx, unknown); !OnlyOld(err) {
		t.Errorf("a deletion without the disk: %v", err)
	}
	mount()
	if _, err := server.Delete(ctx, unknown); err != nil {
		t.Error(err)
	}
	assertBlobMissing(t, ctx, from, unknown)
}

// listedDisk is an old storage in which something happens right after the list of the recordings.
type listedDisk struct {
	sortedDisk
	after func()
}

func (s *listedDisk) List(ctx context.Context, prefix string) ([]BlobInfo, error) {
	blobs, err := s.sortedDisk.List(ctx, prefix)
	if s.after != nil && prefix == "replay" {
		s.after()
	}
	return blobs, err
}

// A deletion that was stopped has left its note, and the disk goes away between the list and the look.
func TestADiskThatGoesAwayDuringTheCountIsNotForgotten(t *testing.T) {
	t.Parallel()
	const unknown = "replay/1/2026-10-08/0.gz"
	ctx := t.Context()
	pool, _ := testpg.New(t)
	disk, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	from := &listedDisk{sortedDisk: sortedDisk{disk}}
	putBlobs(t, disk, "text", firstRecording)
	mustIndex(t, pool, disk)
	putBlobs(t, disk, "text", unknown)
	old := time.Now().Add(-2 * indexDelay)
	if err := os.Chtimes(filepath.Join(disk.dir, unknown), old, old); err != nil {
		t.Fatal(err)
	}
	server := newMoving(pool, &MoveRequest{}, from, to)
	if err := server.Move(ctx); err != nil || !finished(t, pool) {
		t.Fatalf("error = %v", err)
	}
	mustExec(t, pool, `update old_storage_kinds set emptying=true`)
	var mount func()
	from.after = func() {
		if mount == nil {
			mount = unmount(t, disk, "replay")
		}
	}
	server.recount.Store(true)
	if err := server.Move(ctx); err != nil {
		t.Error(err)
	}
	if mount == nil {
		t.Fatal("the count made no list")
	}
	if _, err := server.Delete(ctx, unknown); !OnlyOld(err) {
		t.Errorf("a deletion without the disk: %v", err)
	}
	server.recount.Store(true)
	if err := server.Move(ctx); !errors.Is(err, errVanished) {
		t.Errorf("a count without the disk: %v", err)
	}
	mount()
	if _, err := server.Delete(ctx, unknown); err != nil {
		t.Error(err)
	}
	assertBlobMissing(t, ctx, disk, unknown)
}
