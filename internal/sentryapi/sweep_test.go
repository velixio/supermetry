package sentryapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"supermetry/internal/replay"
	"supermetry/internal/retention"
)

func (e *env) hasBlob(t *testing.T, key string) bool {
	t.Helper()
	rc, err := e.blobs.Open(context.Background(), key)
	if err == nil {
		_ = rc.Close()
		return true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return false
}

func TestSweepChunks(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	real := time.Now()
	later := real.Add(ChunkGrace + time.Hour)

	orphan, inflight, pending := []byte("orphan chunk"), []byte("in flight chunk"), []byte("pending chunk")
	for _, c := range [][]byte{orphan, inflight, pending} {
		if e.upload(t, token, "file", sha(c), c) != 200 {
			t.Fatal("upload")
		}
	}
	// A bundle row that has not been assembled yet still owns its chunks.
	if _, err := pool.Exec(ctx, `insert into app_artifact_bundles(org_id, checksum, chunks, state) values ($1, $2, $3, 'created')`,
		e.owner.OrgID, strings.Repeat("c", 40), []string{sha(pending)}); err != nil {
		t.Fatal(err)
	}

	// Inside the grace period nothing goes, referenced or not: an upload stores
	// its chunks before the assemble call that references them.
	res, err := Sweep(ctx, pool, e.blobs, real, ChunkGrace)
	if err != nil || res.Chunks != 0 {
		t.Fatalf("in-flight sweep = %+v, %v", res, err)
	}
	for _, c := range [][]byte{orphan, inflight, pending} {
		if !e.hasBlob(t, chunkKey(sha(c))) {
			t.Fatalf("chunk %s swept during grace", sha(c))
		}
	}

	// A late assemble for the in-flight chunk lands before the sweep: it is kept.
	if _, err := pool.Exec(ctx, `insert into app_artifact_bundles(org_id, checksum, chunks, state) values ($1, $2, $3, 'assembling')`,
		e.owner.OrgID, strings.Repeat("d", 40), []string{sha(inflight)}); err != nil {
		t.Fatal(err)
	}
	res, err = Sweep(ctx, pool, e.blobs, later, ChunkGrace)
	if err != nil {
		t.Fatal(err)
	}
	if res.Chunks != 1 || res.ChunkBytes != int64(len(orphan)) {
		t.Fatalf("sweep = %+v, want only the orphan", res)
	}
	if e.hasBlob(t, chunkKey(sha(orphan))) {
		t.Fatal("orphan chunk survived")
	}
	if !e.hasBlob(t, chunkKey(sha(inflight))) || !e.hasBlob(t, chunkKey(sha(pending))) {
		t.Fatal("referenced chunk was swept")
	}
	// Idempotent.
	if res, err = Sweep(ctx, pool, e.blobs, later, ChunkGrace); err != nil || res.Chunks != 0 {
		t.Fatalf("second sweep = %+v, %v", res, err)
	}
}

func TestSweepAfterSiteErasure(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	bundle := fixtureBundle(t)
	siteBundle := map[string]any{"checksum": sha(bundle), "chunks": []string{sha(bundle)}, "projects": []string{"appsite00010"}, "version": "1"}
	e.upload(t, token, "file", sha(bundle), bundle)
	if resp := e.waitState(t, token, siteBundle); resp["state"] != "ok" {
		t.Fatalf("resp = %v", resp)
	}
	// A second bundle for every project of the organization.
	b2 := append(append([]byte{}, bundle...), 0)
	e.upload(t, token, "file", sha(b2), b2)
	if resp := e.waitState(t, token, map[string]any{"checksum": sha(b2), "chunks": []string{sha(b2)}, "version": "2"}); resp["state"] != "error" && resp["state"] != "ok" {
		t.Fatalf("resp = %v", resp)
	}
	var files int
	pool.QueryRow(ctx, `select count(*) from app_artifact_files where site_id=10`).Scan(&files)
	if files == 0 {
		t.Fatal("expected index rows for site 10")
	}
	list, _ := e.blobs.List(ctx, "bundles/")
	if len(list) == 0 {
		t.Fatal("expected bundle blobs")
	}

	// Site 10 is erased the way the site-erasure job does it.
	if _, err := pool.Exec(ctx, `update sites set deleted_at=now(), erased_at=now() where id=10`); err != nil {
		t.Fatal(err)
	}
	if err := retention.Erase(ctx, pool, 10, 100, 0); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `select count(*) from app_artifact_files where site_id=10`).Scan(&files)
	if files != 0 {
		t.Fatalf("%d index rows left for the erased site", files)
	}

	res, err := Sweep(ctx, pool, e.blobs, time.Now().Add(ChunkGrace+time.Hour), ChunkGrace)
	if err != nil {
		t.Fatal(err)
	}
	if res.Bundles != 1 {
		t.Fatalf("sweep = %+v, want the erased site's bundle removed", res)
	}
	var rows, orgWide int
	pool.QueryRow(ctx, `select count(*) from app_artifact_bundles where checksum=$1`, sha(bundle)).Scan(&rows)
	pool.QueryRow(ctx, `select count(*) from app_artifact_bundles where checksum=$1`, sha(b2)).Scan(&orgWide)
	if rows != 0 || orgWide != 1 {
		t.Fatalf("bundle rows: site=%d org-wide=%d", rows, orgWide)
	}
	prefix := "bundles/" + strconv.FormatInt(e.owner.OrgID, 10) + "/" + sha(bundle) + "/"
	if left, _ := e.blobs.List(ctx, prefix); len(left) != 0 {
		t.Fatalf("blobs left: %v", left)
	}
	if e.hasBlob(t, chunkKey(sha(bundle))) {
		t.Fatal("chunk of the erased bundle survived the sweep")
	}
	if !e.hasBlob(t, chunkKey(sha(b2))) {
		t.Fatal("chunk of a live bundle was swept")
	}
}

func TestSweepAfterOrgErasure(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	b := fixtureBundle(t)
	e.upload(t, token, "file", sha(b), b)
	if resp := e.waitState(t, token, map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}}); resp["state"] != "ok" {
		t.Fatalf("resp = %v", resp)
	}
	if _, err := pool.Exec(ctx, `update orgs set deleted_at=now(), erased_at=now() where id=$1`, e.owner.OrgID); err != nil {
		t.Fatal(err)
	}
	if res, err := Sweep(ctx, pool, e.blobs, time.Now(), ChunkGrace); err != nil || res.Bundles != 1 {
		t.Fatalf("sweep = %+v, %v", res, err)
	}
	var n int
	pool.QueryRow(ctx, `select count(*) from app_artifact_files`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d index rows left", n)
	}
}

func TestSweepRemoteSymbolsEvictsLeastRecentlyUsed(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	put := func(id string, size int64, usedAgo time.Duration) {
		t.Helper()
		key := "remote-symbols/electron/" + id
		if _, err := e.blobs.PutIfAbsent(ctx, key, strings.NewReader(strings.Repeat("x", int(size)))); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into app_remote_symbols(source,debug_file,debug_id,state,cache_key,size,fetched_at,last_used_at) values ('electron','electron',$1,'ok',$2,$3,$4,$4)`,
			id, key, size, now.Add(-usedAgo)); err != nil {
			t.Fatal(err)
		}
	}
	put("old", 400, 72*time.Hour)
	put("mid", 400, 24*time.Hour)
	put("new", 400, time.Hour)
	// A negative row past its time to live goes regardless of the byte cap.
	if _, err := pool.Exec(ctx, `insert into app_remote_symbols(source,debug_file,debug_id,state,fetched_at,last_used_at) values ('electron','electron','gone','missing',$1,$1),('electron','electron','fresh','missing',$2,$2)`,
		now.Add(-8*24*time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// A storage that the server used before can have the files too.
	if _, err := pool.Exec(ctx, `update instance_settings set settings=settings || '{"replay_left_storages":[{"id":"left","marker":"left","storage":{"backend":"disk","dir":"/left"}}]}'`); err != nil {
		t.Fatal(err)
	}
	n, err := SweepRemoteSymbols(ctx, pool, e.blobs, now, 1000)
	if err != nil || n != 1 {
		t.Fatalf("evicted %d, %v; want 1 (1200 bytes over a 1000 cap drops the oldest)", n, err)
	}
	if e.hasBlob(t, "remote-symbols/electron/old") || !e.hasBlob(t, "remote-symbols/electron/mid") || !e.hasBlob(t, "remote-symbols/electron/new") {
		t.Fatal("wrong blobs evicted")
	}
	var ids []string
	rows, err := pool.Query(ctx, `select debug_id from app_remote_symbols order by debug_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if strings.Join(ids, ",") != "fresh,mid,new" {
		t.Fatalf("rows left = %v", ids)
	}
	if n, err := SweepRemoteSymbols(ctx, pool, e.blobs, now, 1000); err != nil || n != 0 {
		t.Fatalf("second sweep evicted %d, %v", n, err)
	}
	if n, err := SweepRemoteSymbols(ctx, pool, e.blobs, now, 500); err != nil || n != 1 {
		t.Fatalf("tighter cap evicted %d, %v; want 1 more (mid)", n, err)
	}
	var noted string
	if err := pool.QueryRow(ctx, `select string_agg(storage || ' ' || name, ', ' order by name) from old_storage_deletions`).Scan(&noted); err != nil || noted != "left remote-symbols/electron/mid, left remote-symbols/electron/old" {
		t.Errorf("noted %q, %v", noted, err)
	}
}

// A bundle that failed goes after a week, with the files that were stored before the
// failure. Its chunks go with the next sweep that finds them old enough.
func TestSweepRemovesFailedBundles(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	key := func(sum string) string { return bundlePrefix(e.owner.OrgID, strings.Repeat(sum, 40)) + "file" }
	for sum, row := range map[string][2]string{"a": {"error", "8 days"}, "b": {"error", "6 days"}, "c": {"ok", "80 days"}, "d": {"assembling", "80 days"}} {
		e.mustExec(t, `insert into app_artifact_bundles(org_id,site_ids,checksum,state,created_at) values ($1,'{10}',$2,$3,now()-$4::text::interval)`, e.owner.OrgID, strings.Repeat(sum, 40), row[0], row[1])
		if _, err := e.blobs.PutIfAbsent(ctx, key(sum), strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	e.mustExec(t, `insert into app_dif_uploads(org_id,site_ids,checksum,state,created_at) values ($1,'{10}',$2,'error',now()-interval '80 days')`, e.owner.OrgID, strings.Repeat("a", 40))
	if err := SweepErased(ctx, e.deps.Pool, e.blobs); err != nil {
		t.Fatal(err)
	}
	if n := e.countOf(t, `select count(*) from app_artifact_bundles`); n != 4 {
		t.Fatalf("%d bundles after the sweep of an erase, want all 4", n)
	}
	for run, want := range []int{1, 0} {
		if res, err := Sweep(ctx, e.deps.Pool, e.blobs, time.Now(), ChunkGrace); err != nil || res.Bundles != want || res.DIFs != 0 {
			t.Fatalf("sweep %d = %+v, %v, want %d bundles and no debug files", run, res, err, want)
		}
	}
	if n := e.countOf(t, `select count(*) from app_artifact_bundles where checksum like 'a%'`); n != 0 || e.hasBlob(t, key("a")) {
		t.Errorf("%d rows of the old failure, and its file is stored: %v", n, e.hasBlob(t, key("a")))
	}
	for _, sum := range []string{"b", "c", "d"} {
		if !e.hasBlob(t, key(sum)) {
			t.Errorf("the file of %s is gone", sum)
		}
	}
}

// The files of an erased project go from both storages while they are being moved.
func TestSweepDuringAMove(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	old, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checksum := strings.Repeat("c", 40)
	org := strconv.FormatInt(e.owner.OrgID, 10)
	keys := []string{"bundles/" + org + "/" + checksum + "/a.js.map", "difs/" + org + "/" + checksum, chunkKey(checksum)}
	for _, key := range keys {
		for _, store := range []replay.BlobStore{old, e.blobs} {
			if _, err := store.PutIfAbsent(ctx, key, strings.NewReader("text")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, statement := range []string{
		`insert into app_artifact_bundles(org_id, checksum, chunks, state, site_ids) values ($1, $2, array[$2], 'ok', '{10}')`,
		`insert into app_dif_uploads(org_id, checksum, name, state, site_ids) values ($1, $2, 'app', 'ok', '{10}')`,
	} {
		if _, err := pool.Exec(ctx, statement, e.owner.OrgID, checksum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update sites set deleted_at=now(), erased_at=now() where id=10`); err != nil {
		t.Fatal(err)
	}
	blobs := replay.NewMovingStore(pool, &replay.MoveRequest{}, e.blobs, func() (replay.BlobStore, error) { return old, nil })
	later := time.Now().Add(ChunkGrace + time.Hour)
	if res, err := Sweep(ctx, pool, blobs, later, ChunkGrace); err == nil || res.Bundles != 0 {
		t.Fatalf("sweep before the move = %+v, %v; want an error", res, err)
	}
	for key, text := range map[string]string{"storage-move/marker": "text", "supermetry-installation.txt": "own-id"} {
		if _, err := old.PutIfAbsent(ctx, key, strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update instance_settings set settings=settings || '{"replay_storage_owner": {"id":"own-id"}, "replay_migration": {"id":"marker","started":true}}'`); err != nil {
		t.Fatal(err)
	}
	if res, err := Sweep(ctx, pool, blobs, later, ChunkGrace); err != nil || res.Bundles != 1 || res.DIFs != 1 {
		t.Fatalf("sweep during the move = %+v, %v", res, err)
	}
	for _, folder := range []string{"bundles", "difs"} {
		if left, err := old.List(ctx, folder); err != nil || len(left) != 0 {
			t.Errorf("the old storage has %v, %v", left, err)
		}
	}
}

type refusingStore struct{ replay.BlobStore }

func (refusingStore) Delete(context.Context, string) (int64, error) { return 0, os.ErrPermission }

// The old storage of a move refuses a deletion: chunks and files without an upload go in the new
// one all the same, and the next sweep knows what is left in the old one.
func TestSweepRemembersWhatTheOldStorageRefused(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	old, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{chunkKey(strings.Repeat("a", 40)), chunkKey(strings.Repeat("b", 40)), "difs/1/" + strings.Repeat("c", 40), "difs/1/" + strings.Repeat("d", 40)}
	for _, key := range append(keys, "storage-move/marker") {
		for _, store := range []replay.BlobStore{old, e.blobs} {
			if _, err := store.PutIfAbsent(ctx, key, strings.NewReader("text")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := old.PutIfAbsent(ctx, "supermetry-installation.txt", strings.NewReader("own-id")); err != nil {
		t.Fatal(err)
	}
	e.mustExec(t, `update instance_settings set settings=settings || '{"replay_storage_owner": {"id":"own-id"}, "replay_migration": {"id":"marker","started":true}}'`)
	sweep := func(from replay.BlobStore) (SweepResult, error) {
		blobs := replay.NewMovingStore(e.deps.Pool, &replay.MoveRequest{}, e.blobs, func() (replay.BlobStore, error) { return from, nil })
		return Sweep(ctx, e.deps.Pool, blobs, time.Now().Add(ChunkGrace+time.Hour), ChunkGrace)
	}
	if res, err := sweep(refusingStore{old}); err == nil || res.Chunks != 2 {
		t.Errorf("sweep = %+v, %v; want an error and both chunks", res, err)
	}
	for _, key := range keys {
		if e.hasBlob(t, key) {
			t.Errorf("%s stays in the storage in use", key)
		}
	}
	// An upload needs a chunk again. The server finds it in the old storage.
	e.mustExec(t, `insert into app_dif_uploads(org_id,site_ids,checksum,name,chunks) values ($1,'{20}',$2,'x',$3)`, e.owner.OrgID, strings.Repeat("e", 40), []string{strings.Repeat("a", 40)})
	if res, err := sweep(old); err != nil || res.Chunks != 0 {
		t.Errorf("sweep = %+v, %v", res, err)
	}
	for i, key := range keys {
		file, err := old.Open(ctx, key)
		if err == nil {
			_ = file.Close()
		}
		if there := err == nil; there != (i == 0) {
			t.Errorf("%s in the old storage: %v", key, there)
		}
	}
	if n := e.countOf(t, `select count(*) from old_storage_deletions`); n != 0 {
		t.Errorf("%d notes are left", n)
	}
}

type refusingFile struct {
	replay.BlobStore
	key string
}

func (s refusingFile) Delete(ctx context.Context, key string) (int64, error) {
	if key == s.key {
		return 0, os.ErrPermission
	}
	return s.BlobStore.Delete(ctx, key)
}

func TestSweepGoesOnAfterAChunkThatIsRefused(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	var keys []string
	for _, letter := range "abcdef" {
		keys = append(keys, chunkKey(strings.Repeat(string(letter), 40)))
		if _, err := e.blobs.PutIfAbsent(ctx, keys[len(keys)-1], strings.NewReader("text")); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Sweep(ctx, e.deps.Pool, refusingFile{e.blobs, keys[0]}, time.Now().Add(ChunkGrace+time.Hour), ChunkGrace)
	if err == nil || res.Chunks != 5 {
		t.Errorf("sweep = %+v, %v; want an error and five chunks", res, err)
	}
	for i, key := range keys {
		if e.hasBlob(t, key) != (i == 0) {
			t.Errorf("%s: there %v", key, i != 0)
		}
	}
}

// hookedStore calls before at each deletion.
type hookedStore struct {
	replay.BlobStore
	before func(name string)
}

func (s hookedStore) Delete(ctx context.Context, key string) (int64, error) {
	s.before(key)
	return s.BlobStore.Delete(ctx, key)
}

func (s hookedStore) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	s.before(prefix)
	return s.BlobStore.DeletePrefix(ctx, prefix)
}

// A slow storage takes long for many chunks, and an upload can need one of them meanwhile.
func TestSweepLooksAtTheChunksAgain(t *testing.T) {
	usual := chunkLook
	chunkLook = 0
	t.Cleanup(func() { chunkLook = usual })
	e := newEnv(t, nil)
	ctx := context.Background()
	for _, letter := range "ab" {
		if _, err := e.blobs.PutIfAbsent(ctx, chunkKey(strings.Repeat(string(letter), 40)), strings.NewReader("text")); err != nil {
			t.Fatal(err)
		}
	}
	needed := ""
	blobs := hookedStore{e.blobs, func(name string) {
		if needed != "" {
			return
		}
		needed = strings.Repeat("a", 40)
		if name == chunkKey(needed) {
			needed = strings.Repeat("b", 40)
		}
		e.mustExec(t, `insert into app_dif_uploads(org_id,site_ids,checksum,name,chunks) values ($1,'{20}',$2,'x',$3)`, e.owner.OrgID, strings.Repeat("e", 40), []string{needed})
	}}
	if res, err := Sweep(ctx, e.deps.Pool, blobs, time.Now().Add(ChunkGrace+time.Hour), ChunkGrace); err != nil || res.Chunks != 1 {
		t.Errorf("sweep = %+v, %v; want one chunk", res, err)
	}
	if !e.hasBlob(t, chunkKey(needed)) {
		t.Error("the chunk that is needed is gone")
	}
}

// Files without an upload are deleted in the storage in use while someone sends the same bundle.
func TestABundleIsSentWhileItsOldFilesAreDeleted(t *testing.T) {
	e := newEnv(t, nil)
	b := fixtureBundle(t)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.upload(t, token, "file", sha(b), b)
	done := make(chan struct{})
	blobs := hookedStore{e.blobs, func(string) {
		go func() {
			defer close(done)
			if got := e.waitState(t, token, map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{"appsite00020"}}); got["state"] != "ok" {
				t.Errorf("upload = %v", got)
			}
		}()
		select { // it waits for the end of the deletion
		case <-done:
		case <-time.After(500 * time.Millisecond):
		}
	}}
	if err := deleteWithoutUpload(context.Background(), e.deps.Pool, blobs, fmt.Sprintf("bundles/%d/%s/", e.owner.OrgID, sha(b))); err != nil {
		t.Fatal(err)
	}
	<-done
	e.checkBundleBlobs(t)
	// The upload can come between the look at the uploads and the deletion.
	if err := deleteWithoutUpload(context.Background(), e.deps.Pool, e.blobs, fmt.Sprintf("bundles/%d/%s/", e.owner.OrgID, sha(b))); err != nil {
		t.Fatal(err)
	}
	e.checkBundleBlobs(t)
}
