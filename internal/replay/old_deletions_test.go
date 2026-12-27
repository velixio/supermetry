package replay

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

const moveOfAB = `{"id":"move-id","started":true,"from":{"dir":"A"},"to":{"dir":"B"}}`

func requestAB() *MoveRequest {
	return &MoveRequest{from: json.RawMessage(`{"dir": "A"}`), to: json.RawMessage(`{"dir": "B"}`)}
}

func notes(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var text string
	if err := pool.QueryRow(context.Background(), `select coalesce(string_agg(storage || ':' || name, ' ' order by storage, name), '') from old_storage_deletions`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

// all is that no file is needed, and that none is to be deleted in the storage in use.
var all = noted(func(_ context.Context, names []string) ([]string, error) { return names, nil })

func noted(unneeded func(context.Context, []string) ([]string, error)) NotedDeletions {
	return NotedDeletions{Unneeded: unneeded, InUse: func(_ context.Context, name string) error { return errors.New("not in use: " + name) }}
}

// refusesFile refuses to delete one file.
type refusesFile struct {
	BlobStore
	key string
}

func (s refusesFile) Delete(ctx context.Context, key string) (int64, error) {
	if key == s.key {
		return 0, os.ErrPermission
	}
	return s.BlobStore.Delete(ctx, key)
}

func TestNotedDeletions(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	setMigration(t, f.pool, moveOfAB)
	files := []string{"chunks/a", "chunks/b", "difcache/1/a/file"}
	names := []string{"chunks/a", "chunks/b", "difcache/1/a/"}
	old := newMigrationDiskStore(t)
	putBlobs(t, old, "text", append(files, markerKey("move-id"))...)
	putBlobs(t, old, "own-id\n", installationKey)
	good, away, wrong := f.addDisk(t, "good", files...), f.addDisk(t, "gone", files...), f.addDisk(t, "wrong", files...)
	putBlobs(t, f.now, "text", files...)
	f.wrap = func(store BlobStore) BlobStore {
		if store.(*DiskStore).dir == wrong.dir {
			return refusesFile{store, "chunks/a"}
		}
		return store
	}
	if err := os.Rename(away.dir, away.dir+"-away"); err != nil {
		t.Fatal(err)
	}
	store := Erasing(newMoving(f.pool, requestAB(), refusesFile{old, "chunks/a"}, f.now), f.left)

	for range 2 { // the same names again change nothing
		if err := RecordDeletions(ctx, f.pool, store, names...); err != nil {
			t.Fatal(err)
		}
	}
	if got := notes(t, f.pool); strings.Count(got, ":") != 12 {
		t.Fatalf("notes %q, want 3 for each of the 4 storages", got)
	}
	// The storage in use does not wait for the others.
	if _, err := DeleteInUse(store).Delete(ctx, "chunks/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteInUse(store).DeletePrefix(ctx, "difcache/1/a/"); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, f.now, "chunks/a")
	assertBlobMissing(t, ctx, f.now, files[2])
	assertBlob(t, ctx, old, "chunks/a", "text")
	assertBlob(t, ctx, good, "chunks/a", "text")

	err := DeleteRecorded(ctx, f.pool, store, all)
	if !OnlyOld(err) || strings.Count(err.Error(), OldStorageFailure) != 3 {
		t.Errorf("error = %v, want one for each of three storages", err)
	}
	// The refused file holds up none of those after it.
	if got, want := notes(t, f.pool), "gone:chunks/a gone:chunks/b gone:difcache/1/a/ move-id:chunks/a wrong:chunks/a"; got != want {
		t.Errorf("notes %q, want %q", got, want)
	}
	for _, key := range files {
		assertBlobMissing(t, ctx, good, key)
	}
	for _, disk := range []*DiskStore{old, wrong} {
		assertBlob(t, ctx, disk, "chunks/a", "text")
		assertBlobMissing(t, ctx, disk, "chunks/b")
		assertBlobMissing(t, ctx, disk, files[2])
	}
	assertBlob(t, ctx, f.now, "chunks/b", "text") // it was only noted

	// All storages are back, and the chunk is needed again: the server can read it in the old
	// storage of the move, and only there.
	if err := os.Rename(away.dir+"-away", away.dir); err != nil {
		t.Fatal(err)
	}
	f.wrap = func(store BlobStore) BlobStore { return store }
	f.left = NewLeftStorages(f.pool, leftSecret, f.left.running, f.now, f.left.open)
	store = Erasing(newMoving(f.pool, requestAB(), old, f.now), f.left)
	if err := DeleteRecorded(ctx, f.pool, store, noted(func(_ context.Context, names []string) ([]string, error) {
		return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == "chunks/a" }), nil
	})); err != nil {
		t.Fatal(err)
	}
	if got := notes(t, f.pool); got != "" {
		t.Errorf("notes %q", got)
	}
	assertBlob(t, ctx, store, "chunks/a", "text")
	assertBlobMissing(t, ctx, away, "chunks/b")
	assertBlobMissing(t, ctx, away, files[2])
}

// A storage that refuses everything is not asked for each file, but each file gets its turn.
func TestNotedDeletionsInAStorageThatRefuses(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	var files []string
	for _, letter := range "abcdefgh" {
		files = append(files, "chunks/"+string(letter))
	}
	disk := f.addDisk(t, "id", files...)
	f.wrap = func(store BlobStore) BlobStore { return deniedStore{store} }
	store := Erasing(f.now, f.left)
	if err := RecordDeletions(ctx, f.pool, store, files...); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"chunks/a chunks/b chunks/c chunks/d chunks/e", "chunks/a chunks/b chunks/f chunks/g chunks/h"} {
		before := ""
		if err := f.pool.QueryRow(ctx, `select coalesce(max(tried_at), '-infinity')::text from old_storage_deletions`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if err := DeleteRecorded(ctx, f.pool, store, all); !OnlyOld(err) {
			t.Fatalf("error = %v", err)
		}
		var tried string
		if err := f.pool.QueryRow(ctx, `select string_agg(name, ' ' order by name) from old_storage_deletions where tried_at > $1::timestamptz`, before).Scan(&tried); err != nil || tried != want {
			t.Errorf("tried %q, %v; want %q", tried, err, want)
		}
	}
	assertBlob(t, ctx, disk, files[0], "text")

	// Without the entry on the list they are about the storage in use, if that is known to be the
	// one of the start.
	f.list = nil
	f.save(t)
	var deleted []string
	inUse := NotedDeletions{Unneeded: all.Unneeded, InUse: func(_ context.Context, name string) error { deleted = append(deleted, name); return nil }}
	run := func(what string, want error) {
		t.Helper()
		err := DeleteRecorded(ctx, f.pool, store, inUse)
		if want == nil && (err != nil || notes(t, f.pool) != "" || !slices.Equal(slices.Sorted(slices.Values(deleted)), files)) {
			t.Errorf("%s: %v, notes %q, deleted %q", what, err, notes(t, f.pool), deleted)
		}
		// No storage on the list is the reason, so none is to be given up.
		if want != nil && (!OnlyOld(err) || !strings.Contains(err.Error(), usedPlace+": "+want.Error()) || strings.Contains(err.Error(), "choose") || OldStorageText(err.Error()) != err.Error() || len(deleted) != 0) {
			t.Errorf("%s: %v, deleted %q", what, err, deleted)
		}
	}
	run("no note of the start", errUsedLost)
	used := func(dir string) {
		t.Helper()
		raw, err := json.Marshal(usedStorage{Storage: sealedStorage(t, StoredStorage{Backend: "disk", Dir: dir}), ID: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `update instance_settings set settings=settings || jsonb_build_object('replay_storage_used', $1::jsonb)`, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	used(f.now.dir)
	run("the storage has lost the ID", errUsedLost)
	putBlobs(t, f.now, "own-id\n", installationKey)
	used(disk.dir)
	run("the start was with another one", errUsedOther)
	used(f.now.dir)
	run("in use", nil)
}

// A storage can get another role while its notes are carried out.
func TestNotesStopWhenTheStorageIsUsedAgain(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	disk := f.addDisk(t, "id", "chunks/a")
	store := Erasing(f.now, f.left)
	if err := RecordDeletions(ctx, f.pool, store, "chunks/a"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRecorded(ctx, f.pool, store, noted(func(_ context.Context, names []string) ([]string, error) {
		f.saveRaw(t, `null`) // another server starts with it now
		return names, nil
	})); err != nil {
		t.Error(err)
	}
	assertBlob(t, ctx, disk, "chunks/a", "text")
	if got := notes(t, f.pool); got != "id:chunks/a" {
		t.Errorf("notes %q", got)
	}
}

// The note of a file that is needed again goes, but not one that was made since the look: the
// upload that needed the file can be gone.
func TestANoteThatIsMadeAgainStays(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	disk := f.addDisk(t, "id", "chunks/a")
	store := Erasing(f.now, f.left)
	record := func() {
		t.Helper()
		if err := RecordDeletions(ctx, f.pool, store, "chunks/a"); err != nil {
			t.Fatal(err)
		}
	}
	record()
	looks := 0
	if err := DeleteRecorded(ctx, f.pool, store, noted(func(_ context.Context, names []string) ([]string, error) {
		if looks++; looks > 1 {
			return names, nil
		}
		record()
		return nil, nil
	})); err != nil || looks != 2 || notes(t, f.pool) != "" {
		t.Errorf("%d looks, notes %q, %v", looks, notes(t, f.pool), err)
	}
	assertBlobMissing(t, ctx, disk, "chunks/a")
}

func TestFilesOfUploadsAreNeeded(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	if _, err := pool.Exec(ctx, `
		insert into orgs(id, name, slug) overriding system value values (7, 'o', 'o');
		insert into app_artifact_bundles(org_id, site_ids, checksum, state, chunks) values (7, '{}', repeat('a', 40), 'ok', '{c1}');
		insert into app_dif_uploads(org_id, site_ids, checksum, name, state, chunks) values (7, '{}', repeat('d', 40), 'n', 'ok', '{c2}')`); err != nil {
		t.Fatal(err)
	}
	names := strings.Fields(strings.NewReplacer("aa", strings.Repeat("a", 40), "dd", strings.Repeat("d", 40)).Replace(strings.Join([]string{"chunks/c1", "chunks/c2", "bundles/7/aa/", "difs/7/dd", "difcache/7/dd/x/y", "chunks/aa",
		"bundles/7/dd/", "bundles/8/aa/", "difs/7/aa", "difcache/8/dd/", "remote-symbols/x"}, " ")))
	needed, gone := names[3], names[8]
	got, err := UnneededFiles(ctx, pool, names)
	if err != nil || !slices.Equal(got, names[5:]) {
		t.Errorf("%q, %v; want %q", got, err, names[5:])
	}
	// The move copies such a file, although an upload before it was noted.
	setMigration(t, pool, moveOfAB)
	old, now := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, old, "text", needed, gone, markerKey("move-id"))
	store := newMoving(pool, requestAB(), old, now)
	if err := RecordDeletions(ctx, pool, store, needed, gone); err != nil {
		t.Fatal(err)
	}
	if err := store.Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, now, needed, "text")
	assertBlobMissing(t, ctx, now, gone)
	if got := notes(t, pool); got != "" {
		t.Errorf("notes %q after a move that has left nothing", got)
	}
}

func TestNothingIsNotedWithoutAnOldStorage(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	now := newMigrationDiskStore(t)
	for name, test := range map[string]struct {
		state    string
		store    BlobStore
		notBegun bool
	}{
		"no move":                 {`null`, now, false},
		"before the restart":      {moveOfAB, now, false},
		"another request":         {`{"id":"other","from":{"dir":"A"},"to":{"dir":"C"}}`, newMoving(pool, requestAB(), now, now), false},
		"a move without the rest": {`{"complete":true,"version":1,"from":{"dir":"A"},"to":{"dir":"B"}}`, newMoving(pool, requestAB(), now, now), false},
		"not begun":               {`{"from":{"dir":"A"},"to":{"dir":"B"}}`, newMoving(pool, requestAB(), now, now), true},
	} {
		setMigration(t, pool, test.state)
		err := RecordDeletions(ctx, pool, test.store, "chunks/a")
		if test.notBegun != (err != nil) || test.notBegun && (!OnlyOld(err) || !strings.Contains(err.Error(), errNotBegun.Error())) {
			t.Errorf("%s: %v", name, err)
		}
		if got := notes(t, pool); got != "" {
			t.Errorf("%s: notes %q", name, got)
		}
	}
}

// After a restart only the notes know which files of the old storage are deleted.
func TestAMoveDoesNotBringNotedFilesBack(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	setMigration(t, pool, moveOfAB)
	old, now := newMigrationDiskStore(t), newMigrationDiskStore(t)
	files := []string{"bundles/1/a/x/file", "difs/1/a", "bundles/1/b/file", "chunks/a"}
	putBlobs(t, old, "text", append(files, markerKey("move-id"))...)
	store := newMoving(pool, requestAB(), old, now)
	if err := RecordDeletions(ctx, pool, store, "bundles/1/a/", "difs/1/a", "chunks/a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Move(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range files {
		assertBlobMissing(t, ctx, old, key)
	}
	assertBlobMissing(t, ctx, now, files[0])
	assertBlobMissing(t, ctx, now, files[1])
	assertBlob(t, ctx, now, files[2], "text")
	assertBlob(t, ctx, now, files[3], "text") // it can be needed again; or else the next sweep finds it
}

// While a slow storage deletes, an upload can need one of the next files again.
func TestNotedFilesAreLookedAtAgain(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	disk := f.addDisk(t, "id", "chunks/a", "chunks/b")
	needed := false
	f.wrap = func(store BlobStore) BlobStore {
		return slowDelete{store, func() { time.Sleep(recordedLook + 100*time.Millisecond); needed = true }}
	}
	store := Erasing(f.now, f.left)
	if err := RecordDeletions(ctx, f.pool, store, "chunks/a", "chunks/b"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRecorded(ctx, f.pool, store, noted(func(_ context.Context, names []string) ([]string, error) {
		if needed {
			return nil, nil
		}
		return names, nil
	})); err != nil || notes(t, f.pool) != "" {
		t.Errorf("notes %q, %v", notes(t, f.pool), err)
	}
	assertBlobMissing(t, ctx, disk, "chunks/a")
	assertBlob(t, ctx, disk, "chunks/b", "text")
}

type slowDelete struct {
	BlobStore
	wait func()
}

func (s slowDelete) Delete(ctx context.Context, key string) (int64, error) {
	if strings.HasPrefix(key, chunkFolder) {
		s.wait()
	}
	return s.BlobStore.Delete(ctx, key)
}

// The notes stay valid when the use of the old storage is stopped before the move has begun.
func TestAStorageThatIsStoppedKeepsItsNotes(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	old := newMigrationDiskStore(t)
	from, to := StoredStorage{Backend: "disk", Dir: old.dir}, StoredStorage{Backend: "disk", Dir: f.now.dir}
	raw := moveOf(t, from, to, migrationCheckpoint{ID: "move-id"})
	setMigration(t, f.pool, string(raw))
	if err := f.pool.QueryRow(ctx, `select settings->'replay_migration' from instance_settings`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	request, err := OpenMoveRequest(leftSecret, raw)
	if err != nil {
		t.Fatal(err)
	}
	store := Erasing(newMoving(f.pool, request, old, f.now), f.left)
	if err := RecordDeletions(ctx, f.pool, store, "chunks/a"); err != nil {
		t.Fatal(err)
	}
	list, err := LeftAfterStop(leftSecret, raw, nil, resolveLeft(to), resolveLeft, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.saveRaw(t, string(list))
	setMigration(t, f.pool, `null`)
	putBlobs(t, old, "text", "chunks/a") // and no marker
	if err := DeleteRecorded(ctx, f.pool, store, all); !OnlyOld(err) {
		t.Errorf("error = %v", err)
	}
	if got := notes(t, f.pool); got != "move-id:chunks/a" {
		t.Errorf("notes %q", got)
	}
}

// A move that is stopped has given the old storage the ID, so deletions reach it afterwards.
func TestAStoppedMoveLeavesAStorageThatCanBeCleaned(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	old := newMigrationDiskStore(t)
	stays := "bundles/1/abc/" + strings.Repeat(strings.Repeat("x", 200)+"/", 6) + "a"
	putBlobs(t, old, "text", stays, "chunks/a")
	s3 := newPartsFixture(t)
	from, to := StoredStorage{Backend: "disk", Dir: old.dir}, s3.stored("replays")
	setMigration(t, f.pool, string(moveOf(t, from, to, migrationCheckpoint{})))
	load := func() (raw []byte) {
		if err := f.pool.QueryRow(ctx, `select settings->'replay_migration' from instance_settings`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	request, err := OpenMoveRequest(leftSecret, load())
	if err != nil {
		t.Fatal(err)
	}
	if err := newMoving(f.pool, request, old, s3.S3Store).Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, old, "chunks/a")
	assertBlob(t, ctx, old, installationKey, "own-id\n")
	list, err := LeftAfterStop(leftSecret, load(), nil, resolveLeft(to), resolveLeft, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.saveRaw(t, string(list))
	setMigration(t, f.pool, `null`)
	if _, err := Erasing(f.now, f.left).Delete(ctx, stays); err != nil {
		t.Fatal(err)
	}
	assertBlobMissing(t, ctx, old, stays)
}
