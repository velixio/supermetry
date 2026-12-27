package profileerasure

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"supermetry/internal/replay"
)

// oldStore is the storage before a move. It answers a deletion of these files with err, after
// some time.
type oldStore struct {
	replay.BlobStore
	refused func(key string) bool
	err     error
	after   time.Duration
	calls   int
}

func (s *oldStore) Delete(ctx context.Context, key string) (int64, error) {
	s.calls++
	if s.refused(key) {
		time.Sleep(s.after)
		return 0, s.err
	}
	return s.BlobStore.Delete(ctx, key)
}

func newOldStore(t *testing.T, f workerFixture) *oldStore {
	t.Helper()
	disk, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, text := range map[string]string{"storage-move/marker": "", "supermetry-installation.txt": "own-id"} {
		if _, err := disk.PutIfAbsent(context.Background(), key, strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.pool.Exec(context.Background(), `update instance_settings set settings=settings || '{"replay_storage_owner": {"id":"own-id"}, "replay_migration": {"id":"marker","started":true}}'`); err != nil {
		t.Fatal(err)
	}
	return &oldStore{BlobStore: disk}
}

func (f workerFixture) movingWorker(old, now replay.BlobStore) *Worker {
	return NewWorker(f.pool, f.store, replay.NewMovingStore(f.pool, &replay.MoveRequest{}, now, func() (replay.BlobStore, error) { return old, nil }), fakeWorkerClock{now: f.now})
}

// recordings writes files to both storages and returns their names. They are not listed.
func (f workerFixture) recordings(t *testing.T, old replay.BlobStore, count int) (keys []string) {
	t.Helper()
	for session := range int64(count) {
		key := replay.SessionKey(f.siteID, f.now, 300+session)
		f.write(t, key)
		if _, err := old.PutIfAbsent(context.Background(), key, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

func (f workerFixture) list(t *testing.T, keys []string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `insert into profile_erasure_blobs(request_id,blob_key,next_at)
		select $1,key,now()-interval '1 day' from unnest($2::text[]) key`, f.request.ID, keys); err != nil {
		t.Fatal(err)
	}
}

func countFiles(t *testing.T, store replay.BlobStore, keys []string) (count int) {
	t.Helper()
	for _, key := range keys {
		reader, err := store.Open(context.Background(), key)
		if err == nil {
			_ = reader.Close()
			count++
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return count
}

// The old storage fails once in an attempt, and then all files of the person still go in the
// storage in use, however many there are.
func TestAllFilesGoInTheNewStorageWithoutTheOldOne(t *testing.T) {
	for name, old := range map[string]oldStore{
		"it refuses":         {err: errors.New("denied")},
		"it does not answer": {err: fmt.Errorf("delete: %w", context.DeadlineExceeded), after: 300 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerFixture(t)
			store := newOldStore(t, f)
			store.err, store.after = old.err, old.after
			store.refused = func(string) bool { return true }
			keys := f.recordings(t, store, 5*recordingFailures)
			f.list(t, keys)
			worker := f.movingWorker(store, f.blobs)
			for attempt := 1; attempt <= 2; attempt++ {
				got := f.pass(t, worker, StatusPending)
				if store.calls != attempt || !strings.Contains(errorText(got.LastError), replay.OldStorageFailure) || got.SettleAfter == nil {
					t.Fatalf("attempt %d: %d calls of the old storage, request = %+v (%s)", attempt, store.calls, got, errorText(got.LastError))
				}
				if left := countFiles(t, f.blobs, keys); left != 0 {
					t.Fatalf("attempt %d: %d files are left in the new storage", attempt, left)
				}
				for _, key := range append(keys, f.blobKey) {
					f.want(t, key, false, true, false)
				}
				if attempt == 2 && got.Attempts != 2 {
					t.Errorf("%d attempts are counted, want 2: nothing was deleted in the second", got.Attempts)
				}
			}

			store.refused = func(string) bool { return false }
			f.pass(t, worker, StatusSettling)
			if left := countFiles(t, store, keys); left != 0 {
				t.Errorf("%d files are left in the old storage", left)
			}
			for _, key := range keys {
				f.want(t, key, false, false, false)
			}

			// The last look at the files, too.
			store.refused = func(string) bool { return true }
			store.calls = 0
			for _, key := range keys {
				f.write(t, key)
			}
			f.pass(t, worker, StatusPending)
			if left := countFiles(t, f.blobs, keys); left != 0 || store.calls != 1 {
				t.Errorf("last look: %d files are left, %d calls of the old storage", left, store.calls)
			}
		})
	}
}

// Files that only the old storage keeps take turns with the others, so that these go there
// in the next attempt.
func TestTheNextAttemptBeginsWithOtherFiles(t *testing.T) {
	f := newWorkerFixture(t)
	store := newOldStore(t, f)
	keys := f.recordings(t, store, 10)
	f.list(t, keys)
	store.err = errors.New("denied")
	store.refused = func(key string) bool { return key == keys[0] || key == keys[1] }
	worker := f.movingWorker(store, f.blobs)
	for range 3 {
		f.pass(t, worker, StatusPending)
	}
	if left := countFiles(t, store, keys); left != 2 {
		t.Errorf("%d files are left in the old storage, want the two that it refuses", left)
	}
	if left := countFiles(t, f.blobs, keys); left != 0 {
		t.Errorf("%d files are left in the new storage", left)
	}
}

// The limit is that of the storage in use, with and without an old one that fails, too.
func TestTheLimitCountsTheStorageInUse(t *testing.T) {
	f := newWorkerFixture(t)
	store := newOldStore(t, f)
	keys := f.recordings(t, store, 3*recordingFailures)
	f.list(t, keys)
	store.err = errors.New("denied")
	store.refused = func(string) bool { return true }
	now := &brokenBlobStore{BlobStore: f.blobs, broken: true}
	f.pass(t, f.movingWorker(store, now), StatusPending)
	if now.calls != recordingFailures || store.calls != 1 {
		t.Errorf("%d calls of the new storage, %d of the old one; want %d and 1", now.calls, store.calls, recordingFailures)
	}
}

// The files of a finished deletion that come late are treated alike.
func TestLateFilesGoInTheNewStorageWithoutTheOldOne(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	store := newOldStore(t, f)
	store.err = errors.New("denied")
	store.refused = func(string) bool { return false }
	worker := f.movingWorker(store, f.blobs)
	f.pass(t, worker, StatusSettling)
	f.pass(t, worker, StatusDone)
	keys := f.recordings(t, store, 3*recordingFailures)
	f.list(t, keys)
	store.refused = func(key string) bool { return key == keys[0] }
	store.calls = 0
	if err := worker.deleteLateRecordings(ctx); err == nil {
		t.Fatal("no error")
	}
	if left := countFiles(t, f.blobs, keys); left != 0 || store.calls != 1 {
		t.Fatalf("%d files are left in the new storage, %d calls of the old one", left, store.calls)
	}
	// The one that was refused is behind the others.
	var last string
	if err := f.pool.QueryRow(ctx, `select blob_key from profile_erasure_blobs where deletions=0 order by next_at desc limit 1`).Scan(&last); err != nil || last != keys[0] {
		t.Errorf("last is %s, %v; want %s", last, err, keys[0])
	}
	f.makeDue(t)
	if _, err := f.pool.Exec(ctx, `update profile_erasure_blobs set next_at=now()+interval '1 hour' where blob_key=$1`, keys[0]); err != nil {
		t.Fatal(err)
	}
	if err := worker.deleteLateRecordings(ctx); err != nil {
		t.Fatal(err)
	}
	if left := countFiles(t, store, keys); left != 1 {
		t.Errorf("%d files are left in the old storage, want the refused one", left)
	}
}
