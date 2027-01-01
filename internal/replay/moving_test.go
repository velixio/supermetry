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
	"github.com/minio/minio-go/v7"

	"supermetry/internal/testpg"
)

const (
	firstRecording  = "replay/1/2026-10-08/1.gz"
	secondRecording = "replay/1/2026-10-08/2.gz"
)

// gatedStore stops at the first read of a file until the gate is open.
type gatedStore struct {
	*DiskStore
	key           string
	reached, gate chan struct{}
}

func newGatedStore(t *testing.T, key string) *gatedStore {
	return &gatedStore{newMigrationDiskStore(t), key, make(chan struct{}), make(chan struct{})}
}

type gatedReader struct {
	io.ReadCloser
	store *gatedStore
	begun bool
}

// first puts the file with the gate first. A disk has an order of its own.
func (s *gatedStore) first(blobs []BlobInfo) {
	slices.SortStableFunc(blobs, func(a, b BlobInfo) int {
		switch s.key {
		case a.Key:
			return -1
		case b.Key:
			return 1
		}
		return 0
	})
}

func (s *gatedStore) List(ctx context.Context, prefix string) ([]BlobInfo, error) {
	blobs, err := s.DiskStore.List(ctx, prefix)
	s.first(blobs)
	return blobs, err
}

func (s *gatedStore) listReadable(ctx context.Context, prefix string, skipped func(string, error)) ([]BlobInfo, error) {
	blobs, err := s.DiskStore.listReadable(ctx, prefix, skipped)
	s.first(blobs)
	return blobs, err
}

func (s *gatedStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	reader, err := s.DiskStore.Open(ctx, key)
	if err != nil || key != s.key {
		return reader, err
	}
	return &gatedReader{ReadCloser: reader, store: s}, nil
}

func (r *gatedReader) Read(p []byte) (int, error) {
	if !r.begun {
		r.begun = true
		r.store.reached <- struct{}{}
		<-r.store.gate
	}
	return r.ReadCloser.Read(p[:1]) // one byte at a time, so that a stop comes before the end
}

func addSite(t *testing.T, pool *pgxpool.Pool, id int, erased bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		with org as (insert into orgs(name, slug) values ('Org', 'org-' || $1::int) returning id)
		insert into sites(id, org_id, public_id, name, timezone, retention_class, erased_at) overriding system value
		select $1, id, lpad($1::int::text, 12, '0'), 'Site', 'UTC', 30, case when $2 then now() end from org`, id, erased); err != nil {
		t.Fatal(err)
	}
}

// eraseRecording does what an erasure of a person does in the database.
func eraseRecording(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `delete from replay_sessions where blob_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		with request as (
			insert into profile_erasure_requests(site_id, profile_id, external_hash, requested_by)
			values (1, 1, sha256($1::text::bytea), 'user:1') returning id)
		insert into profile_erasure_blobs(request_id, blob_key, deleted_at) select id, $1, now() from request`, key); err != nil {
		t.Fatal(err)
	}
}

func mustIndex(t *testing.T, pool *pgxpool.Pool, store BlobStore) {
	t.Helper()
	if err := indexRecordings(context.Background(), pool, store); err != nil {
		t.Fatal(err)
	}
}

func finished(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	checkpoint, err := loadMigrationCheckpoint(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return checkpoint.Complete
}

func TestADeletionReachesBothStorages(t *testing.T) {
	ctx := context.Background()
	disk := func(t *testing.T) BlobStore { return newMigrationDiskStore(t) }
	s3 := func(t *testing.T) BlobStore { return newPartsFixture(t).S3Store }
	for name, places := range map[string][2]func(*testing.T) BlobStore{
		"disk to disk": {disk, disk}, "disk to S3": {disk, s3}, "S3 to disk": {s3, disk},
	} {
		for what, remove := range map[string]func(BlobStore) (int64, error){
			"file":   func(s BlobStore) (int64, error) { return s.Delete(ctx, secondRecording) },
			"folder": func(s BlobStore) (int64, error) { return s.DeletePrefix(ctx, "replay/1/") },
		} {
			t.Run(name+", "+what, func(t *testing.T) {
				pool, _ := testpg.New(t)
				from, to := places[0](t), places[1](t)
				putBlobs(t, from, "old", firstRecording, secondRecording)
				mustIndex(t, pool, from)
				moving := newMoving(pool, &MoveRequest{}, from, to)

				// Before the move has begun, nothing proves that this is the old storage.
				if _, err := remove(moving); err == nil || !strings.Contains(err.Error(), "not begun") {
					t.Fatalf("error = %v, want one", err)
				}
				moving.turns.missed = map[string]bool{} // as after a restart

				failing := newMoving(pool, &MoveRequest{}, from, &failForStore{taker: to.(taker), key: secondRecording})
				if err := failing.Move(ctx); err == nil {
					t.Fatal("no error")
				}
				assertBlobMissing(t, ctx, from, firstRecording)
				putBlobs(t, to, "part", secondRecording) // of a visit that goes on
				if freed, err := remove(moving); err != nil || freed < 7 {
					t.Fatalf("freed %d, %v", freed, err)
				}
				assertBlobMissing(t, ctx, from, secondRecording)
				assertBlobMissing(t, ctx, to, secondRecording)
				if err := moving.Move(ctx); err != nil {
					t.Fatal(err)
				}
				assertBlobMissing(t, ctx, to, secondRecording)
				if !finished(t, pool) {
					t.Error("the move is not finished")
				}
			})
		}
	}
}

// The copy stops, so the deletion does not wait for a large file, and the new storage
// never has the file.
func TestADeletionDuringTheCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for name, target := range map[string]func(*testing.T) BlobStore{
		"disk": func(t *testing.T) BlobStore { return newMigrationDiskStore(t) },
		"S3":   func(t *testing.T) BlobStore { return newPartsFixture(t).S3Store },
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newGatedStore(t, firstRecording), target(t)
			putBlobs(t, from, strings.Repeat("x", 1000), firstRecording)
			putBlobs(t, from, "text", secondRecording, "difs/1/abc")
			mustIndex(t, pool, from)
			moving := newMoving(pool, &MoveRequest{}, from, to)
			moved := make(chan error, 1)
			go func() { moved <- moving.Move(ctx) }()
			<-from.reached

			// Another file does not wait.
			if _, err := moving.Delete(ctx, "difs/1/abc"); err != nil {
				t.Fatal(err)
			}
			// Somebody who does not wait for the end gets an error, and the file goes too.
			short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
			_, err := moving.Delete(short, firstRecording)
			stop()
			if err == nil {
				t.Fatal("the deletion was reported as done during the copy")
			}
			deleted := make(chan error, 1)
			go func() {
				_, err := moving.Delete(ctx, firstRecording)
				deleted <- err
			}()
			close(from.gate)
			if err := errors.Join(<-moved, <-deleted); err != nil {
				t.Fatal(err)
			}
			for _, store := range []BlobStore{from.DiskStore, to} {
				assertBlobMissing(t, ctx, store, firstRecording)
				assertBlobMissing(t, ctx, store, "difs/1/abc")
			}
			assertBlob(t, ctx, to, secondRecording, "text")
		})
	}
}

// brokenStore does not answer while down is set.
type brokenStore struct {
	*DiskStore
	down bool
}

func (s *brokenStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.down {
		return nil, errors.New("no answer")
	}
	return s.DiskStore.Open(ctx, key)
}

func TestADeletionFailsWithoutTheOldStorage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := &brokenStore{DiskStore: newMigrationDiskStore(t)}, newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording, secondRecording, "difs/1/abc")
	mustIndex(t, pool, from)
	if err := newMoving(pool, &MoveRequest{}, from, &failAfterStore{taker: to, remaining: 0}).Move(ctx); err == nil {
		t.Fatal("no error")
	}
	moving := newMoving(pool, &MoveRequest{}, from, to)
	putBlobs(t, to, "part", firstRecording)

	from.down = true
	for range 2 {
		if _, err := moving.Delete(ctx, firstRecording); err == nil || !strings.Contains(err.Error(), OldStorageFailure) {
			t.Fatalf("error = %v, want the one of the old storage", err)
		}
	}
	assertBlobMissing(t, ctx, to, firstRecording) // the new one is cleaned
	if _, err := moving.Open(ctx, secondRecording); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read: %v, want an error that does not say that the file is missing", err)
	}
	_, _ = moving.Delete(ctx, "difs/1/abc") // of a caller that does not try again
	from.down = false

	// A disk that is not mounted.
	name := from.dir
	from.dir = t.TempDir()
	if _, err := moving.Delete(ctx, firstRecording); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("error = %v, want one about the disk", err)
	}
	from.dir = filepath.Join(from.dir, "missing")
	if _, err := moving.Delete(ctx, firstRecording); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v, want one that does not say that the file is missing", err)
	}
	from.dir = name

	if _, err := moving.Delete(ctx, firstRecording); err != nil {
		t.Fatal(err)
	}
	if err := moving.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, secondRecording, "text")
	for _, store := range []BlobStore{from, to} {
		assertBlobMissing(t, ctx, store, firstRecording)
		assertBlobMissing(t, ctx, store, "difs/1/abc")
	}
}

// waitingStore does not answer until the caller gives up.
type waitingStore struct {
	BlobStore
	calls int
}

func (s *waitingStore) Delete(ctx context.Context, _ string) (int64, error) {
	s.calls++
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestSeveralDeletionsAskAnOldStorageThatDoesNotAnswerOnce(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	keys := []string{firstRecording, secondRecording, "replay/1/2026-10-08/3.gz"}
	putBlobs(t, from, "text", keys...)
	mustIndex(t, pool, from)
	if err := newMoving(pool, &MoveRequest{}, from, &failAfterStore{taker: to, remaining: 0}).Move(ctx); err == nil {
		t.Fatal("no error")
	}
	putBlobs(t, to, "part", keys...)
	moving := newMoving(pool, &MoveRequest{}, from, to)
	moving.oldWait = 50 * time.Millisecond
	silent := &waitingStore{BlobStore: from}
	moving.old = silent
	files := NewDeletions(moving)
	for i, key := range keys {
		freed, oldErr, err := files.Delete(ctx, key)
		if !errors.As(oldErr, new(*OldStorageError)) || err != nil || freed == 0 || silent.calls != 1 {
			t.Fatalf("file %d: freed %d, %v, %v after %d calls; want one call and the error of the old storage", i, freed, oldErr, err, silent.calls)
		}
		assertBlobMissing(t, ctx, to, key)
		assertBlob(t, ctx, from, key, "text")
	}

	// A new attempt asks again. The files of the last one were not forgotten by the move.
	moving.old = from
	if _, oldErr, err := NewDeletions(moving).Delete(ctx, keys[0]); oldErr != nil || err != nil {
		t.Fatal(oldErr, err)
	}
	if err := moving.Move(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		assertBlobMissing(t, ctx, from, key)
		assertBlobMissing(t, ctx, to, key)
	}
}

func TestDeletionsAfterTheMove(t *testing.T) {
	ctx := context.Background()
	for name, left := range map[string]bool{"nothing is left": false, "a file is left": true} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
			putBlobs(t, from, "text", firstRecording)
			mustIndex(t, pool, from)
			if left {
				putBlobs(t, from, "text", "replay/1/2026-10-08/x.gz")
				old := time.Now().Add(-2 * indexDelay)
				if err := os.Chtimes(filepath.Join(from.dir, "replay/1/2026-10-08/x.gz"), old, old); err != nil {
					t.Fatal(err)
				}
			}
			if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
				t.Fatal(err)
			}
			if !finished(t, pool) {
				t.Fatal("the move is not finished")
			}
			opened := 0
			server := NewMovingStore(pool, &MoveRequest{}, to, func() (BlobStore, error) {
				opened++
				return from, nil
			})
			// The old folder is empty, or has only the file that was left.
			if _, err := server.Delete(ctx, firstRecording); err != nil {
				t.Fatal(err)
			}
			assertBlobMissing(t, ctx, to, firstRecording)
			if _, err := server.DeletePrefix(ctx, "replay/1/"); err != nil {
				t.Fatal(err)
			}
			if rest, err := listMoved(ctx, from); err != nil || len(rest) != 0 {
				t.Errorf("the old storage has %v, %v", rest, err)
			}
			if want := map[bool]int{true: 1}[left]; opened != want {
				t.Errorf("the old storage was opened %d times, want %d", opened, want)
			}

			// Nothing is left there any more, so nothing needs it.
			if err := server.Move(ctx); err != nil {
				t.Fatal(err)
			}
			assertLeft(t, pool, 0)
			from.dir = t.TempDir()
			for _, store := range []BlobStore{server, newMoving(pool, &MoveRequest{}, from, to)} {
				if _, err := store.DeletePrefix(ctx, "replay/1/"); err != nil {
					t.Errorf("a deletion without the old storage: %v", err)
				}
			}
		})
	}
}

func TestReadsDuringTheMove(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "old", firstRecording, "chunks/abc")
	putBlobs(t, to, "new", secondRecording)
	mustIndex(t, pool, from)
	moving := newMoving(pool, &MoveRequest{}, from, to)
	assertBlob(t, ctx, moving, firstRecording, "old")
	assertBlob(t, ctx, moving, "chunks/abc", "old")
	assertBlob(t, ctx, moving, secondRecording, "new")
	assertBlobMissing(t, ctx, moving, "chunks/none")
	if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_storage_owner}', '{"id":"id"}')`); err != nil {
		t.Fatal(err)
	}
	putBlobs(t, from, "id", "supermetry-installation.txt")
	assertBlobMissing(t, ctx, moving, "supermetry-installation.txt")

	// A name that the new storage cannot have.
	long := "bundles/1/" + strings.Repeat("x", 300)
	short := newPartsFixture(t)
	putBlobs(t, short.S3Store, "old", long)
	assertBlob(t, ctx, newMoving(pool, &MoveRequest{}, short.S3Store, to), long, "old")

	// The file moves between the two looks.
	hooked := NewMovingStore(pool, &MoveRequest{}, to, func() (BlobStore, error) {
		return from, moving.Move(ctx)
	})
	assertBlob(t, ctx, hooked, firstRecording, "old")
	assertBlob(t, ctx, moving, "chunks/abc", "old")
}

// What an older version deleted only in the new storage does not come back.
func TestErasedRecordingsAreNotMoved(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	addSite(t, pool, 1, false)
	addSite(t, pool, 2, true)
	const ofProject = "replay/2/2026-10-08/1.gz"
	sheet, sheetOfProject := CSSKey(1, "abcdef"), CSSKey(2, "abcdef")
	putBlobs(t, from, "text", firstRecording, secondRecording, ofProject, sheet, sheetOfProject)
	mustIndex(t, pool, from)
	eraseRecording(t, pool, firstRecording)
	if _, err := pool.Exec(ctx, `delete from replay_sessions where site_id = 2`); err != nil {
		t.Fatal(err)
	}
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{firstRecording, ofProject, sheetOfProject} {
		assertBlobMissing(t, ctx, from, key)
		assertBlobMissing(t, ctx, to, key)
	}
	assertBlob(t, ctx, to, secondRecording, "text")
	assertBlob(t, ctx, to, sheet, "text")
	assertLeft(t, pool, 0)
}

func TestARecordingWithoutAnEntryStays(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", secondRecording)
	mustIndex(t, pool, from)
	putBlobs(t, from, "text", firstRecording, "replay/unknown")
	moving := newMoving(pool, &MoveRequest{}, from, to)

	// The entry of a live visit can still come.
	if err := moving.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, secondRecording, "text")
	if finished(t, pool) {
		t.Fatal("the move is finished although an entry can still come")
	}
	old := time.Now().Add(-2 * indexDelay)
	for _, key := range []string{firstRecording, "replay/unknown"} {
		if err := os.Chtimes(filepath.Join(from.dir, key), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := moving.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, from, firstRecording, "text")
	assertBlobMissing(t, ctx, to, firstRecording)
	assertLeft(t, pool, 2)
	assertBlob(t, ctx, moving, firstRecording, "text") // and can be read
}

func TestAnErrorOfTheDatabaseKeepsTheRecording(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording, "chunks/abc")
	mustIndex(t, pool, from)
	if _, err := pool.Exec(ctx, `alter table profile_erasure_blobs rename to other`); err != nil {
		t.Fatal(err)
	}
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err == nil || !strings.Contains(err.Error(), "look up") {
		t.Fatalf("error = %v, want the one of the database", err)
	}
	assertBlob(t, ctx, from, firstRecording, "text")
	assertBlobMissing(t, ctx, to, firstRecording)
	assertBlob(t, ctx, to, "chunks/abc", "text")
}

func TestRemoveLeftovers(t *testing.T) {
	ctx := context.Background()
	store := newMigrationDiskStore(t)
	name := incomingPrefix + strings.Repeat("A", 26)
	folders := []string{"bundles/1/abc", "difs/1", "difcache/1/abc/id", "remote-symbols/electron"}
	putBlobs(t, store, "text", "difs/1/abc")
	for i, age := range []time.Duration{2 * incomingAge, incomingAge / 2} {
		for _, folder := range folders {
			path := filepath.Join(store.dir, folder, name[:len(name)-1]+string(rune('A'+i)))
			modified := time.Now().Add(-age)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o750), os.WriteFile(path, nil, 0o600), os.Chtimes(path, modified, modified)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.RemoveLeftovers(ctx); err != nil {
		t.Fatal(err)
	}
	for _, folder := range folders {
		files, err := filepath.Glob(filepath.Join(store.dir, folder, incomingPrefix+"*"))
		if err != nil || len(files) != 1 {
			t.Errorf("%s has %v, %v; want only the new one", folder, files, err)
		}
	}
	assertBlob(t, ctx, store, "difs/1/abc", "text")
}

// The files that were left cannot be counted without the old storage.
func TestFilesThatWereLeftStayCountedWithoutTheDisk(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	setMigration(t, pool, fmt.Sprintf(`{"id":"marker","started":true,"complete":true,"version":%d,"left":3}`, MoveVersion))
	putBlobs(t, from, "text", firstRecording, markerKey("marker"))
	name := from.dir
	from.dir = t.TempDir()
	server := newMoving(pool, &MoveRequest{}, from, to)
	if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("error = %v, want one about the disk", err)
	}
	assertLeft(t, pool, 3)
	shown := &OldStorage{State: OldFilesLeft}
	if shown.Look(ctx, server); shown.State != OldUnreachable {
		t.Errorf("state %s, want %s", shown.State, OldUnreachable)
	}
	if _, err := server.Delete(ctx, firstRecording); err == nil || !strings.Contains(err.Error(), "Stop using the old storage") {
		t.Errorf("error = %v, want one with the way out", err)
	}
	from.dir = name
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertLeft(t, pool, 1)
}

type hookTaker struct {
	taker
	copied func()
}

func (s hookTaker) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error) {
	had, err := s.taker.take(ctx, key, source, size, mode)
	s.copied()
	return had, err
}

// deleteInOld is what a server does in the old storage when it deletes a file.
func deleteInOld(t *testing.T, server *MovingStore, key string) {
	t.Helper()
	if _, err := server.deleteOld(t.Context(), key, func(ctx context.Context, old BlobStore) (int64, error) { return old.Delete(ctx, key) }); err != nil {
		t.Error(err)
	}
}

// Another server deletes the file in both storages before the copy has its name in the
// new one.
func TestADeletionByAnotherServerDuringTheCopy(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording, "difs/1/abc")
	mustIndex(t, pool, from)
	second := newMoving(pool, &MoveRequest{}, from, to)
	first := newMoving(pool, &MoveRequest{}, from, hookTaker{to, func() {
		for _, key := range []string{firstRecording, "difs/1/abc"} {
			deleteInOld(t, second, key)
		}
	}})
	if err := first.Move(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{firstRecording, "difs/1/abc"} {
		assertBlobMissing(t, ctx, to, key)
	}
}

func TestARecordingMadeAfterAnErasureIsMoved(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	addSite(t, pool, 1, false)
	addSite(t, pool, 2, true)
	const ofProject = "replay/2/2026-10-08/1.gz"
	eraseRecording(t, pool, firstRecording)
	putBlobs(t, from, "text", firstRecording, ofProject)
	mustIndex(t, pool, from)
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, firstRecording, "text")
	assertBlobMissing(t, ctx, to, ofProject)
	assertBlobMissing(t, ctx, from, ofProject)
}

func TestDeleteANameTheDiskCannotHave(t *testing.T) {
	ctx := context.Background()
	store := newMigrationDiskStore(t)
	putBlobs(t, store, "text", "bundles/1/file")
	for _, key := range []string{"bundles/1/" + strings.Repeat("x", 300), "bundles/1/file/inside"} {
		if freed, err := store.Delete(ctx, key); err != nil || freed != 0 {
			t.Errorf("%.30s: freed %d, %v", key, freed, err)
		}
	}
	assertBlob(t, ctx, store, "bundles/1/file", "text")
}

// The end of the request does not end the copy that is under way.
func TestADeletionAfterAStopDuringTheCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const from0, to0 = `{"backend":"disk","dir":"/a"}`, `{"backend":"disk","dir":"/b"}`
	for name, after := range map[string]string{
		"stopped":               `null`,
		"another storage saved": `{"from":` + to0 + `,"to":{"backend":"disk","dir":"/c"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newGatedStore(t, firstRecording), newMigrationDiskStore(t)
			putBlobs(t, from, strings.Repeat("x", 1000), firstRecording)
			putBlobs(t, from, "text", secondRecording)
			mustIndex(t, pool, from)
			setMigration(t, pool, `{"from":`+from0+`,"to":`+to0+`}`)
			var raw []byte
			if err := pool.QueryRow(ctx, `select settings->'replay_migration' from instance_settings`).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			request, err := OpenMoveRequest(nil, raw)
			if err != nil {
				t.Fatal(err)
			}
			moving := newMoving(pool, request, from, to)
			moved := make(chan error, 1)
			go func() { moved <- moving.Move(ctx) }()
			<-from.reached
			if after == "null" {
				_, err = pool.Exec(ctx, `update instance_settings set settings=settings-'replay_migration'`)
			} else {
				setMigration(t, pool, after)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := moving.Open(ctx, "replay/1/2026-10-08/9.gz"); !errors.Is(err, fs.ErrNotExist) || !moving.over.Load() {
				t.Fatalf("read: %v, over %v", err, moving.over.Load())
			}
			short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
			_, err = moving.Delete(short, firstRecording)
			stop()
			if err == nil || strings.Contains(err.Error(), OldStorageFailure) {
				t.Fatalf("error = %v, want one that is not about the old storage", err)
			}
			deleted := make(chan error, 1)
			go func() {
				_, err := moving.Delete(ctx, firstRecording)
				deleted <- err
			}()
			close(from.gate)
			if err := errors.Join(<-moved, <-deleted); err != nil {
				t.Fatal(err)
			}
			assertBlobMissing(t, ctx, to, firstRecording)
			assertBlob(t, ctx, from.DiskStore, secondRecording, "text")
			assertBlobMissing(t, ctx, to, secondRecording)
		})
	}
}

// Without its disk, the source looks like a file that another server has deleted.
func TestTheDiskGoesAwayAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "first ", firstRecording)
	putBlobs(t, to, "second", firstRecording)
	mustIndex(t, pool, from)
	name := from.dir
	if err := newMoving(pool, &MoveRequest{}, from, hookTaker{to, func() { from.dir = t.TempDir() }}).Move(ctx); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("error = %v, want one about the disk", err)
	}
	assertBlob(t, ctx, to, firstRecording, "first second")
	from.dir = name
	if err := newMoving(pool, &MoveRequest{}, from, to).Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, firstRecording, "first second")
	assertBlobMissing(t, ctx, from, firstRecording)
	assertLeft(t, pool, 0)
}

// A server without its lock must not delete: another one can have moved the file meanwhile.
func TestTheLockIsLostAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	mustIndex(t, pool, from)
	hook := func() {
		var ended int
		if err := pool.QueryRow(ctx, `
			select count(pg_terminate_backend(pid)) from pg_locks
			where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			  and objid = (hashtext('supermetry:replay-migration')::bigint & 4294967295)::oid`).Scan(&ended); err != nil || ended != 1 {
			t.Errorf("ended %d connections, %v", ended, err)
		}
		if _, err := from.Delete(ctx, firstRecording); err != nil {
			t.Error(err)
		}
	}
	if err := newMoving(pool, &MoveRequest{}, from, hookTaker{to, hook}).Move(ctx); err == nil {
		t.Fatal("no error")
	}
	assertBlob(t, ctx, to, firstRecording, "text")
}

// A save can end the request between a copy and its deletion: the copy must still go.
func TestTheRequestEndsAfterTheCopy(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	mustIndex(t, pool, from)
	other := newMoving(pool, &MoveRequest{}, from, to)
	hook := func() {
		deleteInOld(t, other, firstRecording)
		tag, err := pool.Exec(ctx, `
			update instance_settings
			set settings = jsonb_set(settings, '{replay_migration}', '{"from":{"x":1}}')`)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("replaced %d requests, %v", tag.RowsAffected(), err)
		}
	}
	if err := newMoving(pool, &MoveRequest{}, from, hookTaker{to, hook}).Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, to, firstRecording)
}

// Deletions fail in a folder that can only be read, so the state must offer a way out.
func TestTheOldFolderIsReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to every folder")
	}
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	mustIndex(t, pool, from)
	server := newMoving(pool, &MoveRequest{}, from, to)
	state := func() OldState {
		shown := &OldStorage{State: OldNotBegun}
		shown.Look(ctx, server)
		return shown.State
	}
	if err := os.Chmod(from.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(from.dir, 0o700) })
	if got := state(); got != OldNotBegun {
		t.Errorf("before the first run: %s", got)
	}
	if err := server.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	if got := state(); got != OldUnreachable {
		t.Errorf("after a failed run: %s", got)
	}
	if err := os.Chmod(from.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := server.Move(ctx); err != nil {
		t.Fatal(err)
	}
	if server.oldFailed.Load() {
		t.Error("a good run does not take the failure back")
	}
	assertBlob(t, ctx, to, firstRecording, "text")
}

// cancelStore ends the run while the old storage is asked.
type cancelStore struct {
	*DiskStore
	cancel context.CancelFunc
}

func (s cancelStore) Open(ctx context.Context, _ string) (io.ReadCloser, error) {
	s.cancel()
	return nil, ctx.Err()
}

// Nobody should give up a good old storage because of something else.
func TestOtherErrorsAreNotOfTheOldStorage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording)
	mustIndex(t, pool, from)
	server := newMoving(pool, &MoveRequest{}, from, to)
	want := func(name string, want OldState) {
		t.Helper()
		shown := &OldStorage{State: OldNotBegun}
		if shown.Look(ctx, server); shown.State != want {
			t.Errorf("%s: %s, want %s", name, shown.State, want)
		}
	}
	fails := func(ctx context.Context) {
		t.Helper()
		if err := server.Move(ctx); err == nil {
			t.Fatal("no error")
		}
	}
	name := from.dir
	from.dir = t.TempDir()
	fails(ctx)
	want("the old folder is empty", OldUnreachable)

	exec(`alter table app_dif_uploads rename to away`)
	fails(ctx)
	want("the database fails during the run", OldNotBegun)
	exec(`alter table away rename to app_dif_uploads`)
	fails(ctx)
	want("the old folder is empty again", OldUnreachable)
	from.dir = name

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	good := to.dir
	to.dir = file // no folder, so nothing can be stored there
	fails(ctx)
	want("the new storage fails", OldNotBegun)
	to.dir = good

	stopped, cancel := context.WithCancel(ctx)
	server.old = cancelStore{from, cancel}
	fails(stopped)
	server.old = from
	want("the run was cancelled", OldNotBegun)

	exec(`alter table instance_settings rename to away`)
	want("the database fails now", OldNotBegun)
	exec(`alter table away rename to instance_settings`)
	if err := server.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, firstRecording, "text")
}

func TestTheStateOfTheOldStorage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := &brokenStore{DiskStore: newMigrationDiskStore(t)}, newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording, secondRecording)
	mustIndex(t, pool, from)
	server := newMoving(pool, &MoveRequest{}, from, to)
	want := func(want OldState) {
		t.Helper()
		shown := &OldStorage{State: OldNotBegun}
		if shown.Look(ctx, server); shown.State != want || shown.CanStop() != (want == OldUnreachable) {
			t.Errorf("state %s, stop offered %v; want %s", shown.State, shown.CanStop(), want)
		}
	}
	want(OldNotBegun)
	from.down = true
	want(OldUnreachable)
	from.down = false
	name := from.dir
	from.dir = t.TempDir()
	want(OldNotBegun) // the first run finds out
	if err := server.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	want(OldUnreachable)
	from.dir = name
	server = newMoving(pool, &MoveRequest{}, from, &failAfterStore{taker: to, remaining: 1})
	if err := server.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	want(OldMoving)
	from.dir = t.TempDir()
	want(OldUnreachable)
}

// refusingStore takes files and lists them, but deletes none.
type refusingStore struct {
	*DiskStore
	refuses bool
	opened  atomic.Int32
}

func (s *refusingStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if isMoved(key) {
		s.opened.Add(1)
	}
	return s.DiskStore.Open(ctx, key)
}

func (s *refusingStore) Delete(ctx context.Context, key string) (int64, error) {
	if s.refuses {
		return 0, minio.ErrorResponse{StatusCode: 403, Code: "AccessDenied"}
	}
	return s.DiskStore.Delete(ctx, key)
}

// Once all files are copied, a storage that refuses deletions can be given up.
func TestAnOldStorageThatRefusesDeletions(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := &refusingStore{DiskStore: newMigrationDiskStore(t), refuses: true}, newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording, secondRecording, "difs/1/abc")
	mustIndex(t, pool, from)
	server := newMoving(pool, &MoveRequest{}, from, to)
	want := func(want OldState) {
		t.Helper()
		shown := &OldStorage{State: OldNotBegun}
		if shown.Look(ctx, server); shown.State != want || shown.CanStop() != (want == OldRefuses) {
			t.Errorf("state %s, stop offered %v; want %s", shown.State, shown.CanStop(), want)
		}
	}
	err := server.Move(ctx)
	if err == nil || !strings.Contains(err.Error(), "did not delete 3 files") || !strings.Contains(err.Error(), "Stop using the old storage") || !strings.Contains(err.Error(), "status 403") || strings.Contains(err.Error(), "not moved") {
		t.Fatalf("error = %v, want one about the deletions", err)
	}
	for _, key := range []string{firstRecording, secondRecording, "difs/1/abc"} {
		assertBlob(t, ctx, to, key, "text")
		assertBlob(t, ctx, from, key, "text")
	}
	want(OldRefuses)
	if _, err := server.Delete(ctx, secondRecording); err == nil || !strings.Contains(err.Error(), oldStorageWayOut) {
		t.Fatalf("error = %v, want one with the way out", err)
	}
	want(OldRefuses)

	from.opened.Store(0)
	if err := server.Move(ctx); err != nil || from.opened.Load() != 0 {
		t.Errorf("the next run reads %d files again, %v", from.opened.Load(), err)
	}

	from.refuses = false
	server.paused = time.Time{}
	if err := server.Move(ctx); err != nil {
		t.Fatal(err)
	}
	if server.oldRefuses.Load() || !finished(t, pool) {
		t.Error("the move does not end once deletions are allowed")
	}
	assertBlobMissing(t, ctx, from, firstRecording)

	// A deletion that works ends the pause too.
	server.oldRefuses.Store(true)
	server.pause()
	if !server.isPaused() {
		t.Error("no pause")
	}
	if server.noteDeletion(ctx, nil); server.isPaused() {
		t.Error("the pause goes on")
	}
}

// Only one of them is refused: that says nothing about the others, so the next run comes soon.
func TestOneRefusedDeletionDoesNotPauseTheMove(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := &refusingStore{DiskStore: newMigrationDiskStore(t), refuses: true}, newMigrationDiskStore(t)
	putBlobs(t, from, "text", firstRecording, "difs/1/abc")
	mustIndex(t, pool, from)
	server := newMoving(pool, &MoveRequest{}, from, afterCopy{to, func(key string) { from.refuses = key == firstRecording }})
	if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), "did not delete 1 files") {
		t.Fatalf("error = %v", err)
	}
	if server.isPaused() {
		t.Error("the move waits")
	}
}

// An error of the new storage or of this server's disk must not send anybody to the old one.
func TestTheErrorNamesTheRightPlace(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every folder")
	}
	ctx := context.Background()
	want := func(t *testing.T, server *MovingStore, place string) {
		t.Helper()
		if err := server.Move(ctx); err == nil || !strings.Contains(err.Error(), place+": ") {
			t.Errorf("the move: %v, want an error with %q", err, place)
		}
		if server.oldFailed.Load() || server.oldRefuses.Load() {
			t.Error("it counts as an error of the old storage")
		}
		shown := &OldStorage{State: OldNotBegun}
		if shown.Look(ctx, server); shown.CanStop() {
			t.Errorf("state %s: a good old storage can be given up", shown.State)
		}
	}
	t.Run("new storage", func(t *testing.T) {
		pool, _ := testpg.New(t)
		dir := t.TempDir()
		loop := filepath.Join(dir, "loop")
		if err := os.Symlink("loop", loop); err != nil {
			t.Fatal(err)
		}
		disk := func(dir string) StorageSettings {
			return StorageSettings{Backend: Value[string]{V: "disk"}, Dir: Value[string]{V: dir}}
		}
		if _, err := SameAsNew(disk(loop), disk(dir)); err == nil || inOtherPlace(err) {
			t.Errorf("the old folder: %v", err)
		}
		if same, err := SameAsNew(disk(dir), disk(dir)); err != nil || !same {
			t.Errorf("the same folder: %v, %v", same, err)
		}
		_, placeErr := SameAsNew(disk(dir), disk(loop))
		server := NewMovingStore(pool, &MoveRequest{}, newMigrationDiskStore(t), func() (BlobStore, error) { return nil, placeErr })
		want(t, server, newPlace)
		_, err := server.Delete(ctx, firstRecording)
		if err == nil || !strings.HasPrefix(err.Error(), OldStorageFailure+": "+newPlace+": ") || strings.Contains(err.Error(), oldStorageWayOut) || strings.Contains(err.Error(), dir) {
			t.Fatalf("deletion: %v", err)
		}
		if got := OldStorageText(err.Error()); got != err.Error() {
			t.Errorf("shown %q", got)
		}
		if got := OldStorageText(err.Error() + "\nmore"); got != "" {
			t.Errorf("shown %q", got)
		}
	})
	t.Run("waiting parts", func(t *testing.T) {
		pool, _ := testpg.New(t)
		f := newPartsFixture(t)
		f.add(t, f.S3Store, "one ")
		mustIndex(t, pool, f.S3Store)
		server := newMoving(pool, &MoveRequest{}, f.S3Store, newMigrationDiskStore(t))
		if err := os.Chmod(f.dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(f.dir, 0o700) })
		want(t, server, waitingPlace)
		if err := os.Chmod(f.dir, 0o500); err != nil { // to read is enough for the copy
			t.Fatal(err)
		}
		want(t, server, waitingPlace)
		if _, err := server.Delete(ctx, f.key); err == nil || strings.Contains(err.Error(), oldStorageWayOut) {
			t.Errorf("deletion: %v", err)
		}
		if err := os.Chmod(f.dir, 0o700); err != nil {
			t.Fatal(err)
		}
	})
}
