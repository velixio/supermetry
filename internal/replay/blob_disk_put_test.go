package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A part that arrives while a file is written is never lost, and never in the middle.
func TestDiskPutIfAbsentAndAppend(t *testing.T) {
	ctx := context.Background()
	const key = "replay/1/2026-10-08/1.gz"
	store := newMigrationDiskStore(t)
	appended := false
	body := io.MultiReader(strings.NewReader("AAAA"), readerFunc(func([]byte) (int, error) {
		if !appended {
			appended = true
			if list, err := store.List(ctx, "replay"); err != nil || len(list) != 0 {
				t.Errorf("a file that is being written is listed: %v, %v", list, err)
			}
			if _, err := store.Append(ctx, key, strings.NewReader("BBBB")); err != nil {
				t.Error(err)
			}
		}
		return 0, io.EOF
	}), strings.NewReader("aaaa"))
	created, err := store.PutIfAbsent(ctx, key, body)
	if err != nil || created {
		t.Fatalf("PutIfAbsent = %v, %v; want the file of the part to stay", created, err)
	}
	assertBlob(t, ctx, store, key, "BBBB")

	if _, err := store.PutIfAbsent(ctx, "replay/1/2026-10-08/2.gz", io.MultiReader(strings.NewReader("A"), readerFunc(func([]byte) (int, error) {
		return 0, errors.New("cut off")
	}))); err == nil {
		t.Fatal("no error for a file that is cut off")
	}
	files, err := os.ReadDir(filepath.Join(store.dir, "replay/1/2026-10-08"))
	if err != nil || len(files) != 1 {
		t.Errorf("the folder has %v, %v; want only the recording", files, err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// Where hard links are missing.
func TestDiskRenameIfFree(t *testing.T) {
	ctx := context.Background()
	store := newMigrationDiskStore(t)
	putBlobs(t, store, "old", "replay/1/a")
	root, err := store.openRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for name, want := range map[string]bool{"replay/1/a": false, "replay/1/b": true} {
		file, incoming, err := createIncoming(root, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if got, err := store.renameIfFree(ctx, root, incoming, name); err != nil || got != want {
			t.Errorf("renameIfFree(%s) = %v, %v; want %v", name, got, err, want)
		}
	}
	assertBlob(t, ctx, store, "replay/1/a", "old")
}

func TestDiskLeftoversAreRemoved(t *testing.T) {
	store := newMigrationDiskStore(t)
	putBlobs(t, store, "text", "replay/1/a")
	folder := filepath.Join(store.dir, "replay/1")
	now := time.Now()
	for name, age := range map[string]time.Duration{strings.Repeat("A", 26): 25 * time.Hour, strings.Repeat("B", 26): time.Hour, "uploaded.js": 25 * time.Hour} {
		path := filepath.Join(folder, incomingPrefix+name)
		if err := errors.Join(os.WriteFile(path, nil, 0o600), os.Chtimes(path, now, now.Add(-age))); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := store.List(context.Background(), "replay"); err != nil || len(list) != 2 {
		t.Errorf("List = %v, %v; want only the finished files", list, err)
	}
	files, err := os.ReadDir(folder)
	if err != nil || len(files) != 3 || files[0].Name() != incomingPrefix+strings.Repeat("B", 26) {
		t.Errorf("the folder has %v, %v; want the files and the new one that is being written", files, err)
	}
}

func TestDiskWalkGoesOnAfterARemovedFolder(t *testing.T) {
	ctx := context.Background()
	store := newMigrationDiskStore(t)
	for folder := range 3 {
		for file := range 200 { // several reads of each folder
			if _, err := store.Append(ctx, fmt.Sprintf("replay/%d/%d", folder, file), strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	seen, removed := map[string]int{}, ""
	if err := store.Walk(ctx, "replay", func(blob BlobInfo) error {
		folder := filepath.Dir(blob.Key)
		if seen[folder]++; removed == "" {
			removed = folder
			return os.RemoveAll(filepath.Join(store.dir, folder))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for folder, files := range seen {
		if folder != removed && files != 200 {
			t.Errorf("%s: %d files, want 200", folder, files)
		}
	}
	if len(seen) != 3 {
		t.Errorf("files of %d folders, want 3", len(seen))
	}
}

func TestFolderSyncError(t *testing.T) {
	for _, err := range []error{nil, syscall.EINVAL, syscall.ENOTSUP, syscall.ENOSYS} {
		if got := folderSyncError(err); got != nil {
			t.Errorf("%v: %v, want none", err, got)
		}
	}
	if folderSyncError(syscall.EIO) == nil {
		t.Error("a failed write is not reported")
	}
}
