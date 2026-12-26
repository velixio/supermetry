package replay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/testpg"
)

type partsFixture struct {
	fake *fakeS3
	key  string
	dir  string // the spill folder of store
	*S3Store
}

func newPartsFixture(t *testing.T) partsFixture {
	t.Helper()
	f := partsFixture{fake: newFakeS3(t), dir: t.TempDir(), key: SessionKey(7, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), 99)}
	f.S3Store = f.open(t, f.dir)
	return f
}

// open starts a server with that spill folder.
func (f partsFixture) open(t *testing.T, dir string) *S3Store {
	t.Helper()
	store, err := NewS3Store(S3Settings{Endpoint: f.fake.URL(), Bucket: "replays", Region: "us-east-1", AccessKey: "access", SecretKey: "secret"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func (f partsFixture) add(t *testing.T, store *S3Store, text string) {
	t.Helper()
	if _, err := store.Append(context.Background(), f.key, strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
}

func (f partsFixture) upload(t *testing.T, store *S3Store) {
	t.Helper()
	if err := store.CloseSession(context.Background(), f.key); err != nil {
		t.Fatal(err)
	}
}

// want checks what can be watched and, unless stored is "-", what is in the storage.
func (f partsFixture) want(t *testing.T, store *S3Store, watched, stored string) {
	t.Helper()
	reader, err := store.Open(context.Background(), f.key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	if closeErr := reader.Close(); err != nil || closeErr != nil || string(got) != watched {
		t.Errorf("Open() = %q, %v, %v; want %q", got, err, closeErr, watched)
	}
	if object := string(f.fake.object(f.key)); stored != "-" && object != stored {
		t.Errorf("the object is %q, want %q", object, stored)
	}
}

func TestARecordingThatGoesOnKeepsItsFirstPart(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	f.add(t, f.S3Store, "one ")
	f.upload(t, f.S3Store)
	f.want(t, f.S3Store, "one ", "one ")
	f.add(t, f.S3Store, "two ")
	f.want(t, f.S3Store, "one two ", "one ")
	f.upload(t, f.S3Store)
	f.want(t, f.S3Store, "one two ", "one two ")

	// A stop of the server uploads too, and the next one goes on.
	f.add(t, f.S3Store, "three ")
	if err := f.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := f.open(t, f.dir)
	f.add(t, next, "four")
	f.want(t, next, "one two three four", "one two three ")
	f.upload(t, next)
	f.want(t, next, "one two three four", "one two three four")
}

func TestJoinedPartsCanBePlayed(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	for _, part := range []string{"[1]\n", "[2]\n"} {
		f.add(t, f.S3Store, string(gzipBody(t, []byte(part))))
		f.upload(t, f.S3Store)
	}
	reader, err := f.Open(context.Background(), f.key)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got, err := io.ReadAll(NewConcatReader(reader)); err != nil || string(got) != "[1]\n[2]\n" {
		t.Errorf("played %q, %v", got, err)
	}
}

// The server stops after an upload and before it removes the spill.
func TestAPartThatIsUploadedAlreadyIsNotAddedAgain(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ other, more, want string }{
		"nothing new":                      {"", "", "one "},
		"more of the visit":                {"", "two ", "one two "},
		"a part of another server between": {"other ", "two ", "one other two "},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPartsFixture(t)
			f.add(t, f.S3Store, "one ")
			spill, _ := f.spills.get(f.key)
			f.upload(t, f.S3Store)
			if err := os.WriteFile(filepath.Join(f.dir, filepath.Base(spill.path)), []byte("one "), blobFileMode); err != nil {
				t.Fatal(err)
			}
			if test.other != "" {
				other := f.open(t, t.TempDir())
				f.add(t, other, test.other)
				f.upload(t, other)
			}
			next := f.open(t, f.dir)
			if test.more != "" {
				f.add(t, next, test.more)
			}
			f.want(t, next, test.want, "-")
			f.upload(t, next)
			f.want(t, next, test.want, test.want)
			if left := next.spills.keys(); len(left) != 0 {
				t.Errorf("%d spills are left", len(left))
			}
		})
	}
}

// Another server uploads its part while this one has read the object and not yet
// replaced it: when there is none, and when there is one.
func TestTwoServersKeepBothParts(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{"no object yet": "", "an object": "first "} {
		t.Run(name, func(t *testing.T) {
			f := newPartsFixture(t)
			if first != "" {
				f.add(t, f.S3Store, first)
				f.upload(t, f.S3Store)
			}
			other := f.open(t, t.TempDir())
			f.add(t, f.S3Store, "a ")
			f.add(t, other, "b ")
			var done atomic.Bool
			f.fake.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPut && done.CompareAndSwap(false, true) {
					if err := other.CloseSession(context.Background(), f.key); err != nil {
						t.Errorf("the other server: %v", err)
					}
				}
				return false
			})
			f.upload(t, f.S3Store)
			f.want(t, f.S3Store, first+"b a ", first+"b a ")
		})
	}
}

func TestAPartWaitsWhileTheStoredOneCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]func(http.ResponseWriter){
		"refused": func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) },
		"cut off": func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "4")
			w.Header().Set("Last-Modified", "Thu, 08 Oct 2026 00:00:00 GMT")
			w.Header().Set("ETag", fakeETag([]byte("one ")))
			_, _ = io.WriteString(w, "on")
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			panic(http.ErrAbortHandler)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPartsFixture(t)
			f.add(t, f.S3Store, "one ")
			f.upload(t, f.S3Store)
			f.add(t, f.S3Store, "two ")
			f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet {
					broken(w)
					return true
				}
				return false
			})
			if err := f.CloseSession(context.Background(), f.key); err == nil {
				t.Fatal("the upload succeeded without the stored part")
			}
			f.fake.intercept(nil)
			f.want(t, f.S3Store, "one two ", "one ")
			f.add(t, f.S3Store, "three")
			f.upload(t, f.S3Store)
			f.want(t, f.S3Store, "one two three", "one two three")
		})
	}
}

func TestAStorageWithoutConditionsKeepsBothPartsToo(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	refused := 0
	f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("If-Match") == "" && r.Header.Get("If-None-Match") == "" {
			return false
		}
		refused++
		w.WriteHeader(http.StatusNotImplemented)
		return true
	})
	for _, part := range []string{"one ", "two "} {
		f.add(t, f.S3Store, part)
		f.upload(t, f.S3Store)
	}
	f.fake.intercept(nil)
	f.want(t, f.S3Store, "one two ", "one two ")
	if refused != 1 {
		t.Errorf("the condition was tried %d times, want once", refused)
	}
}

func TestAPartThatArrivesDuringAnUploadIsKept(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	f.add(t, f.S3Store, "one ")
	added := make(chan error, 1)
	var once sync.Once
	f.fake.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPut {
			once.Do(func() {
				go func() {
					_, err := f.Append(context.Background(), f.key, strings.NewReader("two "))
					added <- err
				}()
				select {
				case err := <-added:
					t.Errorf("the part did not wait for the upload: %v", err)
					added <- err
				case <-time.After(100 * time.Millisecond):
				}
			})
		}
		return false
	})
	f.upload(t, f.S3Store)
	if err := <-added; err != nil {
		t.Fatalf("the part was refused: %v", err)
	}
	f.want(t, f.S3Store, "one two ", "one ")
	f.upload(t, f.S3Store)
	f.want(t, f.S3Store, "one two ", "one two ")
}

// A proxy in front of the storage can make the ETag of its answers weak.
func TestAWeakETagKeepsBothParts(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		object := f.fake.object(f.key)
		if r.Method != http.MethodGet || object == nil {
			return false
		}
		f.fake.mu.Lock()
		parts := f.fake.metadata[f.key]
		f.fake.mu.Unlock()
		writeFakeObject(w, "W/"+fakeETag(object), parts, object)
		return true
	})
	for _, part := range []string{"one ", "two "} {
		f.add(t, f.S3Store, part)
		f.upload(t, f.S3Store)
	}
	f.fake.intercept(nil)
	f.want(t, f.S3Store, "one two ", "one two ")
	if f.noConditions.Load() {
		t.Error("the conditions stopped")
	}
}

// A cache in front of the storage keeps returning what was there before another server
// uploaded its part.
func TestAnOldAnswerFromACacheReplacesNothing(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]string{"no object": "", "the first version": "first "} {
		t.Run(name, func(t *testing.T) {
			f := newPartsFixture(t)
			parts := ""
			if first != "" {
				f.add(t, f.S3Store, first)
				f.upload(t, f.S3Store)
				f.fake.mu.Lock()
				parts = f.fake.metadata[f.key]
				f.fake.mu.Unlock()
			}
			other := f.open(t, t.TempDir())
			f.add(t, other, "b ")
			f.upload(t, other)
			f.add(t, f.S3Store, "a ")
			f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet {
					return false
				}
				if first == "" {
					http.NotFound(w, r)
				} else {
					writeFakeObject(w, fakeETag([]byte(first)), parts, []byte(first))
				}
				return true
			})
			if err := f.CloseSession(context.Background(), f.key); !errors.Is(err, errStaleObject) {
				t.Errorf("CloseSession() = %v, want %v", err, errStaleObject)
			}
			f.fake.intercept(nil)
			if f.noConditions.Load() {
				t.Error("the conditions stopped")
			}
			f.want(t, f.S3Store, first+"b a ", first+"b ")
			f.upload(t, f.S3Store)
			f.want(t, f.S3Store, first+"b a ", first+"b a ")
		})
	}
}

func writeFakeObject(w http.ResponseWriter, etag, parts string, body []byte) {
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Last-Modified", "Thu, 08 Oct 2026 00:00:00 GMT")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Amz-Meta-"+partsMetadata, parts)
	_, _ = w.Write(body)
}

func TestTheSizeOfARecordingThatGoesOnHasAllParts(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	sizes := func() map[string]int64 {
		t.Helper()
		blobs, err := f.List(context.Background(), "replay/7")
		if err != nil {
			t.Fatal(err)
		}
		found := make(map[string]int64, len(blobs))
		for _, blob := range blobs {
			if _, twice := found[blob.Key]; twice {
				t.Errorf("%s is listed twice", blob.Key)
			}
			found[blob.Key] = blob.Size
		}
		return found
	}
	want := func(when string, size int64) {
		t.Helper()
		if got := sizes(); len(got) != 1 || got[f.key] != size {
			t.Errorf("%s: %v, want %d bytes", when, got, size)
		}
	}
	f.add(t, f.S3Store, "one ")
	want("only a spill", 4)
	f.upload(t, f.S3Store)
	want("only an object", 4)
	f.add(t, f.S3Store, "three ")
	want("both", 10)

	// The upload ends after the spills were read and before the storage answers.
	var once sync.Once
	f.fake.intercept(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("list-type") == "2" {
			once.Do(func() {
				if err := f.CloseSession(context.Background(), f.key); err != nil {
					t.Error(err)
				}
			})
		}
		return false
	})
	want("uploaded during the listing", 10)
}

func TestMoveOfARecordingWithParts(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct {
		prepare func(*testing.T, partsFixture)
		during  string // a part that arrives during the copy
		want    string
	}{
		"two uploads": {func(t *testing.T, f partsFixture) {
			f.add(t, f.S3Store, "one ")
			f.upload(t, f.S3Store)
			f.add(t, f.S3Store, "two ")
			f.upload(t, f.S3Store)
		}, "", "one two "},
		"only a spill": {func(t *testing.T, f partsFixture) { f.add(t, f.S3Store, "one ") }, "", "one "},
		"an upload and a spill": {func(t *testing.T, f partsFixture) {
			f.add(t, f.S3Store, "one ")
			f.upload(t, f.S3Store)
			f.add(t, f.S3Store, "two ")
		}, "", "one two "},
		"a spill that is stored in part": {func(t *testing.T, f partsFixture) {
			f.add(t, f.S3Store, "one ")
			spill, _ := f.spills.get(f.key)
			f.upload(t, f.S3Store)
			if err := os.WriteFile(spill.path, []byte("one two "), blobFileMode); err != nil {
				t.Fatal(err)
			}
			f.spills.files[f.key] = &spillFile{key: f.key, path: spill.path}
		}, "", "one two "},
		"a part during the copy": {func(t *testing.T, f partsFixture) {
			f.add(t, f.S3Store, "one ")
			f.upload(t, f.S3Store)
		}, "two ", "one two "},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			f := newPartsFixture(t)
			test.prepare(t, f)
			to := newMigrationDiskStore(t)
			var once sync.Once
			for range 2 { // the second run takes what came during the first one
				err := moveAll(ctx, pool, &MoveRequest{}, f.S3Store, afterCopy{to, func(string) {
					if test.during != "" {
						once.Do(func() { f.add(t, f.S3Store, test.during) })
					}
				}})
				if err != nil {
					t.Fatal(err)
				}
			}
			assertBlob(t, ctx, to, f.key, test.want)
			assertBlobMissing(t, ctx, f.S3Store, f.key)
			if len(f.fake.object(f.key)) != 0 || len(f.spills.keys()) != 0 {
				t.Error("the source still has the object or a spill")
			}
			assertLeft(t, pool, 0)
		})
	}
}

// InvalidRequest can have another cause than the condition.
func TestAnotherFaultDoesNotStopTheConditions(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	f.add(t, f.S3Store, "one ")
	f.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut {
			return false
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `<Error><Code>InvalidRequest</Code><Message>no checksum</Message></Error>`)
		return true
	})
	if err := f.CloseSession(context.Background(), f.key); err == nil {
		t.Fatal("no error for a refused upload")
	}
	if f.noConditions.Load() {
		t.Error("one fault stopped the conditions")
	}
	f.fake.intercept(nil)
	f.upload(t, f.S3Store)
	f.want(t, f.S3Store, "one ", "one ")
}

func TestAStopThatRunsOutOfTimeLeavesTheSpills(t *testing.T) {
	t.Parallel()
	f := newPartsFixture(t)
	for session := range int64(3 * closeUploads) {
		key := SessionKey(7, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), session+1)
		if _, err := f.Append(context.Background(), key, strings.NewReader(strconv.FormatInt(session, 10))); err != nil {
			t.Fatal(err)
		}
	}
	over, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.Close(over); err == nil {
		t.Fatal("no error for the spills that are left")
	}
	next := f.open(t, f.dir)
	if left := len(next.spills.keys()); left != 3*closeUploads {
		t.Fatalf("%d spills are left, want %d", left, 3*closeUploads)
	}
	if err := next.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := len(next.spills.keys()); left != 0 {
		t.Errorf("%d spills are left after a stop with enough time", left)
	}
}

func TestPartsMetadataStaysSmall(t *testing.T) {
	t.Parallel()
	parts := make([]storedPart, 100)
	for i := range parts {
		parts[i] = storedPart{size: int64(i + 1), sum: strings.Repeat("a", 32)}
	}
	text := formatParts(parts)
	if len(text) > 1500 || strings.Count(text, ":") != maxParts || !strings.HasPrefix(text, "81:") {
		t.Errorf("%d bytes: %q", len(text), text)
	}
}
