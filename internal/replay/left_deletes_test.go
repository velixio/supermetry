package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

const leftFile = "replay/1/2026-10-08/1.gz"

type leftFixture struct {
	pool *pgxpool.Pool
	now  *DiskStore // in use
	list []LeftStorage
	left *LeftStorages
	// opens counts the storages that were opened. wrap changes them.
	opens atomic.Int32
	wrap  func(BlobStore) BlobStore
}

func newLeftFixture(t *testing.T) *leftFixture {
	t.Helper()
	pool, _ := testpg.New(t)
	return leftFixtureOf(t, pool, newMigrationDiskStore(t))
}

func leftFixtureOf(t *testing.T, pool *pgxpool.Pool, now *DiskStore) *leftFixture {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update instance_settings set settings=jsonb_set(settings, '{replay_storage_owner}', '{"id":"own-id"}')`); err != nil {
		t.Fatal(err)
	}
	f := &leftFixture{pool: pool, now: now, wrap: func(store BlobStore) BlobStore { return store }}
	f.left = NewLeftStorages(pool, leftSecret, resolveLeft(StoredStorage{Backend: "disk", Dir: f.now.dir}), f.now, func(storage StorageSettings) (BlobStore, error) {
		f.opens.Add(1)
		var store BlobStore
		var err error
		if storage.Backend.V == "s3" {
			store, err = NewS3Store(storage.S3.V, t.TempDir())
		} else {
			store, err = NewDiskStore(storage.Dir.V)
		}
		return f.wrap(store), err
	})
	return f
}

func (f *leftFixture) add(t *testing.T, id string, storage StoredStorage) {
	t.Helper()
	sealed, err := SealStoredStorage(leftSecret, storage)
	if err != nil {
		t.Fatal(err)
	}
	f.list = append(f.list, LeftStorage{ID: id, Marker: id, Storage: sealed, LeftAt: time.Now(), Reason: LeftStopped})
	f.save(t)
}

func (f *leftFixture) save(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(f.list)
	if err != nil {
		t.Fatal(err)
	}
	f.saveRaw(t, string(raw))
}

func (f *leftFixture) saveRaw(t *testing.T, raw string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `update instance_settings set settings=jsonb_set(settings, '{replay_left_storages}', $1::jsonb)`, raw); err != nil {
		t.Fatal(err)
	}
}

// addDisk adds a folder that has the marker, the ID of this installation and the files.
func (f *leftFixture) addDisk(t *testing.T, id string, keys ...string) *DiskStore {
	t.Helper()
	store := newMigrationDiskStore(t)
	putBlobs(t, store, "text", append(keys, markerKey(id))...)
	putBlobs(t, store, "own-id\n", installationKey)
	f.add(t, id, StoredStorage{Backend: "disk", Dir: store.dir})
	return store
}

func TestDeletionsReachTheStoragesThatAreLeft(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	store := Erasing(f.now, f.left)
	const inFolder, other = "replay/1/2026-10-08/2.gz", "replay/2/2026-10-08/1.gz"
	putBlobs(t, f.now, "text", leftFile, inFolder, other)
	if _, err := store.Delete(ctx, leftFile); err != nil {
		t.Fatalf("without a list: %v", err)
	}
	first, second := f.addDisk(t, "first", leftFile, inFolder, other), f.addDisk(t, "second", inFolder, other)
	f.add(t, "in-use", StoredStorage{Backend: "disk", Dir: f.now.dir})
	if freed, err := store.Delete(ctx, leftFile); err != nil || freed != 4 {
		t.Fatalf("%d bytes, %v", freed, err)
	}
	assertBlobMissing(t, ctx, first, leftFile)
	if freed, err := store.DeletePrefix(ctx, "replay/1/"); err != nil || freed != 12 {
		t.Fatalf("%d bytes, %v", freed, err)
	}
	for _, disk := range []*DiskStore{f.now, first, second} {
		assertBlobMissing(t, ctx, disk, inFolder)
		assertBlob(t, ctx, disk, other, "text")
	}
	if f.opens.Load() != 2 {
		t.Errorf("storages opened %d times, want each of the two once", f.opens.Load())
	}

	// What the server deletes for other reasons is about the storage in use.
	putBlobs(t, first, "text", inFolder)
	if _, err := InUse(store).Delete(ctx, inFolder); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, first, inFolder, "text")
	if _, ok := store.(BlobWalker); !ok {
		t.Error("the files cannot be visited one by one")
	}
	if Opened(store) != BlobStore(f.now) {
		t.Error("the storage in use is hidden")
	}

	// Without the entry the storage is not touched any more.
	f.list = nil
	f.save(t)
	if _, err := store.DeletePrefix(ctx, "replay/1/"); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, first, inFolder, "text")
}

// No storage that cannot be cleaned counts as clean, and the one in use is cleaned in any case.
func TestAStorageThatIsLeftCannotBeCleaned(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(t *testing.T, f *leftFixture) (untouched BlobStore)
		want    string
		opens   int32
	}{
		"the folder is gone": {func(t *testing.T, f *leftFixture) BlobStore {
			store := f.addDisk(t, "id", leftFile)
			if err := os.RemoveAll(store.dir); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := os.Stat(store.dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the folder was made: %v", err)
				}
			})
			return nil
		}, errLeftMarker.Error(), 0},
		"the disk is not mounted": {func(t *testing.T, f *leftFixture) BlobStore {
			f.add(t, "id", StoredStorage{Backend: "disk", Dir: t.TempDir()})
			return nil
		}, errLeftMarker.Error(), 1},
		"another installation": {func(t *testing.T, f *leftFixture) BlobStore {
			store := newMigrationDiskStore(t)
			putBlobs(t, store, "text", leftFile, installationKey)
			f.add(t, "id", StoredStorage{Backend: "disk", Dir: store.dir})
			return store
		}, errLeftOther.Error(), 1},
		"another installation has taken the place over": {func(t *testing.T, f *leftFixture) BlobStore {
			store := newMigrationDiskStore(t)
			putBlobs(t, store, "text", leftFile, markerKey("id"))
			putBlobs(t, store, "id-of-another\n", installationKey)
			f.add(t, "id", StoredStorage{Backend: "disk", Dir: store.dir})
			return store
		}, errLeftOther.Error(), 1},
		"the marker without an ID": {func(t *testing.T, f *leftFixture) BlobStore {
			store := newMigrationDiskStore(t)
			putBlobs(t, store, "text", leftFile, markerKey("id"))
			f.add(t, "id", StoredStorage{Backend: "disk", Dir: store.dir})
			return store
		}, errLeftConfirm.Error(), 1},
		"the ID without a marker": {func(t *testing.T, f *leftFixture) BlobStore {
			store := newMigrationDiskStore(t)
			putBlobs(t, store, "text", leftFile)
			putBlobs(t, store, "own-id\n", installationKey)
			f.add(t, "id", StoredStorage{Backend: "disk", Dir: store.dir})
			return store
		}, errLeftConfirm.Error(), 1},
		"it could not be marked": {func(t *testing.T, f *leftFixture) BlobStore {
			store := newMigrationDiskStore(t)
			putBlobs(t, store, "text", leftFile)
			f.add(t, "id", StoredStorage{Backend: "disk", Dir: store.dir})
			return store
		}, errLeftConfirm.Error(), 1},
		"a bucket that could not be marked": {func(t *testing.T, f *leftFixture) BlobStore {
			s3 := newPartsFixture(t)
			putBlobs(t, s3.S3Store, "text", leftFile)
			f.add(t, "id", s3.stored("replays"))
			return s3.S3Store
		}, errLeftConfirm.Error(), 1},
		"not confirmed": {func(t *testing.T, f *leftFixture) BlobStore {
			store := f.addDisk(t, "id", leftFile)
			f.list[0].Unconfirmed = true
			f.save(t)
			return store
		}, errLeftConfirm.Error(), 0},
		"no keys": {func(t *testing.T, f *leftFixture) BlobStore {
			stored := storedS3("A", "")
			stored.S3.SecretKey = ""
			f.add(t, "id", stored)
			return nil
		}, errLeftKeys.Error(), 0},
		"wrong keys": {func(t *testing.T, f *leftFixture) BlobStore {
			f.add(t, "id", storedS3("A", "key"))
			f.left.masterKey = []byte("another key, which has 32 bytes.")
			return nil
		}, errLeftKeys.Error(), 0},
		"unknown place": {func(t *testing.T, f *leftFixture) BlobStore {
			f.list = append(f.list, LeftStorage{ID: "id", Marker: "id", Storage: json.RawMessage(`{}`)})
			return nil
		}, errLeftUnknown.Error(), 0},
		"no bucket": {func(t *testing.T, f *leftFixture) BlobStore {
			s3 := newPartsFixture(t)
			s3.fake.intercept(func(w http.ResponseWriter, _ *http.Request) bool {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code></Error>`))
				return true
			})
			f.add(t, "id", s3.stored("replays"))
			return nil
		}, "", 1},
		"it refuses": {func(t *testing.T, f *leftFixture) BlobStore {
			store := f.addDisk(t, "id", leftFile)
			f.wrap = func(opened BlobStore) BlobStore {
				if opened.(*DiskStore).dir == store.dir {
					return deniedStore{opened}
				}
				return opened
			}
			return store
		}, "permission denied", 1},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newLeftFixture(t)
			putBlobs(t, f.now, "text", leftFile)
			untouched := test.prepare(t, f)
			good := f.addDisk(t, "good", leftFile)
			files := NewDeletions(Erasing(f.now, f.left))
			_, oldErr, err := files.Delete(ctx, leftFile)
			if err != nil || oldErr == nil || !OnlyOld(oldErr) || !errors.As(oldErr, new(*OldStorageError)) || !strings.Contains(oldErr.Error(), test.want) {
				t.Fatalf("errors %v and %v, want the one of the old storage with %q", oldErr, err, test.want)
			}
			if OldStorageText("x: "+oldErr.Error()) != oldErr.Error() || !strings.Contains(oldErr.Error(), leftStorageWayOut) {
				t.Errorf("the text for people is %q of %q", OldStorageText(oldErr.Error()), oldErr)
			}
			assertBlobMissing(t, ctx, f.now, leftFile)
			assertBlobMissing(t, ctx, good, leftFile)
			if untouched != nil {
				assertBlob(t, ctx, untouched, leftFile, "text")
			}
			// The next file is deleted where that is possible, and has the error too.
			const next = "replay/1/2026-10-08/2.gz"
			putBlobs(t, f.now, "text", next)
			putBlobs(t, good, "text", next)
			if _, oldErr, err := files.Delete(ctx, next); oldErr == nil || err != nil {
				t.Errorf("the next file: %v and %v", oldErr, err)
			}
			assertBlobMissing(t, ctx, f.now, next)
			assertBlobMissing(t, ctx, good, next)
			if f.opens.Load() != test.opens+1 {
				t.Errorf("%d storages were opened, want %d", f.opens.Load(), test.opens+1)
			}
		})
	}

	t.Run("the list cannot be read", func(t *testing.T) {
		f := newLeftFixture(t)
		f.saveRaw(t, `"x"`)
		if _, err := Erasing(f.now, f.left).Delete(context.Background(), leftFile); err == nil || !strings.Contains(err.Error(), listPlace) || OldStorageText(err.Error()) != err.Error() {
			t.Errorf("error = %v", err)
		}
	})
}

type deniedStore struct{ BlobStore }

func (deniedStore) Delete(context.Context, string) (int64, error) { return 0, os.ErrPermission }

// hangingStore answers a look for a file only when it is let go.
type hangingStore struct {
	BlobStore
	hangs *atomic.Bool
	calls *atomic.Int32
	free  chan struct{}
}

func (s hangingStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.hangs.Load() {
		s.calls.Add(1)
		<-s.free
	}
	return s.BlobStore.Open(ctx, key)
}

// A call to a disk that is away does not end with its context.
func TestAStorageThatHangsHoldsNothingUp(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	disk := f.addDisk(t, "id", leftFile)
	good := f.addDisk(t, "good", leftFile)
	store := hangingStore{hangs: new(atomic.Bool), calls: new(atomic.Int32), free: make(chan struct{})}
	store.hangs.Store(true)
	f.wrap = func(opened BlobStore) BlobStore {
		if opened.(*DiskStore).dir != disk.dir {
			return opened
		}
		store.BlobStore = opened
		return store
	}
	f.left.probeWait = 200 * time.Millisecond
	erasing := Erasing(f.now, f.left)

	began := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := erasing.Delete(ctx, leftFile)
		done <- err
	}()
	for store.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	if used := f.pool.Stat().AcquiredConns(); used != 0 {
		t.Errorf("%d database connections are held while the storage hangs", used)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("error = %v", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the deletion took %s", took)
	}
	assertBlobMissing(t, ctx, good, leftFile)
	// Others do not ask it again for a while.
	for range 10 {
		if _, err := erasing.Delete(ctx, leftFile); err == nil {
			t.Error("a storage that hangs counts as clean")
		}
	}
	if calls := store.calls.Load(); calls != 1 {
		t.Errorf("%d calls, want 1", calls)
	}
	// After that, no more calls than the limit hang at the same time.
	f.left.pause = 0
	for range 3 * leftStoreCalls {
		if _, err := erasing.Delete(ctx, leftFile); err == nil {
			t.Error("a storage that hangs counts as clean")
		}
		f.left.storeOf(f.list[0]).pause(nil, 0)
	}
	if calls := store.calls.Load(); calls != leftStoreCalls {
		t.Errorf("%d calls hang, want %d", calls, leftStoreCalls)
	}
	assertBlob(t, ctx, disk, leftFile, "text")

	store.hangs.Store(false)
	close(store.free)
	for tries := 0; ; tries++ { // until the calls that hang have ended
		if _, err := erasing.Delete(ctx, leftFile); err == nil {
			break
		} else if tries > 100 {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertBlobMissing(t, ctx, disk, leftFile)
}

// The server still runs with the storage when it is left, perhaps for the first day: it gets the
// marker and the ID, so that deletions reach it later.
func TestAStorageThatIsLeftGetsTheMarkerAndTheID(t *testing.T) {
	ctx := context.Background()
	for _, known := range []bool{true, false} {
		f := newLeftFixture(t)
		if !known {
			if _, err := f.pool.Exec(ctx, `update instance_settings set settings=settings-'replay_storage_owner'`); err != nil {
				t.Fatal(err)
			}
		}
		disk := newMigrationDiskStore(t)
		putBlobs(t, disk, "text", leftFile)
		f.add(t, "id", StoredStorage{Backend: "disk", Dir: disk.dir})
		if err := MarkRunning(ctx, f.pool, disk, &StorageSave{Marker: "id"}); err != nil {
			t.Fatal(err)
		}
		if _, err := Erasing(f.now, f.left).Delete(ctx, leftFile); err != nil {
			t.Error(err)
		}
		assertBlobMissing(t, ctx, disk, leftFile)
	}
}

func TestNothingIsDeletedInHeldStorages(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	disk := f.addDisk(t, "id", leftFile)
	f.left.HoldAll()
	if _, err := Erasing(f.now, f.left).Delete(ctx, leftFile); err == nil || !strings.Contains(err.Error(), errLeftHeld.Error()) {
		t.Errorf("error = %v, want %v", err, errLeftHeld)
	}
	assertBlob(t, ctx, disk, leftFile, "text")
}

func (f partsFixture) stored(bucket string) StoredStorage {
	return StoredStorage{Backend: "s3", S3: S3Settings{Endpoint: f.fake.URL(), Bucket: bucket, Region: "us-east-1", AccessKey: "access", SecretKey: "secret"}}
}

// A bucket can have several addresses. If it is the one in use, its files are still needed.
func TestTheBucketInUseUnderAnotherAddress(t *testing.T) {
	ctx := context.Background()
	for name, same := range map[string]bool{"the same bucket": true, "another one with the same name": false} {
		t.Run(name, func(t *testing.T) {
			f := newLeftFixture(t)
			used := newPartsFixture(t)
			old := used
			if !same {
				old = newPartsFixture(t)
			}
			left := old.stored("replays")
			left.S3.Endpoint = strings.Replace(left.S3.Endpoint, "127.0.0.1", "localhost", 1)
			f.add(t, "id", left)
			putBlobs(t, old.S3Store, "text", leftFile, markerKey("id"))
			putBlobs(t, old.S3Store, "own-id\n", installationKey)
			storages := NewLeftStorages(f.pool, leftSecret, resolveLeft(used.stored("replays")), used.S3Store, f.left.open)
			files, err := LeftOnly(ctx, Erasing(used.S3Store, storages))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := files.Delete(ctx, leftFile); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			used.fake.intercept(func(http.ResponseWriter, *http.Request) bool { requests.Add(1); return false })
			for range 5 {
				if _, err := files.Delete(ctx, leftFile); err != nil {
					t.Fatal(err)
				}
			}
			if asked := requests.Load(); asked != 0 {
				t.Errorf("%d requests to the storage in use, although the answer is known", asked)
			}
			if there, err := blobExists(ctx, old.S3Store, leftFile); err != nil || there != same {
				t.Errorf("the file is there: %v, %v; want %v", there, err, same)
			}
			markers, err := used.S3Store.List(ctx, moveFolder)
			if want := map[bool]int{true: 1}[same]; err != nil || len(markers) != want {
				t.Errorf("%d markers in the storage in use, want %d; %v", len(markers), want, err)
			}
			// With new keys it can be another bucket.
			left.S3.SecretKey += "2"
			f.list = nil
			f.add(t, "id", left)
			if files, err = LeftOnly(ctx, Erasing(used.S3Store, storages)); err != nil {
				t.Fatal(err)
			}
			requests.Store(0)
			if _, err := files.Delete(ctx, leftFile); err != nil || requests.Load() == 0 {
				t.Errorf("%d requests to the storage in use with new keys, %v", requests.Load(), err)
			}
		})
	}
}

// hangsAt lets every look at the path hang, as that of a network disk without its server.
func hangsAt(t *testing.T, path string) (asked *atomic.Int32) {
	t.Helper()
	asked = new(atomic.Int32)
	t.Cleanup(HangPaths(200*time.Millisecond, func(absolute string) bool {
		if absolute == path {
			asked.Add(1)
		}
		return absolute == path
	}))
	return asked
}

func TestADiskThatHangsHoldsNothingUp(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	disk, good := f.addDisk(t, "id", leftFile), f.addDisk(t, "good", leftFile)
	putBlobs(t, f.now, "text", leftFile)
	asked := hangsAt(t, disk.dir)
	f.left.pause = 0
	raw, err := json.Marshal(f.list)
	if err != nil {
		t.Fatal(err)
	}
	within := func(what string, limit time.Duration, do func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); do() }()
		select {
		case <-done:
		case <-time.After(limit):
			t.Fatalf("%s waits for the disk", what)
		}
	}
	running := resolveLeft(StoredStorage{Backend: "disk", Dir: f.now.dir})
	within("a save", time.Second, func() {
		save := SavedStorage{Current: StoredStorage{Backend: "disk", Dir: f.now.dir}, Next: storedS3("B", "new"), Running: running, Resolve: resolveLeft}
		list, added, err := save.Left(leftSecret, nil, nil, raw, resolveLeft, time.Now())
		if entries, _ := DecodeLeft(list); err != nil || len(entries) != 3 || len(added) != 1 {
			t.Errorf("%d entries, %d new, %v", len(entries), len(added), err)
		}
	})
	if asked.Load() != 0 {
		t.Error("a save asks the disks of the list")
	}
	for range 3 {
		within("a deletion", 10*time.Second, func() {
			if _, err := Erasing(f.now, f.left).Delete(ctx, leftFile); err == nil || !strings.Contains(err.Error(), "did not answer in time") {
				t.Errorf("error = %v", err)
			}
		})
	}
	assertBlobMissing(t, ctx, f.now, leftFile)
	assertBlobMissing(t, ctx, good, leftFile)
	within("the start", 10*time.Second, func() {
		started := StartedStorage{MasterKey: leftSecret, Running: running}
		if err := started.Resolve(ctx, StartState{Left: raw}); err != nil {
			t.Error(err)
		}
		if change, err := started.Change(StartState{Left: raw}, time.Now()); err != nil || len(change.Again) != 0 {
			t.Errorf("change %+v, %v", change, err)
		}
	})
	if calls := asked.Load(); calls != 1 {
		t.Errorf("%d calls hang, want 1", calls)
	}
}

// The disk can be mounted anew while the old call still hangs.
func TestAPathThatHungIsAskedAgain(t *testing.T) {
	usual := placeRetry
	placeRetry = 0
	t.Cleanup(func() { placeRetry = usual })
	dir := t.TempDir()
	var asked atomic.Int32
	var good atomic.Bool
	free := HangPaths(20*time.Millisecond, func(absolute string) bool {
		if absolute != dir || good.Load() {
			return false
		}
		asked.Add(1)
		return true
	})
	freed := false
	defer func() {
		if !freed {
			free()
		}
	}()
	if _, _, err := realPath(dir); err == nil {
		t.Fatal("no error")
	}
	good.Store(true)
	if _, _, err := realPath(dir); err != nil {
		t.Errorf("the path answers again: %v", err)
	}
	good.Store(false)
	for range 3 * hangingCalls {
		if _, _, err := realPath(dir); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v", err)
		}
	}
	if calls := asked.Load(); calls != hangingCalls {
		t.Errorf("%d calls hang, want %d", calls, hangingCalls)
	}
	placeRetry = time.Hour
	good.Store(true)
	free()
	freed = true
	for tries := 0; ; tries++ { // until the calls have ended
		if _, _, err := realPath(dir); err == nil {
			break
		} else if tries > 100 {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// New keys are used at once, although the storage did not answer before.
func TestNewKeysOfAStorageThatIsLeft(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	s3 := newPartsFixture(t)
	putBlobs(t, s3.S3Store, "text", leftFile, markerKey("id"))
	putBlobs(t, s3.S3Store, "own-id\n", installationKey)
	s3.fake.intercept(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.Header.Get("Authorization"), "Credential=old/") {
			w.WriteHeader(http.StatusForbidden)
			return true
		}
		return false
	})
	settings := func(key string) StoredStorage {
		return StoredStorage{Backend: "s3", S3: S3Settings{Endpoint: s3.fake.URL(), Bucket: "replays", Region: "us-east-1", AccessKey: key, SecretKey: "secret"}}
	}
	f.add(t, "id", settings("old"))
	if _, err := Erasing(f.now, f.left).Delete(ctx, leftFile); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("error = %v, want the status 403", err)
	}
	f.list = nil
	f.add(t, "id", settings("new"))
	if _, err := Erasing(f.now, f.left).Delete(ctx, leftFile); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, s3.S3Store, leftFile)
}

// The use of the old storage of a move is stopped while the server runs: from then on the
// list has it.
func TestAfterAStopTheListTakesOver(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	setMigration(t, f.pool, `{"id":"move-id","started":true,"from":{"dir":"A"},"to":{"dir":"B"}}`)
	request := &MoveRequest{from: json.RawMessage(`{"dir": "A"}`), to: json.RawMessage(`{"dir": "B"}`)}
	old := newMigrationDiskStore(t)
	putBlobs(t, old, "text", markerKey("move-id"), leftFile, "replay/1/2026-10-08/2.gz")
	putBlobs(t, old, "own-id\n", installationKey)
	store := Erasing(newMoving(f.pool, request, old, f.now), f.left)
	if _, err := store.Delete(ctx, leftFile); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, old, leftFile)
	setMigration(t, f.pool, `null`)
	f.add(t, "move-id", StoredStorage{Backend: "disk", Dir: old.dir})
	if _, err := store.DeletePrefix(ctx, "replay/1/"); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, old, "replay/1/2026-10-08/2.gz")
	if err := os.RemoveAll(old.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeletePrefix(ctx, "replay/1/"); err == nil {
		t.Error("the storage is away, and there is no error")
	}
}

func TestOnlyOld(t *testing.T) {
	old := &OldStorageError{cause: errLeftMarker, left: true}
	for _, test := range []struct {
		err  error
		want bool
	}{{old, true}, {errors.Join(old, old), true}, {fmt.Errorf("delete: %w", errors.Join(nil, old)), true}, {fmt.Errorf("delete: %w", os.ErrPermission), false}, {errors.Join(old, os.ErrPermission), false}, {os.ErrPermission, false}, {nil, false}} {
		if got := OnlyOld(test.err); got != test.want {
			t.Errorf("%v: %v", test.err, got)
		}
	}
}

func TestTwoEmptyIDsDoNotMatch(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	if _, err := f.pool.Exec(ctx, `update instance_settings set settings=settings-'replay_storage_owner'`); err != nil {
		t.Fatal(err)
	}
	store := newMigrationDiskStore(t)
	putBlobs(t, store, "text", leftFile, markerKey("id"))
	putBlobs(t, store, "\n", installationKey)
	f.add(t, "id", StoredStorage{Backend: "disk", Dir: store.dir})
	if _, err := Erasing(f.now, f.left).Delete(ctx, leftFile); !OnlyOld(err) || !strings.Contains(err.Error(), errLeftConfirm.Error()) {
		t.Errorf("error = %v", err)
	}
	assertBlob(t, ctx, store, leftFile, "text")
}
