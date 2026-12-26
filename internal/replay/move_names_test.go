package replay

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"supermetry/internal/testpg"
)

// Some tools make an empty object for a folder. On a disk, a file with that name would be
// in the way of all others.
func TestFolderObjectsAreNotMoved(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	f, to := newPartsFixture(t), newMigrationDiskStore(t)
	keys := []string{firstRecording, "bundles/1/abc/x"}
	putBlobs(t, f.S3Store, "text", keys...)
	folders := []string{"replay/", "replay/1/", "bundles/"}
	f.fake.mu.Lock()
	for _, folder := range folders {
		f.fake.objects[folder] = nil
	}
	f.fake.mu.Unlock()
	if err := moveAll(ctx, pool, &MoveRequest{}, f.S3Store, to); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		assertBlob(t, ctx, to, key, "text")
	}
	if !finished(t, pool) {
		t.Error("the move is not finished")
	}
	assertLeft(t, pool, 0)
	f.fake.mu.Lock()
	defer f.fake.mu.Unlock()
	for _, folder := range folders {
		if _, ok := f.fake.objects[folder]; !ok {
			t.Errorf("the object %s is gone", folder)
		}
	}
}

func TestAFileKeepsItsExactName(t *testing.T) {
	ctx := context.Background()
	for _, key := range []string{"difs/", "difs//abc", "difs/./abc"} {
		if _, err := new(MovingStore).moveBlob(ctx, newPartsFixture(t).S3Store, newMigrationDiskStore(t), key, takeKeep, new(atomic.Bool)); err == nil || !strings.Contains(err.Error(), errUnstorable.Error()) {
			t.Errorf("%s: error = %v, want %v", key, err, errUnstorable)
		}
	}
}

func TestAWholeStyleSheetIsNotReplacedByACutOne(t *testing.T) {
	ctx := context.Background()
	sheet := CSSKey(1, "abcdef")
	for name, target := range map[string]func(*testing.T) BlobStore{
		"disk": func(t *testing.T) BlobStore { return newMigrationDiskStore(t) },
		"S3":   func(t *testing.T) BlobStore { return newPartsFixture(t).S3Store },
	} {
		for old, want := range map[string]string{"whole sty": "whole style sheet", "another": "whole style sheet", "whole style sheet and more": "whole style sheet and more"} {
			t.Run(name+", "+old, func(t *testing.T) {
				pool, _ := testpg.New(t)
				from, to := newMigrationDiskStore(t), target(t)
				putBlobs(t, from, old, sheet)
				putBlobs(t, to, "whole style sheet", sheet)
				if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
					t.Fatal(err)
				}
				assertBlob(t, ctx, to, sheet, want)
				if want != old { // one of the two can be damaged
					assertBlob(t, ctx, from, sheet, old)
					assertLeft(t, pool, 1)
					return
				}
				assertBlobMissing(t, ctx, from, sheet)
				assertLeft(t, pool, 0)
			})
		}
	}
}

// The client of the storage refuses such a name before any request.
func TestNamesThatS3CannotHave(t *testing.T) {
	ctx := context.Background()
	for name, key := range map[string]string{
		"long":      "bundles/1/abc/" + strings.Repeat(strings.Repeat("x", 200)+"/", 6) + "a",
		"not UTF-8": "bundles/1/abc/\xff",
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, f := newMigrationDiskStore(t), newPartsFixture(t)
			putBlobs(t, from, "text", key, "chunks/abc")
			if err := moveAll(ctx, pool, &MoveRequest{}, from, f.S3Store); err != nil {
				t.Fatal(err)
			}
			if !finished(t, pool) {
				t.Error("the move is not finished")
			}
			assertLeft(t, pool, 1)
			assertBlob(t, ctx, f.S3Store, "chunks/abc", "text")
			moving := newMoving(pool, &MoveRequest{}, from, f.S3Store)
			assertBlob(t, ctx, moving, key, "text")
			if _, err := moving.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
			assertBlobMissing(t, ctx, from, key)
		})
	}
}

// The disk goes away after the last file was copied and before the last look.
func TestADiskThatGoesAwayDoesNotEndTheMove(t *testing.T) {
	ctx := context.Background()
	for _, files := range [][]string{{firstRecording}, {firstRecording, secondRecording, "chunks/abc"}} {
		pool, _ := testpg.New(t)
		from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
		putBlobs(t, from, "text", files...)
		copies := 0
		err := moveAll(ctx, pool, &MoveRequest{}, &emptyAfterDelete{DiskStore: from}, afterCopy{to, func(string) { copies++ }})
		if err == nil || !strings.Contains(err.Error(), "mounted") {
			t.Errorf("%d files: error = %v, want one about the disk", len(files), err)
		}
		if finished(t, pool) || copies != 1 {
			t.Errorf("%d files: finished %v after %d copies", len(files), finished(t, pool), copies)
		}
	}
}

// emptyAfterDelete shows an empty folder after the first file was moved.
type emptyAfterDelete struct{ *DiskStore }

func (s *emptyAfterDelete) Delete(ctx context.Context, key string) (int64, error) {
	freed, err := s.DiskStore.Delete(ctx, key)
	if err == nil {
		err = os.Rename(s.dir, s.dir+"-disk")
	}
	if err == nil {
		err = os.Mkdir(s.dir, 0o750)
	}
	return freed, err
}
