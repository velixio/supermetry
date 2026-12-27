package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/sentryapi"
	"supermetry/internal/testpg"
)

// leaveStorage puts a folder on the list, and returns a new erasing store for it.
func leaveStorage(t *testing.T, pool *pgxpool.Pool, now replay.BlobStore, dir string) replay.BlobStore {
	t.Helper()
	secret := bytes.Repeat([]byte{7}, 32)
	sealed, err := replay.SealStoredStorage(secret, replay.StoredStorage{Backend: "disk", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `update instance_settings set settings=settings || jsonb_build_object('replay_storage_owner', '{"id":"own-id"}'::jsonb, 'replay_left_storages',
		jsonb_build_array(jsonb_build_object('id','left','marker','left','reason','stopped','left_at',now(),'storage',$1::jsonb)))`, sealed); err != nil {
		t.Fatal(err)
	}
	return replay.Erasing(now, replay.NewLeftStorages(pool, secret, diskStorage(t.TempDir()), now, func(storage replay.StorageSettings) (replay.BlobStore, error) {
		return openReplayStore(storage, "")
	}))
}

func newStores(t *testing.T) (now, old *replay.DiskStore, dir string) {
	t.Helper()
	dir = t.TempDir() + "/old"
	now, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if old, err = replay.NewDiskStore(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := old.PutIfAbsent(context.Background(), "supermetry-installation.txt", strings.NewReader("own-id")); err != nil {
		t.Fatal(err)
	}
	return now, old, dir
}

func putFiles(t *testing.T, store replay.BlobStore, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, err := store.PutIfAbsent(context.Background(), key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
}

func fileNames(t *testing.T, store replay.BlobStore, folder string) (names []string) {
	t.Helper()
	files, err := store.List(context.Background(), folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		names = append(names, file.Key)
	}
	return names
}

func TestAProjectIsErasedInAStorageThatIsLeft(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	disk, old, dir := newStores(t)
	at := time.Now().UTC()
	putFiles(t, disk, replay.SessionKey(1, at, 1))
	putFiles(t, old, replay.SessionKey(1, at, 1), replay.CSSKey(1, "abc"), replay.SessionKey(2, at, 1), "storage-move/left")
	storage := leaveStorage(t, pool, disk, dir)
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	state := func() (erased, waits bool, entries int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select erased_at is not null, settings ? 'rows_erased', (select count(*) from replay_sessions where site_id=1) from sites where id=1`).Scan(&erased, &waits, &entries); err != nil {
			t.Fatal(err)
		}
		return erased, waits, entries
	}
	for range 2 {
		if err := eraseDeletedSites(ctx, pool, storage, at); err == nil || !strings.Contains(err.Error(), replay.OldStorageFailure) {
			t.Fatalf("error = %v, want the one of the old storage", err)
		}
		if erased, waits, entries := state(); erased || !waits || entries != 0 {
			t.Fatalf("erased %v, waits %v, %d entries; want a project without entries that waits", erased, waits, entries)
		}
		if names := fileNames(t, disk, "replay/1/"); len(names) != 0 {
			t.Fatalf("the storage in use has %q", names)
		}
	}
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, leaveStorage(t, pool, disk, dir), at); err != nil {
		t.Fatal(err)
	}
	if erased, _, _ := state(); !erased {
		t.Error("the project is not erased")
	}
	if names := fileNames(t, old, "replay/"); len(names) != 1 || !strings.HasPrefix(names[0], "replay/2/") {
		t.Errorf("the old storage has %q, want only the other project", names)
	}
}

func TestUploadsAreErasedInAStorageThatIsLeft(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture+`;
insert into app_artifact_bundles(id,org_id,site_ids,checksum,state) overriding system value values
	(1,1,'{1}',repeat('a',40),'ok'), (2,1,'{1,2}',repeat('b',40),'ok')`); err != nil {
		t.Fatal(err)
	}
	disk, old, dir := newStores(t)
	erased, living := "bundles/1/"+strings.Repeat("a", 40)+"/file", "bundles/1/"+strings.Repeat("b", 40)+"/file"
	putFiles(t, disk, erased, living)
	putFiles(t, old, erased, living, "storage-move/left")
	storage := leaveStorage(t, pool, disk, dir)
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	rows := func() (rows string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select string_agg(id::text, ' ' order by id) from app_artifact_bundles`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if err := eraseDeletedSites(ctx, pool, storage, time.Now()); err == nil {
		t.Fatal("no error")
	}
	if err := eraseReleaseData(ctx, pool, storage); err == nil || !strings.Contains(err.Error(), replay.OldStorageFailure) {
		t.Fatalf("error = %v, want the one of the old storage", err)
	}
	if names := fileNames(t, disk, "bundles/"); len(names) != 1 || names[0] != living {
		t.Errorf("the storage in use has %q", names)
	}
	if got := rows(); got != "2" {
		t.Errorf("uploads %s, want 2: the notes have the names of the files", got)
	}
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	if err := eraseReleaseData(ctx, pool, leaveStorage(t, pool, disk, dir)); err != nil {
		t.Fatal(err)
	}
	if names := fileNames(t, old, "bundles/"); len(names) != 1 || names[0] != living {
		t.Errorf("the old storage has %q", names)
	}
	if got := rows(); got != "2" {
		t.Errorf("uploads %s, want 2", got)
	}
}

// Only the listing of the storage in use knows chunks and files without an upload. While a
// storage that was left is away, they are deleted there all the same, and the names are kept.
func TestTheSweepRemembersWhatAStorageThatIsLeftStillHas(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	disk, old, dir := newStores(t)
	var chunks []string
	for i := range 3 {
		chunks = append(chunks, fmt.Sprintf("chunks/%040x", i+1))
	}
	lost := []string{fmt.Sprintf("difs/1/%040x", 9), fmt.Sprintf("difcache/1/%040x/a", 9)}
	for _, store := range []replay.BlobStore{disk, old} {
		putFiles(t, store, append(chunks, lost...)...)
	}
	putFiles(t, old, "storage-move/left")
	count := func(store replay.BlobStore) string {
		return fmt.Sprint(len(fileNames(t, store, "chunks/")), len(fileNames(t, store, "difs/")), len(fileNames(t, store, "difcache/")))
	}
	later := time.Now().Add(48 * time.Hour)
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{3, 0} {
		res, err := sentryapi.Sweep(ctx, pool, leaveStorage(t, pool, disk, dir), later, sentryapi.ChunkGrace)
		if err == nil || !strings.Contains(err.Error(), replay.OldStorageFailure) || res.Chunks != want {
			t.Errorf("%d chunks, error %v; want %d and the error of the old storage", res.Chunks, err, want)
		}
		if got := count(disk); got != "0 0 0" {
			t.Errorf("the storage in use has %s files, want none", got)
		}
	}
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	if res, err := sentryapi.Sweep(ctx, pool, leaveStorage(t, pool, disk, dir), later, sentryapi.ChunkGrace); err != nil || res.Chunks != 0 {
		t.Errorf("%d chunks, %v", res.Chunks, err)
	}
	if inUse, left := count(disk), count(old); inUse != "0 0 0" || left != "0 0 0" {
		t.Errorf("files in use %s, left %s", inUse, left)
	}
}

type watchedStore struct {
	replay.BlobStore
	look func()
}

func (s watchedStore) Delete(ctx context.Context, key string) (int64, error) {
	s.look()
	return s.BlobStore.Delete(ctx, key)
}

func (s watchedStore) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	s.look()
	return s.BlobStore.DeletePrefix(ctx, prefix)
}

func TestTheSweepHoldsNoConnectionForAStorageThatIsLeft(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	disk, old, dir := newStores(t)
	files := []string{fmt.Sprintf("difs/1/%040x", 9), fmt.Sprintf("chunks/%040x", 1)}
	putFiles(t, disk, files...)
	putFiles(t, old, append(files, "storage-move/left")...)
	leaveStorage(t, pool, disk, dir)
	calls := 0
	storages := replay.NewLeftStorages(pool, bytes.Repeat([]byte{7}, 32), diskStorage(t.TempDir()), disk, func(storage replay.StorageSettings) (replay.BlobStore, error) {
		store, err := openReplayStore(storage, "")
		return watchedStore{store, func() {
			calls++
			if used := pool.Stat().AcquiredConns(); used != 0 {
				t.Errorf("%d database connections are held", used)
			}
		}}, err
	})
	if _, err := sentryapi.Sweep(ctx, pool, replay.Erasing(disk, storages), time.Now().Add(48*time.Hour), sentryapi.ChunkGrace); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Errorf("%d calls, want 3", calls)
	}
}

// A copy of the database that starts with its own storage must not delete in the storages of
// the real server.
func TestACopyDoesNotDeleteInTheStoragesOfTheRealServer(t *testing.T) {
	pool, _ := newFilledProjects(t)
	ctx := context.Background()
	disk, old, dir := newStores(t)
	at := time.Now().UTC()
	file := replay.SessionKey(1, at, 1)
	putFiles(t, disk, file)
	putFiles(t, old, file, "storage-move/left")
	data, secret, first := &store.Store{Pool: pool}, bytes.Repeat([]byte{7}, 32), t.TempDir()
	begin := func(dir string) {
		t.Helper()
		if err := noteReplayStorage(ctx, data, replay.StartedStorage{MasterKey: secret, Env: config.ReplayEnv{Dir: dir}, Running: diskStorage(dir)}); err != nil {
			t.Fatal(err)
		}
	}
	begin(first)
	storage := leaveStorage(t, pool, disk, dir)
	begin(first)
	begin(t.TempDir()) // the copy
	if err := eraseDeletedSites(ctx, pool, storage, at); err == nil || !strings.Contains(err.Error(), "an administrator has to confirm") {
		t.Errorf("error = %v", err)
	}
	if names := fileNames(t, old, "replay/1/"); len(names) != 1 {
		t.Errorf("the storage of the real server has %q", names)
	}
	var audit string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws(' ', metadata->>'place', metadata->>'reason'), ', '), '') from audit_log where action='instance.replay_storage.left'`).Scan(&audit); err != nil || audit != first+" environment" {
		t.Errorf("audit %q, %v", audit, err)
	}
}

// One storage that was left is away. The other one is cleaned all the same, in every step.
func TestTheSweepGoesOnWithoutAStorageThatIsAway(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	disk, old, dir := newStores(t)
	var files []string
	for i := range 3 {
		files = append(files, fmt.Sprintf("chunks/%040x", i+1), fmt.Sprintf("difs/1/%040x", i+1))
	}
	putFiles(t, disk, files...)
	putFiles(t, old, append(files, "storage-move/left")...)
	storage := leaveStorage(t, pool, disk, dir)
	away, err := replay.SealStoredStorage(bytes.Repeat([]byte{7}, 32), replay.StoredStorage{Backend: "disk", Dir: t.TempDir() + "/away"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_left_storages}',
		jsonb_build_array(jsonb_build_object('id','away','marker','away','reason','stopped','left_at',now(),'storage',$1::jsonb)) || (settings->'replay_left_storages'))`, away); err != nil {
		t.Fatal(err)
	}
	res, err := sentryapi.Sweep(ctx, pool, storage, time.Now().Add(48*time.Hour), sentryapi.ChunkGrace)
	if err == nil || strings.Count(err.Error(), replay.OldStorageFailure) != 1 || res.Chunks != 3 {
		t.Errorf("%d chunks, error %v; want 3 and one error", res.Chunks, err)
	}
	if chunks, lost := fileNames(t, old, "chunks/"), fileNames(t, old, "difs/"); len(chunks)+len(lost) != 0 {
		t.Errorf("the storage that answers still has %q %q", chunks, lost)
	}
	if chunks, lost := fileNames(t, disk, "chunks/"), fileNames(t, disk, "difs/"); len(chunks)+len(lost) != 0 {
		t.Errorf("the storage in use still has %q %q", chunks, lost)
	}
}

// The old storage of a move is away: one sweep still deletes all chunks in the storage in use.
func TestTheSweepGoesOnWithoutTheOldStorageOfAMove(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, _, dir := newStores(t)
	used := t.TempDir()
	disk, err := replay.NewDiskStore(used)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	var sealed []json.RawMessage
	for _, dir := range []string{dir, used} {
		raw, err := replay.SealStoredStorage(secret, replay.StoredStorage{Backend: "disk", Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		sealed = append(sealed, raw)
	}
	if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings,'{replay_migration}',jsonb_build_object('id','m','started',true,'from',$1::jsonb,'to',$2::jsonb))`, sealed[0], sealed[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	moving, err := withOldReplayStore(ctx, pool, diskStorage(used), disk, config.ReplayEnv{}, "", secret)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		putFiles(t, disk, fmt.Sprintf("chunks/%040x", i+1))
	}
	storage := replay.Erasing(moving, replay.NewLeftStorages(pool, secret, diskStorage(used), moving, func(replay.StorageSettings) (replay.BlobStore, error) { return nil, os.ErrInvalid }))
	res, err := sentryapi.Sweep(ctx, pool, storage, time.Now().Add(48*time.Hour), sentryapi.ChunkGrace)
	if err == nil || !strings.Contains(err.Error(), replay.OldStorageFailure) || res.Chunks != 4 {
		t.Errorf("%d chunks, error %v; want 4 and the error of the old storage", res.Chunks, err)
	}
	if names := fileNames(t, disk, "chunks/"); len(names) != 0 {
		t.Errorf("the storage in use still has %q", names)
	}
}
