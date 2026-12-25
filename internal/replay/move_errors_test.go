package replay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"supermetry/internal/testpg"
)

const movedAtLast = "replay/9/2026-10-08/1.gz"

// A name that the new storage cannot have, for every kind of file: the others are moved,
// and the move ends.
func TestAFileThatCannotBeStoredIsLeftBehind(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct {
		keys []string
		left int
	}{
		"long name":               {[]string{"bundles/1/abc/" + strings.Repeat("x", 300)}, 1},
		"long name of a folder":   {[]string{"bundles/1/abc/" + strings.Repeat("x", 300) + "/a"}, 1},
		"file and folder":         {[]string{"bundles/1/abc/a", "bundles/1/abc/a/b"}, 1},
		"folder and file":         {[]string{"difs/1/a/b", "bundles/1/a/b/c", "bundles/1/a/b"}, 1},
		"recordings":              {[]string{"replay/1/2026-10-08/" + strings.Repeat("1", 300) + ".gz"}, 1},
		"many of them in the way": {[]string{"bundles/a", "bundles/a/1", "bundles/a/2", "bundles/a/3", "bundles/a/4", "bundles/a/5", "bundles/a/6", "bundles/a/7"}, 7},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			f, to := newPartsFixture(t), newMigrationDiskStore(t)
			putBlobs(t, f.S3Store, "text", append(test.keys, movedAtLast, "remote-symbols/electron/id")...)
			if err := moveAll(ctx, pool, &MoveRequest{}, f.S3Store, to); err != nil {
				t.Fatal(err)
			}
			assertBlob(t, ctx, to, movedAtLast, "text")
			assertBlob(t, ctx, to, "remote-symbols/electron/id", "text")
			assertLeft(t, pool, test.left)
			rest, err := listMoved(ctx, f.S3Store)
			if err != nil || len(rest) != test.left {
				t.Errorf("the old storage has %d files, %v; want %d", len(rest), err, test.left)
			}
			if markers, err := f.List(ctx, moveFolder); err != nil || len(markers) != 1 {
				t.Errorf("markers = %v, %v; want one, because files are left", markers, err)
			}
		})
	}
}

// failingSource cannot read some files.
type failingSource struct {
	*DiskStore
	broken func(key string) bool
	tried  int
}

func (s *failingSource) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.broken(key) {
		s.tried++
		return nil, errors.New("read error at " + key)
	}
	return s.DiskStore.Open(ctx, key)
}

func TestAnUnreadableFileDoesNotStopTheMove(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	var bad []string
	for _, name := range strings.Fields("1 2 3 4 5 6 7 8") {
		bad = append(bad, "replay/1/2026-10-08/"+name+".gz")
	}
	putBlobs(t, from, "text", append(bad, movedAtLast, "chunks/abc")...)
	source := &failingSource{DiskStore: from, broken: func(key string) bool { return strings.HasPrefix(key, "replay/1/") }}
	err := moveAll(ctx, pool, &MoveRequest{}, source, to)
	if err == nil || !strings.Contains(err.Error(), "8 files were not moved") || strings.Contains(err.Error(), "replay/1") {
		t.Fatalf("error = %v, want one with the number of files and no name", err)
	}
	assertBlob(t, ctx, to, movedAtLast, "text")
	assertBlob(t, ctx, to, "chunks/abc", "text")

	source.broken = func(string) bool { return false }
	if err := moveAll(ctx, pool, &MoveRequest{}, source, to); err != nil {
		t.Fatal(err)
	}
	for _, key := range bad {
		assertBlob(t, ctx, to, key, "text")
	}
	assertLeft(t, pool, 0)
}

func TestMoveStopsWhenAStorageIsGone(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, f := newMigrationDiskStore(t), newPartsFixture(t)
	var keys []string
	for i := range 30 {
		keys = append(keys, "chunks/"+strings.Repeat("a", i+1))
	}
	putBlobs(t, from, "text", keys...)
	uploads := 0
	f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || strings.Contains(r.URL.Path, moveFolder) && uploads == 0 {
			return false
		}
		uploads++
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusForbidden)
		return true
	})
	err := moveAll(ctx, pool, &MoveRequest{}, from, f.S3Store)
	if err == nil || !strings.Contains(err.Error(), "errors in a row") {
		t.Fatalf("error = %v, want a stop", err)
	}
	if uploads != errorsInARow+1 { // and the marker
		t.Errorf("%d uploads, want %d", uploads, errorsInARow+1)
	}
}

// A file that is not a recording is compared without the lock that recordings need, and
// one that stays is as good as new for the clean-up.
func TestKeptFiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sheet := CSSKey(1, "abcdef")
	old := time.Now().Add(-100 * 24 * time.Hour)
	source := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("text")), nil }
	modified := func(t *testing.T, store BlobStore, key string) time.Time {
		blobs, err := store.List(ctx, strings.Split(key, "/")[0])
		if err != nil || len(blobs) != 1 {
			t.Fatalf("%v, %v", blobs, err)
		}
		return blobs[0].Modified
	}

	t.Run("disk", func(t *testing.T) {
		for _, key := range []string{sheet, "difs/1/abc"} {
			for _, has := range []string{"text", "other", "te", ""} {
				store := newMigrationDiskStore(t)
				if has != "" {
					putBlobs(t, store, has, key)
					root, err := store.openRoot()
					if err != nil {
						t.Fatal(err)
					}
					if err := errors.Join(root.Chtimes(key, old, old), root.Close()); err != nil {
						t.Fatal(err)
					}
				}
				store.changes.RLock() // a recording is being written
				taken, err := store.take(ctx, key, source, 4, takeKeep)
				store.changes.RUnlock()
				if err != nil || !taken {
					t.Fatalf("%s, %q: %v, %v", key, has, taken, err)
				}
				want := "text"
				if has == "other" {
					want = has
				}
				assertBlob(t, ctx, store, key, want)
				if age := time.Since(modified(t, store, key)); age > time.Hour {
					t.Errorf("%s, %q: the file is %s old", key, has, age)
				}
			}
		}
	})
	t.Run("S3", func(t *testing.T) {
		f := newPartsFixture(t)
		putBlobs(t, f.S3Store, "text", sheet)
		f.fake.mu.Lock()
		for key := range f.fake.objects {
			f.fake.modified[key] = old
		}
		f.fake.mu.Unlock()
		uploads := 0
		f.fake.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPut {
				uploads++
			}
			return false
		})
		if taken, err := f.take(ctx, sheet, source, 4, takeKeep); err != nil || !taken || uploads != 1 {
			t.Fatalf("take = %v, %v with %d uploads, want one", taken, err, uploads)
		}
		assertBlob(t, ctx, f.S3Store, sheet, "text")
	})
}
