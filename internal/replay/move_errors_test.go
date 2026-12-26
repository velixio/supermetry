package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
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
	if err == nil || !strings.Contains(err.Error(), "8 files were not moved and stay in the old storage: replay/1/2026-10-08/ (8); ") || strings.Contains(err.Error(), ".gz") {
		t.Fatalf("error = %v, want one with the number of files and their folder, but without the ID of a visit", err)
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

// badTarget takes files, but gives some of them back in another way.
type badTarget struct {
	taker
	open func(key string, file io.ReadCloser) (io.ReadCloser, error)
}

func (s badTarget) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	file, err := s.taker.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return s.open(key, file)
}

// Nothing is deleted in the old storage before the new one has given it back.
func TestAFileThatIsNotReadBackStays(t *testing.T) {
	ctx := context.Background()
	const sheet, artifact = "replay/1/css/abcdef.gz", "chunks/abc"
	text := func(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
	for name, open := range map[string]func(string) (io.ReadCloser, error){
		"cannot be opened": func(string) (io.ReadCloser, error) { return nil, errors.New("no answer") },
		"is not there":     func(string) (io.ReadCloser, error) { return nil, fs.ErrNotExist },
		"cannot be read to the end": func(string) (io.ReadCloser, error) {
			return io.NopCloser(io.MultiReader(strings.NewReader("te"), iotest.ErrReader(errors.New("read error")))), nil
		},
		"is cut off": func(string) (io.ReadCloser, error) { return text("tex"), nil },
		"is empty":   func(string) (io.ReadCloser, error) { return text(""), nil },
		"is another recording": func(key string) (io.ReadCloser, error) {
			if isRecording(key) {
				return text("other"), nil
			}
			return nil, errors.New("no answer")
		},
		"is another one of the same size": func(string) (io.ReadCloser, error) { return text("tex!"), nil },
		"is another one with this content, damaged": func(key string) (io.ReadCloser, error) {
			if isRecording(key) {
				return nil, errors.New("no answer")
			}
			return io.NopCloser(io.MultiReader(strings.NewReader("other"), iotest.ErrReader(errors.New("read error")))), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
			bad := []string{firstRecording, sheet, artifact}
			putBlobs(t, from, "text", append(bad, movedAtLast, "difs/1/abc")...)
			err := moveAll(ctx, pool, &MoveRequest{}, from, badTarget{to, func(key string, file io.ReadCloser) (io.ReadCloser, error) {
				if !slices.Contains(bad, key) {
					return file, nil
				}
				_ = file.Close()
				return open(key)
			}})
			if err == nil || !strings.Contains(err.Error(), "3 files were not moved") {
				t.Fatalf("error = %v", err)
			}
			for _, name := range []string{"replay/1/2026-10-08/", sheet, artifact} {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the error does not name %s: %v", name, err)
				}
			}
			for _, key := range bad {
				assertBlob(t, ctx, from, key, "text")
			}
			for _, key := range []string{movedAtLast, "difs/1/abc"} {
				assertBlob(t, ctx, to, key, "text")
				assertBlobMissing(t, ctx, from, key)
			}
			if finished(t, pool) {
				t.Error("the move is finished")
			}
			if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
				t.Fatal(err)
			}
			for _, key := range bad {
				assertBlob(t, ctx, to, key, "text")
				assertBlobMissing(t, ctx, from, key)
			}
		})
	}
}

// Neither an unreadable folder nor an unreadable waiting part keeps the others back.
func TestTheOthersAreMoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	ctx := context.Background()
	t.Run("folder", func(t *testing.T) {
		pool, _ := testpg.New(t)
		from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
		putBlobs(t, from, "text", firstRecording, movedAtLast, "chunks/abc", "difs/1/abc")
		mustIndex(t, pool, from)
		folder := filepath.Join(from.dir, "replay/1/2026-10-08")
		if err := os.Chmod(folder, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
		server := newMoving(pool, &MoveRequest{}, from, to)
		if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), "replay/1/2026-10-08/; ") || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("error = %v, want one with the folder", err)
		}
		for _, key := range []string{movedAtLast, "chunks/abc", "difs/1/abc"} {
			assertBlob(t, ctx, to, key, "text")
		}
		if finished(t, pool) {
			t.Error("the move is finished")
		}
		if err := os.Chmod(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := server.Move(ctx); err != nil {
			t.Fatal(err)
		}
		assertBlob(t, ctx, to, firstRecording, "text")
		assertLeft(t, pool, 0)
	})
	t.Run("waiting part", func(t *testing.T) {
		pool, _ := testpg.New(t)
		f, to := newPartsFixture(t), newMigrationDiskStore(t)
		f.add(t, f.S3Store, "one ")
		const other = "replay/8/2026-10-08/1.gz"
		if err := putPart(f.S3Store, other, "text"); err != nil {
			t.Fatal(err)
		}
		mustIndex(t, pool, f.S3Store)
		part, _ := f.spills.get(f.key)
		if err := os.Chmod(part.path, 0); err != nil {
			t.Fatal(err)
		}
		server := newMoving(pool, &MoveRequest{}, f.S3Store, to)
		if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), "1 files were not moved") || !strings.Contains(err.Error(), path.Dir(f.key)) {
			t.Fatalf("error = %v, want one with the folder of the recording", err)
		}
		assertBlob(t, ctx, to, other, "text")
		if err := os.Chmod(part.path, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := server.Move(ctx); err != nil {
			t.Fatal(err)
		}
		assertBlob(t, ctx, to, f.key, "one ")
		assertLeft(t, pool, 0)
	})
}

func TestTheErrorOfARunNamesNotTooManyFiles(t *testing.T) {
	var failed failedFiles
	if err := failed.err(); err != nil {
		t.Fatal(err)
	}
	first := errors.New("the first one")
	for i := range 3 * mostNames {
		failed.add(fmt.Sprintf("chunks/%d", i/2), first)
	}
	err := failed.err()
	if !errors.Is(err, first) || !strings.Contains(err.Error(), "60 files") || !strings.Contains(err.Error(), "chunks/19 (2), and 10 more places; ") {
		t.Fatal(err)
	}
}

// The server before this one adds a part to the old file after its copy, and this one to the
// new file. Whenever the move ends, each part is there once.
func TestARecordingThatGrowsInBothPlaces(t *testing.T) {
	ctx := context.Background()
	line := func(n int) string { return fmt.Sprintf("{\"n\":%d}\n", n) }
	part := func(n int) string { return string(gzipBody(t, []byte(line(n)))) }
	for name, open := range map[string]func(*testing.T) taker{
		"disk": func(t *testing.T) taker { return newMigrationDiskStore(t) },
		"S3":   func(t *testing.T) taker { return newPartsFixture(t).S3Store },
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), open(t)
			putBlobs(t, from, part(1), firstRecording)
			mustIndex(t, pool, from)
			add := func(store BlobStore, n int) {
				if _, err := store.Append(ctx, firstRecording, strings.NewReader(part(n))); err != nil {
					t.Fatal(err)
				}
				if s3, ok := store.(*S3Store); ok {
					if err := s3.CloseSession(ctx, firstRecording); err != nil {
						t.Fatal(err)
					}
				}
			}
			server := newMoving(pool, &MoveRequest{}, from, hookTaker{to, sync.OnceFunc(func() { add(from, 2); add(to, 3) })})
			for !finished(t, pool) {
				if err := server.Move(ctx); err != nil {
					t.Fatal(err)
				}
			}
			assertLeft(t, pool, 0)
			assertBlobMissing(t, ctx, from, firstRecording)
			file, err := to.Open(ctx, firstRecording)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			if got, err := io.ReadAll(NewConcatReader(file)); err != nil || string(got) != line(1)+line(2)+line(3) {
				t.Fatalf("read %q, %v", got, err)
			}
		})
	}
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
				_, err := store.take(ctx, key, source, 4, takeKeep)
				store.changes.RUnlock()
				if err != nil {
					t.Fatalf("%s, %q: %v", key, has, err)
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
		if _, err := f.take(ctx, sheet, source, 4, takeKeep); err != nil || uploads != 1 {
			t.Fatalf("take = %v with %d uploads, want one", err, uploads)
		}
		assertBlob(t, ctx, f.S3Store, sheet, "text")
	})
}
