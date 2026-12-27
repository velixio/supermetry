package profileerasure

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"supermetry/internal/config"
	"supermetry/internal/replay"
)

// leave puts a folder on the list of the storages with files left in them.
func (f workerFixture) leave(t *testing.T, dir string) *Worker {
	t.Helper()
	secret := bytes.Repeat([]byte{7}, 32)
	sealed, err := replay.SealStoredStorage(secret, replay.StoredStorage{Backend: "disk", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `update instance_settings set settings=settings || jsonb_build_object('replay_storage_owner', '{"id":"own-id"}'::jsonb, 'replay_left_storages',
		jsonb_build_array(jsonb_build_object('id','left','marker','left','reason','stopped','left_at',now(),'storage',$1::jsonb)))`, json.RawMessage(sealed)); err != nil {
		t.Fatal(err)
	}
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: t.TempDir()})
	left := replay.NewLeftStorages(f.pool, secret, running, f.blobs, func(storage replay.StorageSettings) (replay.BlobStore, error) {
		return replay.NewDiskStore(storage.Dir.V)
	})
	return NewWorker(f.pool, f.store, replay.Erasing(f.blobs, left), fakeWorkerClock{now: f.now})
}

// A storage that was left has recordings of the person. The index names only one of them.
func TestTheRecordingsInAStorageThatIsLeftGoToo(t *testing.T) {
	ctx := context.Background()
	f := newWorkerFixture(t)
	dir := t.TempDir() + "/old"
	old, err := replay.NewDiskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBefore := replay.SessionKey(f.siteID, f.now.AddDate(0, 0, -1), 100) // the visit began before midnight
	unlisted := replay.SessionKey(f.siteID, f.now, 101)
	shared := replay.SessionKey(f.siteID, f.now, 102)
	others := []string{replay.SessionKey(f.siteID, f.now, 200), replay.SessionKey(f.siteID+1, f.now, 100), replay.SessionKey(f.siteID, f.now.AddDate(0, 0, -5), 100)}
	of := append([]string{f.blobKey, dayBefore, unlisted}, others...)
	for _, key := range append(of, shared, "storage-move/left", "supermetry-installation.txt") {
		if _, err := old.PutIfAbsent(ctx, key, strings.NewReader("own-id")); err != nil {
			t.Fatal(err)
		}
	}
	// Two more visits of the person.
	if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		select $1,30,$2::date,$3::timestamptz,10,session,1,$4 from unnest('{101,102}'::bigint[]) session`, f.siteID, f.now, f.now, f.profileID); err != nil {
		t.Fatal(err)
	}
	var other int64
	if err := f.pool.QueryRow(ctx, `insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values ($1,'customer-2',$2,$2) returning id`, f.siteID, f.now).Scan(&other); err != nil {
		t.Fatal(err)
	}
	worker := f.leave(t, dir)

	// The disk is away.
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got := f.pass(t, worker, StatusPending)
		if text := errorText(got.LastError); !strings.Contains(text, replay.OldStorageFailure) || !strings.Contains(text, "see the storages used before") || replay.OldStorageText(text) != text {
			t.Fatalf("error %q", text)
		}
		if shown := got.ShownError(); shown == nil || *shown != errorText(got.LastError) {
			t.Errorf("people see %v", shown)
		}
	}
	if left := countFiles(t, f.blobs, []string{f.blobKey}); left != 0 {
		t.Error("the storage in use waits for the old one")
	}

	// It is back.
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	worker = f.leave(t, dir) // the pause after a failure is over
	f.pass(t, worker, StatusSettling)
	if left := countFiles(t, old, []string{f.blobKey, dayBefore, unlisted, shared}); left != 0 {
		t.Errorf("%d recordings of the person are left", left)
	}
	if left := countFiles(t, old, others); left != len(others) {
		t.Errorf("%d recordings of others are there, want %d", left, len(others))
	}

	// By now the index names a recording of such a visit for someone else.
	f.index(t, 102, other)
	if _, err := old.PutIfAbsent(ctx, shared, strings.NewReader("other")); err != nil {
		t.Fatal(err)
	}
	if err := worker.deleteLeftRecordings(ctx, f.request); err != nil {
		t.Fatal(err)
	}
	if countFiles(t, old, []string{shared}) != 1 {
		t.Error("the recording of someone else is gone")
	}
	if _, err := f.pool.Exec(ctx, `delete from replay_sessions where session_id=102`); err != nil {
		t.Fatal(err)
	}
	f.pass(t, worker, StatusDone)
	if countFiles(t, old, []string{shared}) != 0 {
		t.Error("the last pass does not look at the visits again")
	}

	// "This storage no longer exists" ends it.
	if _, err := f.pool.Exec(ctx, `update instance_settings set settings=settings-'replay_left_storages'`); err != nil {
		t.Fatal(err)
	}
	if err := worker.deleteLateRecordings(ctx); err != nil {
		t.Error(err)
	}
}

// Without the storage the request is done, once it is off the list.
func TestARequestWaitsOnlyForStoragesOnTheList(t *testing.T) {
	f := newWorkerFixture(t)
	worker := f.leave(t, t.TempDir()+"/gone")
	f.pass(t, worker, StatusPending)
	if _, err := f.pool.Exec(context.Background(), `update instance_settings set settings=settings-'replay_left_storages'`); err != nil {
		t.Fatal(err)
	}
	f.pass(t, worker, StatusSettling)
	f.pass(t, worker, StatusDone)
}
