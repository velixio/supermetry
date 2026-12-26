package replay

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"

	"supermetry/internal/testpg"
)

const goodText = "a text of some size"

var (
	goodChunk  = "chunks/" + hexSHA1(goodText)
	namedFiles = []string{"replay/1/css/abcdef.gz", "bundles/1/abc/app.js.map", "difs/1/abc", "chunks/abc", goodChunk}
)

func hexSHA1(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func textOf(store BlobStore, key string) string {
	reader, err := store.Open(context.Background(), key)
	if err != nil {
		return "error: " + err.Error()
	}
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	if err != nil {
		return "error: " + err.Error()
	}
	return string(raw)
}

func replaceBlob(t *testing.T, store BlobStore, key, text string) {
	t.Helper()
	if disk, ok := store.(*DiskStore); ok {
		if err := os.WriteFile(filepath.Join(disk.dir, key), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	s3 := store.(*S3Store)
	if _, err := s3.client.PutObject(context.Background(), s3.bucket, s3.objectKey(key), strings.NewReader(text), int64(len(text)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
}

// damagingTarget changes the first file that it stores, and then calls after.
type damagingTarget struct {
	taker
	t       *testing.T
	after   func() error
	refuses bool // to delete
}

func (s *damagingTarget) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error) {
	had, err := s.taker.take(ctx, key, source, size, mode)
	if err != nil || s.after == nil {
		return had, err
	}
	after := s.after
	s.after = nil
	replaceBlob(s.t, s.taker, key, "a text of same size")
	return had, after()
}

func (s *damagingTarget) Delete(ctx context.Context, key string) (int64, error) {
	if s.refuses && !strings.HasPrefix(key, moveFolder) {
		return 0, errors.New("no answer")
	}
	return s.taker.Delete(ctx, key)
}

// noSizeOnce fails once to tell the size of a file.
type noSizeOnce struct {
	BlobStore
	fail bool
}

func (s *noSizeOnce) Size(ctx context.Context, key string) (int64, error) {
	if s.fail {
		s.fail = false
		return 0, errors.New("no answer")
	}
	return blobSize(ctx, s.BlobStore, key)
}

// The new storage gets a damaged copy, and something goes wrong before it is compared. No later
// run deletes the good file for it.
func TestADamagedCopyNeverReplacesTheGoodFile(t *testing.T) {
	open := map[string]func(t *testing.T) taker{
		"disk": func(t *testing.T) taker { return newMigrationDiskStore(t) },
		"S3":   func(t *testing.T) taker { return newPartsFixture(t).S3Store },
	}
	for _, places := range [][2]string{{"disk", "disk"}, {"disk", "S3"}, {"S3", "disk"}, {"S3", "S3"}} {
		for _, how := range []string{"killed", "stopped", "no size", "not deleted, restart", "answer lost, restart", "nothing else"} {
			for _, key := range namedFiles {
				t.Run(places[0]+" to "+places[1]+"/"+how+"/"+key, func(t *testing.T) {
					t.Parallel()
					pool, _ := testpg.New(t)
					base, to := open[places[0]](t), open[places[1]](t)
					putBlobs(t, base, goodText, key)
					from := &noSizeOnce{BlobStore: base}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					target := &damagingTarget{taker: to, t: t}
					killed := errors.New("killed")
					target.after = map[string]func() error{
						"killed":               func() error { panic(killed) },
						"stopped":              func() error { cancel(); return nil },
						"no size":              func() error { from.fail = true; return nil },
						"not deleted, restart": func() error { target.refuses = true; return nil },
						"answer lost, restart": func() error { return errors.New("the answer was lost") },
						"nothing else":         func() error { return nil },
					}[how]
					server := newMoving(pool, &MoveRequest{}, from, target)
					func() {
						defer func() {
							if r := recover(); r != nil && r != any(killed) {
								panic(r)
							}
						}()
						if err := server.Move(ctx); err == nil {
							t.Error("the first run has no error")
						}
					}()
					if how != "no size" && how != "nothing else" {
						server = newMoving(pool, &MoveRequest{}, base, to)
					}
					if err := server.Move(context.Background()); err != nil {
						t.Fatal(err)
					}
					if old, now := textOf(base, key), textOf(to, key); old != goodText && now != goodText {
						t.Fatalf("the good file is lost: old storage %q, new one %q", old, now)
					}
					// Where the damaged copy could go, or the name proves which one is good, it is moved.
					if how == "no size" || how == "nothing else" || key == goodChunk {
						if now := textOf(to, key); now != goodText {
							t.Errorf("the new storage has %q", now)
						}
						assertLeft(t, pool, 0)
					} else if how != "stopped" { // then the copy can be deleted or not
						assertLeft(t, pool, 1)
					}
				})
			}
		}
	}
}

func gzipped(t *testing.T, level int, text string) string {
	t.Helper()
	var packed bytes.Buffer
	writer, err := gzip.NewWriterLevel(&packed, level)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return packed.String()
}

// The new storage has a file with this name already.
func TestAnotherFileInTheNewStorage(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("a { color: red }\n", 10_000)
	best, stored := gzipped(t, gzip.BestCompression, long), gzipped(t, gzip.NoCompression, long)
	const sheet = "replay/1/css/abcdef.gz"
	for name, test := range map[string]struct {
		key, old, now string
		moves         bool
		want          string // in the new storage
	}{
		"the same":                      {"difs/1/abc", goodText, goodText, true, goodText},
		"another style sheet":           {sheet, best, gzipped(t, 9, "b {}"), false, gzipped(t, 9, "b {}")},
		"compressed differently":        {sheet, stored, best, true, best},
		"compressed differently, chunk": {"chunks/abc", stored, best, true, best},
		"a new one that is damaged":     {sheet, stored, best[:len(best)-1] + "x", false, best[:len(best)-1] + "x"},
		"a new one without its end":     {sheet, stored, best[:len(best)-3], false, best[:len(best)-3]},
		"an old one without its end":    {sheet, stored[:len(stored)-3], best, false, best},
		"an old one that is damaged":    {sheet, stored[:len(stored)-1] + "x", best, false, best},
		"an old one that is cut off":    {"difs/1/abc", goodText[:5], goodText, false, goodText},
		"a new one that is cut off":     {"difs/1/abc", goodText, goodText[:5], true, goodText},
		"another debug file":            {"difs/1/abc", goodText, "other", false, "other"},
		"a damaged chunk":               {goodChunk, goodText, "other", true, goodText},
		"an old chunk that is damaged":  {goodChunk, "other", goodText, false, goodText},
		"two damaged chunks":            {goodChunk, "other", "third", false, "third"},
	} {
		for kind, open := range map[string]func(t *testing.T) taker{
			"disk": func(t *testing.T) taker { return newMigrationDiskStore(t) },
			"S3":   func(t *testing.T) taker { return newPartsFixture(t).S3Store },
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				pool, _ := testpg.New(t)
				from, to := newMigrationDiskStore(t), open(t)
				putBlobs(t, from, test.old, test.key)
				putBlobs(t, to, test.now, test.key)
				var logged bytes.Buffer
				before := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
				t.Cleanup(func() { slog.SetDefault(before) })
				server := newMoving(pool, &MoveRequest{}, from, to)
				if err := server.Move(ctx); err != nil {
					t.Fatal(err)
				}
				if !finished(t, pool) {
					t.Error("the move does not end")
				}
				if got := textOf(to, test.key); got != test.want {
					t.Errorf("the new storage has %.40q, want %.40q", got, test.want)
				}
				if test.moves {
					assertBlobMissing(t, ctx, from, test.key)
					assertLeft(t, pool, 0)
					return
				}
				assertBlob(t, ctx, from, test.key, test.old)
				assertLeft(t, pool, 1)
				if !strings.Contains(logged.String(), test.key) {
					t.Errorf("the log does not name the file: %s", logged.String())
				}
				// What the page shows.
				raw, err := loadMigrationCheckpoint(ctx, pool)
				if err != nil || raw.Others != 1 || !slices.Equal(raw.OtherNames, []string{test.key}) {
					t.Errorf("others = %d %q, %v", raw.Others, raw.OtherNames, err)
				}
			})
		}
	}
}

// While other files are still to be moved, the page names the ones that stay.
func TestThePageNamesOtherFilesDuringTheMove(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, goodText, "difs/1/abc", "difs/1/broken")
	putBlobs(t, to, "other", "difs/1/abc")
	source := &failingSource{DiskStore: from, broken: func(key string) bool { return key == "difs/1/broken" }}
	server := newMoving(pool, &MoveRequest{}, source, to)
	if err := server.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	shown := shownOld(t, server)
	if shown.State != OldMoving || shown.OtherFiles != 1 || !slices.Equal(shown.OtherNames, []string{"difs/1/abc"}) || shown.NotCopied == nil || *shown.NotCopied != 2 || shown.FailedFiles != 1 {
		t.Errorf("shown: %+v", shown)
	}
	source.broken = func(string) bool { return false }
	if err := server.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertLeft(t, pool, 1)
}

// An error of a storage is not the answer that the files differ.
func TestAnErrorDuringTheComparisonIsNoAnswer(t *testing.T) {
	text := func(s string) openFunc {
		return func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(s)), nil }
	}
	packed := gzipped(t, gzip.BestCompression, goodText)
	broken := func() (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(strings.NewReader(packed[:15]), readError{errors.New("read error")})), nil
	}
	for _, files := range [][2]openFunc{{broken, text(packed)}, {text(packed), broken}} {
		if same, err := sameUnpacked(files[0], files[1], 100); err == nil || same {
			t.Errorf("same = %v, %v; want the error", same, err)
		}
	}
	// A connection that breaks in the middle is not the end of the file.
	cut := func() (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(strings.NewReader(goodText[:5]), readError{io.ErrUnexpectedEOF})), nil
	}
	for _, mode := range []takeMode{takeKeep, takeJoin} {
		store := newMigrationDiskStore(t)
		putBlobs(t, store, goodText, "difs/1/abc")
		if err := readBack(t.Context(), store, "difs/1/abc", cut, int64(len(goodText)), mode, taken{}); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("mode %v: %v; want the error of the storage", mode, err)
		}
	}
	// Two files that unpack to more than a file of this size may.
	bomb := gzipped(t, gzip.BestCompression, strings.Repeat("\x00", freeBytes+1))
	if same, err := sameUnpacked(text(bomb), text(bomb), 0); err != nil || same {
		t.Errorf("above the limit: same = %v, %v", same, err)
	}
}

type readError struct{ err error }

func (e readError) Read([]byte) (int, error) { return 0, e.err }
