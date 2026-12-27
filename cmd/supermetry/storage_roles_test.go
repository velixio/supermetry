package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
	"supermetry/internal/sentryapi"
	"supermetry/internal/testpg"
)

// erasedBundle is the folder of a bundle that has no row any more, and erasedFile a file in it. No
// job but the one of the notes finds it.
var (
	erasedBundle = "bundles/1/" + strings.Repeat("a", 40) + "/"
	erasedFile   = erasedBundle + "file"
)

// looksADayAgo moves the times of the looks at the storages used before back.
const looksADayAgo = `update old_storage_looks set tried_at=tried_at-interval '1 day', counted_at=counted_at-interval '1 day',
	empty_at=empty_at-interval '1 day'`

const installationFile = "supermetry-installation.txt"

// roles is a server whose storages change their roles, see internal/replay/roles.go. They are
// the folders A, B and C.
type roles struct {
	t       *testing.T
	pool    *pgxpool.Pool
	root    string
	saved   replay.StoredStorage
	running string
	store   replay.BlobStore
}

var rolesSecret = bytes.Repeat([]byte{7}, 32)

func newRoles(t *testing.T) *roles {
	t.Helper()
	pool, _ := testpg.New(t)
	if _, err := pool.Exec(t.Context(), releaseFixture); err != nil {
		t.Fatal(err)
	}
	r := &roles{t: t, pool: pool, root: t.TempDir()}
	r.saved = r.disk("A")
	r.start("A")
	return r
}

func (r *roles) disk(name string) replay.StoredStorage {
	return replay.StoredStorage{Backend: "disk", Dir: filepath.Join(r.root, name)}
}

func (r *roles) open(name string) *replay.DiskStore {
	r.t.Helper()
	disk, err := replay.NewDiskStore(r.disk(name).Dir)
	if err != nil {
		r.t.Fatal(err)
	}
	return disk
}

func (r *roles) startWith(name string, env config.ReplayEnv) {
	r.t.Helper()
	ctx := r.t.Context()
	running := diskStorage(r.disk(name).Dir)
	disk := r.open(name)
	opened, err := withOldReplayStore(ctx, r.pool, running, disk, env, r.root, rolesSecret)
	if err != nil {
		r.t.Fatal(err)
	}
	left := replay.NewLeftStorages(r.pool, rolesSecret, running, opened, func(storage replay.StorageSettings) (replay.BlobStore, error) {
		return openReplayStore(storage, r.root)
	})
	if err := noteReplayStorage(ctx, &store.Store{Pool: r.pool}, replay.StartedStorage{MasterKey: rolesSecret, Env: env, DataDir: r.root, Running: running, Pool: r.pool, Store: opened}); err != nil {
		r.t.Fatal(err)
	}
	r.running, r.store = name, replay.Erasing(opened, left)
}

func (r *roles) start(name string) {
	r.t.Helper()
	r.startWith(name, config.ReplayEnv{})
}

// save is a save in the dashboard, without a restart.
func (r *roles) save(name string, move bool) {
	r.t.Helper()
	next := r.disk(name)
	sealed, err := replay.SealStoredStorage(rolesSecret, next)
	if err != nil {
		r.t.Fatal(err)
	}
	resolve := func(stored replay.StoredStorage) replay.StorageSettings {
		return replay.ResolveStorage(config.ReplayEnv{}, r.root, stored)
	}
	save := replay.SavedStorage{Current: r.saved, Next: next, Running: resolve(r.disk(r.running)), Resolve: resolve, Move: move}
	var saved *replay.StorageSave
	if err := store.SetInstanceReplayStorage(r.t.Context(), &store.Store{Pool: r.pool}, 0, sealed, replay.OldStorageFailure, func(stored store.ReplayStorageState) (store.ReplayStorageSave, error) {
		saved, err = save.Save(rolesSecret, replay.StartState{Move: stored.Move, Left: stored.Left, Used: stored.Used}, resolve, time.Now())
		if err != nil {
			return store.ReplayStorageSave{}, err
		}
		return store.ReplayStorageSave{Move: saved.Move, Left: saved.Left, Notes: saved.Marker}, nil
	}); err != nil {
		r.t.Fatal(err)
	}
	if err := replay.MarkRunning(r.t.Context(), r.pool, r.store, saved); err != nil {
		r.t.Fatal(err)
	}
	r.saved = next
}

func (r *roles) move() error {
	r.t.Helper()
	return runReplayMigration(r.t.Context(), r.pool, replay.InUse(r.store), config.ReplayEnv{}, r.root, rolesSecret)
}

func (r *roles) mustMove() {
	r.t.Helper()
	if err := r.move(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *roles) sweep() error { return sentryapi.SweepErased(context.Background(), r.pool, r.store) }

func (r *roles) mustSweep() {
	r.t.Helper()
	if err := r.sweep(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *roles) rename(from, to string) {
	r.t.Helper()
	if err := os.Rename(r.disk(from).Dir, r.disk(to).Dir); err != nil {
		r.t.Fatal(err)
	}
}

// eraseWhileAway notes the bundle for a storage that is away, and brings that one back.
func (r *roles) eraseWhileAway(name string) {
	r.t.Helper()
	putFiles(r.t, r.open(name), erasedFile)
	r.rename(name, "away")
	if err := replay.RecordDeletions(r.t.Context(), r.pool, r.store, erasedBundle); err != nil {
		r.t.Fatal(err)
	}
	if err := r.sweep(); !replay.OnlyOld(err) {
		r.t.Fatalf("error = %v, want one of the old storage", err)
	}
	r.rename("away", name)
}

// state returns the list, the old storage of the request, and what the notes are about.
func (r *roles) state() string {
	r.t.Helper()
	var move, raw []byte
	var notes []string
	if err := r.pool.QueryRow(r.t.Context(), `
		select settings->'replay_migration', settings->'replay_left_storages', (select coalesce(array_agg(storage order by storage), '{}') from old_storage_deletions)
		from instance_settings`).Scan(&move, &raw, &notes); err != nil {
		r.t.Fatal(err)
	}
	list, err := replay.DecodeLeft(raw)
	if err != nil {
		r.t.Fatal(err)
	}
	keys := map[string]string{}
	var left, noted []string
	for _, entry := range list {
		_, place := entry.Describe(rolesSecret)
		name := filepath.Base(place)
		if entry.Unconfirmed {
			name += "?"
		}
		keys[entry.Marker] = name
		left = append(left, name)
	}
	text := "left " + strings.Join(slices.Sorted(slices.Values(left)), " ")
	if len(move) > 0 {
		var request struct {
			ID   string               `json:"id"`
			From struct{ Dir string } `json:"from"`
		}
		if err := json.Unmarshal(move, &request); err != nil {
			r.t.Fatal(err)
		}
		name := filepath.Base(request.From.Dir)
		text += ", old " + name
		if request.ID != "" {
			keys[request.ID] = name
		}
	}
	for _, note := range notes {
		name := keys[note]
		if name == "" {
			name = "in use"
		}
		noted = append(noted, name)
	}
	return text + ", notes " + strings.Join(noted, " ")
}

func (r *roles) want(want string) {
	r.t.Helper()
	if got := r.state(); got != want {
		r.t.Fatalf("state %q, want %q", got, want)
	}
}

func (r *roles) has(name, key string) bool {
	r.t.Helper()
	_, err := os.Stat(filepath.Join(r.disk(name).Dir, key))
	return err == nil
}

func (r *roles) files(name string) (names []string) {
	r.t.Helper()
	dir := r.disk(name).Dir
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			names = append(names, strings.TrimPrefix(path, dir+"/"))
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return names
}

func (r *roles) wantErased() {
	r.t.Helper()
	for _, name := range []string{"A", "B", "C"} {
		if r.has(name, erasedFile) {
			r.t.Errorf("%s still has the erased file", name)
		}
	}
}

// usedAgain has the storages B and A, which is in use for the second time with a note about it.
func usedAgain(t *testing.T) *roles {
	t.Helper()
	r := newRoles(t)
	r.save("B", false)
	r.want("left A, notes ")
	r.start("B")
	r.eraseWhileAway("A")
	r.want("left A, notes A")
	r.save("A", false)
	r.want("left A B, notes A")
	r.start("A")
	r.want("left B, notes in use")
	return r
}

func TestAStorageThatIsUsedAgainCarriesOutItsNotes(t *testing.T) {
	r := usedAgain(t)
	r.mustSweep()
	r.want("left B, notes ")
	r.wantErased()
}

// Between the save and the restart the server still deletes there, as in any storage of the list.
func TestNotesAreCarriedOutBeforeTheRestart(t *testing.T) {
	r := newRoles(t)
	r.save("B", false)
	r.start("B")
	r.eraseWhileAway("A")
	r.save("A", false)
	r.want("left A B, notes A")
	r.start("B") // or the server waits some minutes, because the storage was away
	r.mustSweep()
	r.want("left A, notes ")
	r.wantErased()
}

// Someone has uploaded the bundle again since the note.
func TestAStorageThatIsUsedAgainKeepsALivingUpload(t *testing.T) {
	r := usedAgain(t)
	if _, err := r.pool.Exec(t.Context(), `insert into app_artifact_bundles(org_id,site_ids,checksum,state) values (1,'{2}',repeat('a',40),'ok')`); err != nil {
		t.Fatal(err)
	}
	r.mustSweep()
	r.want("left B, notes ")
	if !r.has("A", erasedFile) {
		t.Error("the file of the living upload is gone")
	}
}

func TestAStorageThatIsUsedAgainIsLeftAgain(t *testing.T) {
	r := usedAgain(t)
	r.save("C", false)
	r.want("left A B, notes A")
	r.start("C")
	r.mustSweep()
	r.want("left A B, notes ")
	r.wantErased()
	// Or before the restart, while it is on the list and in use.
	r = usedAgain(t)
	r.save("C", false)
	r.mustSweep()
	r.want("left A B, notes ")
	r.wantErased()
}

func TestAStorageThatIsUsedAgainIsMoved(t *testing.T) {
	r := usedAgain(t)
	putFiles(t, r.open("A"), "bundles/1/living/file")
	r.save("C", true)
	r.want("left B, old A, notes A")
	r.start("C")
	if err := r.sweep(); !replay.OnlyOld(err) {
		t.Errorf("error = %v before the move has begun", err)
	}
	r.want("left B, old A, notes A")
	r.mustMove()
	r.want("left B, notes ")
	r.wantErased()
	if r.has("A", installationFile) || !r.has("C", "bundles/1/living/file") || r.has("C", "storage-move") && len(fileNames(t, r.open("C"), "storage-move/")) != 0 {
		t.Error("the move has not taken everything, or left something of its own")
	}
	// The save after a request goes back: what was noted is about the storage in use again.
	r = usedAgain(t)
	r.save("C", true)
	r.save("A", false)
	r.want("left B, notes in use")
	r.mustSweep()
	r.wantErased()
}

// "Leave in place", and then before the restart the decision to move.
func TestAStorageThatIsLeftIsMoved(t *testing.T) {
	r := usedAgain(t)
	r.save("C", false)
	r.want("left A B, notes A")
	r.save("C", true)
	r.want("left B, old A, notes A")
	r.start("C")
	r.mustMove()
	r.want("left B, notes ")
	r.wantErased()
	if _, err := r.store.Delete(t.Context(), movedRecording); err != nil {
		t.Errorf("a deletion after the move: %v", err)
	}
	// And the other way round: the marker of the request is the one of the list.
	r = usedAgain(t)
	r.save("C", true)
	r.save("C", true)
	r.want("left B, old A, notes A")
	r.save("B", true)
	r.want("left B, old A, notes A") // B leaves the list with the start
	r.save("C", true)
	r.save("A", false)
	r.save("B", false)
	r.want("left A B, notes A")
	r.start("B")
	r.mustSweep()
	r.want("left A, notes ")
	r.wantErased()
}

// Back to the old storage while files are moved from it.
func TestAMoveThatGoesBack(t *testing.T) {
	for _, before := range []bool{true, false} {
		r := newRoles(t)
		r.save("B", true)
		r.want("left , old A, notes ")
		if !r.has("A", installationFile) || len(fileNames(t, r.open("A"), "storage-move/")) != 1 {
			t.Error("the storage has no marker or ID after the save")
		}
		r.start("B")
		putFiles(t, r.open("A"), movedRecording) // no row, so the move does not take it at once
		_ = r.move()
		r.eraseWhileAway("A")
		r.start("B")
		r.want("left , old A, notes A")
		r.save("A", false)
		r.want("left A B, notes A")
		if before {
			if _, err := r.store.DeletePrefix(t.Context(), "replay/"); err != nil || r.has("A", movedRecording) {
				t.Errorf("a deletion before the restart does not reach the storage: %v", err)
			}
		} else {
			r.start("A")
			r.want("left B, notes in use")
		}
		r.mustSweep()
		r.wantErased()
	}
}

// The move that a save ends before the restart, with another storage.
func TestAMoveThatIsReplacedBeforeTheRestart(t *testing.T) {
	r := usedAgain(t)
	r.save("C", true)
	r.save("D", false)
	r.want("left A B, notes A")
	r.start("D")
	r.mustSweep()
	r.want("left A B, notes ")
	r.wantErased()
}

func TestAStartWithAnotherEnvironmentKeepsTheNotes(t *testing.T) {
	r := usedAgain(t)
	r.startWith("C", config.ReplayEnv{Dir: r.disk("C").Dir})
	r.want("left A? B?, notes A?")
	if err := r.sweep(); !replay.OnlyOld(err) {
		t.Errorf("error = %v", err)
	}
	if !r.has("A", erasedFile) {
		t.Error("the server deletes in a storage that nobody has confirmed")
	}
}

// The disk of the storage goes away between the save and the start: its folder is empty, or has
// what someone else keeps there.
func TestAMoveFromAStorageThatHasLostTheID(t *testing.T) {
	r := newRoles(t)
	putFiles(t, r.open("A"), "bundles/1/living/file")
	r.save("B", true)
	r.rename("A", "disk")
	putFiles(t, r.open("A"), "bundles/1/wrong/file")
	r.start("B")
	if err := r.move(); err == nil || !strings.Contains(err.Error(), "is its disk mounted?") {
		t.Errorf("error = %v", err)
	}
	if names := r.files("A"); !slices.Equal(names, []string{"bundles/1/wrong/file"}) {
		t.Errorf("the wrong folder has %q", names)
	}
	r.rename("A", "wrong")
	r.rename("disk", "A")
	r.mustMove()
	if !r.has("B", "bundles/1/living/file") || r.has("B", "bundles/1/wrong/file") {
		t.Error("the move has not taken the files of the right storage")
	}
}

// Its disk is away already when the storage is left.
func TestAStorageWithoutTheIDGetsNoMarker(t *testing.T) {
	r := newRoles(t)
	r.rename("A", "disk")
	save := &replay.StorageSave{Marker: "key", Owned: true}
	if err := replay.MarkRunning(t.Context(), r.pool, r.open("A"), save); err == nil || !strings.Contains(err.Error(), "is its disk mounted?") {
		t.Errorf("error = %v", err)
	}
	if names := r.files("A"); len(names) != 0 {
		t.Errorf("the folder has %q", names)
	}
}

// A storage of the list is used again while its disk is away.
func TestAnEmptyFolderIsNotAStorageThatIsUsedAgain(t *testing.T) {
	r := newRoles(t)
	r.save("B", false)
	r.start("B")
	r.eraseWhileAway("A")
	r.save("A", false)
	r.rename("A", "disk")
	r.start("A")
	r.want("left B?, notes in use")
	if err := r.sweep(); !replay.OnlyOld(err) {
		t.Errorf("error = %v", err)
	}
	r.want("left B?, notes in use")
	if r.has("A", installationFile) {
		t.Error("the empty folder has the ID")
	}
}

// The job of each hour: a storage without files leaves the list after two counts.
func TestAnEmptyStorageLeavesTheList(t *testing.T) {
	r := newRoles(t)
	putFiles(t, r.open("A"), "bundles/1/unknown/file")
	r.save("B", false)
	r.start("B")
	clean := func() {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), looksADayAgo); err != nil {
			t.Fatal(err)
		}
		if err := cleanLeftStorages(t.Context(), r.pool, r.store, config.ReplayEnv{}, rolesSecret, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	clean()
	clean()
	r.want("left A, notes ")
	if !r.has("A", "bundles/1/unknown/file") {
		t.Fatal("an unknown file was deleted")
	}
	if _, err := r.store.Delete(t.Context(), "bundles/1/unknown/file"); err != nil {
		t.Fatal(err)
	}
	clean()
	r.want("left A, notes ")
	clean()
	r.want("left , notes ")
	if !r.has("A", installationFile) || len(fileNames(t, r.open("A"), "storage-move/")) != 0 {
		t.Error("the marker stays, or the ID does not")
	}
	var audits, looks int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from audit_log where action='instance.replay_storage.left_empty' and actor_user_id is null), (select count(*) from old_storage_looks)`).Scan(&audits, &looks); err != nil || audits != 1 || looks != 0 {
		t.Errorf("%d audit entries, %d looks, %v", audits, looks, err)
	}
	r.save("A", false)
	r.start("A")
	r.want("left B, notes ")
}

// A recording that expired while its storage was away, and that storage is used again.
func TestAnExpiredRecordingGoesInAStorageThatIsUsedAgain(t *testing.T) {
	r := newRoles(t)
	const gone, day, stays = "replay/2/2026-01-05/1.gz", "replay/2/2026-01-05/", "replay/2/2026-01-06/1.gz"
	putFiles(t, r.open("A"), gone, stays)
	r.save("B", false)
	r.start("B")
	if err := replay.RecordDeletions(t.Context(), r.pool, r.store, day); err != nil {
		t.Fatal(err)
	}
	r.save("A", false)
	r.start("A")
	r.want("left B, notes in use")
	r.mustSweep()
	r.want("left B, notes ")
	if r.has("A", gone) || !r.has("A", stays) {
		t.Error("the expired recording is still there, or another one is not")
	}
}

// A version without the list has left storages. The next start tells it once, and nothing is
// deleted there.
func TestStoragesOfEarlierVersionsAreTold(t *testing.T) {
	r := newRoles(t)
	data := &store.Store{Pool: r.pool}
	stopped := func(name, more string) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `insert into audit_log(action,target_type,target_id,metadata) values ('instance.replay_storage.old_stopped','instance',1,jsonb_build_object('backend','disk','place',$1::text) || $2::jsonb)`, r.disk(name).Dir, more); err != nil {
			t.Fatal(err)
		}
	}
	want := func(want string) {
		t.Helper()
		earlier, err := store.EarlierReplayStorages(t.Context(), data)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, storage := range earlier {
			names = append(names, filepath.Base(storage.Place))
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("earlier %q, want %q", got, want)
		}
	}
	want("")
	stopped("X", "{}")
	stopped("A", "{}") // in use
	stopped("Y", "{}")
	stopped("X", "{}")
	stopped("Z", `{"listed":true}`) // by a version that has put it on the list
	putFiles(t, r.open("X"), erasedFile)
	r.start("A")
	want("Y X")
	r.mustSweep()
	r.want("left , notes ")
	if !r.has("X", erasedFile) {
		t.Error("a file was deleted without a confirmation")
	}
	if err := store.DismissEarlierReplayStorage(t.Context(), data, 0, r.disk("X").Dir); err != nil {
		t.Fatal(err)
	}
	r.start("A")
	want("Y") // not again
	// After a return to that version.
	r.save("B", false)
	r.start("B")
	stopped("A", "{}") // on the list
	stopped("X", "{}")
	r.start("B")
	want("Y X")
	// What this version ends is on the list.
	r.save("C", true)
	r.start("C")
	if err := store.StopOldReplayStorage(t.Context(), data, 0, replay.OldStorageFailure, func(stored store.ReplayStorageState) ([]byte, map[string]any, error) {
		return stored.Left, map[string]any{"backend": "disk", "place": "/ended"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	r.start("C")
	want("Y X")
}

// The save has written the marker and the ID into the storage, so it is no unmounted disk.
func TestAnEmptyStorageIsMoved(t *testing.T) {
	r := newRoles(t)
	if _, err := r.pool.Exec(t.Context(), `insert into app_artifact_bundles(org_id,site_ids,checksum,state,created_at) values (1,'{2}',repeat('a',40),'ok',now()-interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	r.save("B", true)
	r.start("B")
	r.rename("A", "away")
	if err := os.Mkdir(r.disk("A").Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.move(); err == nil {
		t.Error("the empty folder of a disk that is away was moved")
	}
	if err := os.RemoveAll(r.disk("A").Dir); err != nil {
		t.Fatal(err)
	}
	r.rename("away", "A")
	r.mustMove()
	r.want("left , notes ")
}

// A start whose environment sets another storage ends a move. Its old storage was forgotten.
func TestAStartThatEndsAMoveKeepsItsStorage(t *testing.T) {
	r := newRoles(t)
	r.save("B", true)
	r.start("B")
	putFiles(t, r.open("A"), movedRecording)
	_ = r.move()
	r.eraseWhileAway("A")
	r.want("left , old A, notes A")
	r.startWith("C", config.ReplayEnv{Dir: r.disk("C").Dir})
	r.want("left A? B?, notes A?")
	if err := runReplayMigration(t.Context(), r.pool, replay.InUse(r.store), config.ReplayEnv{Dir: r.disk("C").Dir}, r.root, rolesSecret); err != nil {
		t.Fatal(err)
	}
	r.want("left A? B?, notes A?")
}

// An empty storage stays on the list while something can still need it.
func TestAnEmptyStorageStaysWhileSomethingWaits(t *testing.T) {
	for name, test := range map[string]struct{ begin, end string }{
		"a noted deletion": {`insert into old_storage_deletions(storage,name) select settings->'replay_left_storages'->0->>'marker', 'chunks/a' from instance_settings`,
			`delete from old_storage_deletions`},
		"a move": {`update instance_settings set settings=settings || '{"replay_migration":{"id":"x"}}'`, `update instance_settings set settings=settings-'replay_migration'`},
		"the deletion of a person": {`insert into profile_erasure_requests(site_id,profile_id,external_hash,requested_by,status) values (2,1,sha256('1'),'user:1','pending')`,
			`update profile_erasure_requests set status='done', completed_at=now()`},
		"a deletion of a person that failed": {`insert into profile_erasure_requests(site_id,profile_id,external_hash,requested_by,status) values (2,1,sha256('1'),'user:1','failed')`,
			`update profile_erasure_requests set status='done', completed_at=now()`},
		"the deletion of a project": {`update sites set deleted_at=now()-interval '8 days', erasure_started_at=now() where id=6`, `update sites set erased_at=now() where id=6`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRoles(t)
			r.save("B", false)
			r.start("B")
			ctx, data := t.Context(), &store.Store{Pool: r.pool}
			exec := func(sql string) {
				t.Helper()
				if _, err := r.pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			// Only the look, because the job would carry out the noted deletion first.
			look := func() {
				t.Helper()
				exec(looksADayAgo)
				if err := dropEmptyStorages(ctx, data, r.store, config.ReplayEnv{}, rolesSecret, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			exec(test.begin)
			for range 3 {
				look()
			}
			if !strings.HasPrefix(r.state(), "left A,") || len(fileNames(t, r.open("A"), "storage-move/")) != 1 {
				t.Errorf("state %q", r.state())
			}
			exec(test.end)
			look()
			r.want("left , notes ")
		})
	}
}

// The job looks again after an hour, whatever a storage or the database answers.
func TestTheLookAtLeftStoragesIsNotRepeatedAtOnce(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *roles){
		"a folder that cannot be read": func(t *testing.T, r *roles) {
			folder := filepath.Join(r.disk("A").Dir, "lost+found")
			if err := os.Mkdir(folder, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
		},
		"a list that cannot be read": func(t *testing.T, r *roles) {
			if _, err := r.pool.Exec(t.Context(), `update instance_settings set settings=settings || '{"replay_left_storages":"x"}'`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRoles(t)
			r.save("B", false)
			r.start("B")
			change(t, r)
			var runs atomic.Int32
			// A plain error is tried again after 1 s and 2 s.
			ctx, cancel := context.WithTimeout(t.Context(), 3500*time.Millisecond)
			defer cancel()
			if err := scheduler.New(r.pool, nil, scheduler.Job{Name: "storages-used-before", Every: time.Hour, RunOnStart: true, Run: func(ctx context.Context) error {
				runs.Add(1)
				return cleanLeftStorages(ctx, r.pool, r.store, config.ReplayEnv{}, rolesSecret, time.Now())
			}}).Run(ctx); err != nil {
				t.Fatal(err)
			}
			if got := runs.Load(); got != 1 {
				t.Errorf("%d runs", got)
			}
		})
	}
}
