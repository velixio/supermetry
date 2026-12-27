package sentryapi

import (
	"context"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/debugfile"
	"supermetry/internal/replay"
)

func TestSweepKeepsChunksOfDebugFileUploads(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	held, orphan := []byte("held by a debug file upload"), []byte("held by nothing")
	for _, c := range [][]byte{held, orphan} {
		if e.upload(t, token, "file", sha(c), c) != 200 {
			t.Fatal("upload")
		}
	}
	if _, err := pool.Exec(ctx, `insert into app_dif_uploads(org_id, checksum, chunks, state) values ($1, $2, $3, 'created')`,
		e.owner.OrgID, strings.Repeat("e", 40), []string{sha(held)}); err != nil {
		t.Fatal(err)
	}
	res, err := Sweep(ctx, pool, e.blobs, time.Now().Add(ChunkGrace+time.Hour), ChunkGrace)
	if err != nil || res.Chunks != 1 {
		t.Fatalf("sweep = %+v, %v", res, err)
	}
	if !e.hasBlob(t, chunkKey(sha(held))) || e.hasBlob(t, chunkKey(sha(orphan))) {
		t.Fatal("the debug file's chunk must survive and the orphan go")
	}
}

func TestSweepDebugFilesAfterOrgErasure(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.Builders = map[string]CacheBuilder{"proguard": {Version: 1, Build: func(_ context.Context, _ debugfile.Object, _ io.ReaderAt, _ int64, out io.Writer) ([]string, error) {
			_, err := out.Write([]byte("cache"))
			return nil, err
		}}}
	})
	token := e.svc(t, e.owner, []string{Scope}, nil)
	ctx := context.Background()
	pool := e.h.deps.Pool
	sum, req := e.difReq(proguardFile, proguardName)
	e.difs(t, token, "appsite00010", map[string]map[string]any{sum: req})
	e.upload(t, token, "file", sum, proguardFile)
	if got := e.waitDIF(t, token, "appsite00010", sum, req); got["state"] != "ok" {
		t.Fatal(got)
	}
	var key string
	if err := pool.QueryRow(ctx, `select cache_key from app_debug_files limit 1`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	raw := "difs/" + strconv.FormatInt(e.owner.OrgID, 10) + "/" + sum
	if !e.hasBlob(t, key) || !e.hasBlob(t, raw) {
		t.Fatal("expected raw and cache blobs")
	}
	if _, err := pool.Exec(ctx, `update orgs set deleted_at=now(), erased_at=now() where id=$1`, e.owner.OrgID); err != nil {
		t.Fatal(err)
	}
	if res, err := Sweep(ctx, pool, e.blobs, time.Now(), ChunkGrace); err != nil || res.DIFs != 1 {
		t.Fatalf("sweep = %+v, %v", res, err)
	}
	if e.hasBlob(t, key) || e.hasBlob(t, raw) {
		t.Fatal("blobs survived the erasure sweep")
	}
	var n int
	_ = pool.QueryRow(ctx, `select (select count(*) from app_debug_files) + (select count(*) from app_dif_uploads)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

// Two uploads with the same debug id and different content keep separate
// caches: neither can replace or delete the other's.
func TestDifsSameDebugIDDifferentContentKeepsSeparateCaches(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.Builders = map[string]CacheBuilder{"proguard": {Version: 1, Build: func(_ context.Context, _ debugfile.Object, raw io.ReaderAt, size int64, out io.Writer) ([]string, error) {
			b := make([]byte, size)
			_, _ = raw.ReadAt(b, 0)
			_, err := out.Write(b)
			return nil, err
		}}}
	})
	token := e.svc(t, e.owner, []string{Scope}, nil)
	ctx := context.Background()
	v1 := proguardFile
	v2 := append(append([]byte{}, proguardFile...), []byte("    void fixed() -> b\n")...)
	for _, c := range []struct {
		project string
		data    []byte
	}{{"appsite00010", v1}, {"appsite00010", v2}, {"appsite00020", v2}} {
		sum, req := e.difReq(c.data, proguardName)
		e.difs(t, token, c.project, map[string]map[string]any{sum: req})
		e.upload(t, token, "file", sum, c.data)
		if got := e.waitDIF(t, token, c.project, sum, req); got["state"] != "ok" {
			t.Fatal(got)
		}
	}
	rows, err := e.h.deps.Pool.Query(ctx, `select site_id, cache_key from app_debug_files order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	keys := map[string]bool{}
	for rows.Next() {
		var site int32
		var key string
		if err := rows.Scan(&site, &key); err != nil {
			t.Fatal(err)
		}
		keys[key] = true
		if !e.hasBlob(t, key) {
			t.Fatalf("blob %s missing", key)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("want one cache per distinct content, got %v", keys)
	}
}

// newDIFEnv has a finished upload of a debug file for project 10, with a cache.
func newDIFEnv(t *testing.T) (e *env, token, sum string, req map[string]any, raw, cache string) {
	t.Helper()
	e = newEnv(t, func(d *Deps) {
		d.Builders = map[string]CacheBuilder{"proguard": {Version: 1, Build: func(_ context.Context, _ debugfile.Object, _ io.ReaderAt, _ int64, out io.Writer) ([]string, error) {
			_, err := out.Write([]byte("cache"))
			return nil, err
		}}}
	})
	token = e.svc(t, e.owner, []string{Scope}, nil)
	sum, req = e.difReq(proguardFile, proguardName)
	e.sendDIF(t, token, "appsite00010", sum, req)
	if err := e.deps.Pool.QueryRow(context.Background(), `select cache_key from app_debug_files limit 1`).Scan(&cache); err != nil {
		t.Fatal(err)
	}
	raw = "difs/" + strconv.FormatInt(e.owner.OrgID, 10) + "/" + sum
	if !e.hasBlob(t, raw) || !e.hasBlob(t, cache) {
		t.Fatal("expected raw and cache blobs")
	}
	return e, token, sum, req, raw, cache
}

func (e *env) sendDIF(t *testing.T, token, project, sum string, req map[string]any) {
	t.Helper()
	e.difs(t, token, project, map[string]map[string]any{sum: req})
	e.upload(t, token, "file", sum, proguardFile)
	if got := e.waitDIF(t, token, project, sum, req); got["state"] != "ok" || got["dif"] == nil {
		t.Fatal(got)
	}
}

// The caches of an erased project go with the upload, though the rows that name them are
// gone before.
func TestEraseRemovesDebugFileCaches(t *testing.T) {
	e, _, _, _, raw, cache := newDIFEnv(t)
	ctx := context.Background()
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=10`)
	if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
		t.Fatal(err)
	}
	if err := SweepErased(ctx, e.deps.Pool, e.blobs); err != nil {
		t.Fatal(err)
	}
	if e.hasBlob(t, raw) || e.hasBlob(t, cache) {
		t.Fatal("files of the erased project are left")
	}
}

// A cache without an upload, as earlier releases left it, goes with the daily sweep. Those
// of living uploads stay, and so do files that are not old.
func TestSweepRemovesCachesWithoutAnUpload(t *testing.T) {
	e, _, _, _, raw, cache := newDIFEnv(t)
	ctx := context.Background()
	lost := "difcache/" + strconv.FormatInt(e.owner.OrgID, 10) + "/" + strings.Repeat("d", 40) + "/id/proguard-v1"
	other := "difcache/999/" + strings.Split(cache, "/")[2] + "/id/proguard-v1" // the checksum of the living one
	odd := "difcache/some/other/file"
	for _, key := range []string{lost, other, odd} {
		if _, err := e.blobs.PutIfAbsent(ctx, key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		at   time.Duration
		left bool
	}{{ChunkGrace - time.Hour, true}, {ChunkGrace + time.Hour, false}} {
		if _, err := Sweep(ctx, e.deps.Pool, e.blobs, time.Now().Add(step.at), ChunkGrace); err != nil {
			t.Fatal(err)
		}
		if e.hasBlob(t, lost) != step.left || e.hasBlob(t, other) != step.left || !e.hasBlob(t, raw) || !e.hasBlob(t, cache) || !e.hasBlob(t, odd) {
			t.Fatalf("after %s: lost %t, other %t (want %t), living %t %t, odd %t", step.at, e.hasBlob(t, lost), e.hasBlob(t, other), step.left, e.hasBlob(t, raw), e.hasBlob(t, cache), e.hasBlob(t, odd))
		}
	}
}

// pausingStore calls before each delete.
type pausingStore struct {
	replay.BlobStore
	before func()
}

func (s pausingStore) Delete(ctx context.Context, key string) (int64, error) {
	s.before()
	return s.BlobStore.Delete(ctx, key)
}

// A living project that sends the file of an erased one gets it, whenever the sweep runs.
func TestSweepWhileAnotherProjectSendsTheFile(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"before", "during", "after the rows are gone"} {
		t.Run(name, func(t *testing.T) {
			e, token, sum, req, raw, cache := newDIFEnv(t)
			if name == "before" { // the project joins while the other one lives
				e.sendDIF(t, token, "appsite00020", sum, req)
			}
			e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=10`)
			if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var once sync.Once
			store := pausingStore{e.blobs, func() {
				once.Do(func() {
					if name != "during" {
						close(done)
						return
					}
					go func() {
						defer close(done)
						e.sendDIF(t, token, "appsite00020", sum, req)
					}()
					time.Sleep(200 * time.Millisecond) // it waits, or it is too early
				})
			}}
			if name == "after the rows are gone" {
				e.sendDIF(t, token, "appsite00020", sum, req)
			}
			if err := SweepErased(ctx, e.deps.Pool, store); err != nil {
				t.Fatal(err)
			}
			if name == "during" {
				<-done
			}
			if err := SweepErased(ctx, e.deps.Pool, e.blobs); err != nil {
				t.Fatal(err)
			}
			var files string
			if err := e.deps.Pool.QueryRow(ctx, `select string_agg(concat_ws(' ', u.site_ids, f.site_id, f.cache_key), ',') from app_dif_uploads u left join app_debug_files f on f.upload_id=u.id`).Scan(&files); err != nil || files != "{20} 20 "+cache {
				t.Errorf("upload = %q, %v", files, err)
			}
			if !e.hasBlob(t, raw) || !e.hasBlob(t, cache) {
				t.Errorf("files of the living project are gone: raw %t, cache %t", e.hasBlob(t, raw), e.hasBlob(t, cache))
			}
		})
	}
}

// A project that joins an upload gets the rows of a living project: those of one that is
// being erased can be incomplete.
func TestDebugFileRowsComeFromALivingProject(t *testing.T) {
	e, token, sum, req, _, _ := newDIFEnv(t)
	const copyRow = `insert into app_debug_files(upload_id,org_id,site_id,debug_id,kind) select upload_id,org_id,$1,gen_random_uuid()::text,kind from app_debug_files where site_id=10 limit 1`
	e.mustExec(t, copyRow, 10)
	e.mustExec(t, `insert into sites(id,org_id,public_id,name,timezone,retention_class,deleted_at,erasure_started_at) overriding system value values (5,$1,'appsite00005','Going','UTC',30,now(),now())`, e.owner.OrgID)
	e.mustExec(t, `update app_dif_uploads set site_ids='{5,10}'`)
	e.mustExec(t, copyRow, 5)
	e.mustExec(t, `update app_debug_files set kind='macho'`) // only these files have several parts
	if got := e.waitDIF(t, token, "appsite00020", sum, req); got["state"] != "ok" {
		t.Fatal(got)
	}
	if n := e.countOf(t, `select count(*) from app_debug_files where site_id=20`); n != 2 {
		t.Errorf("%d rows, want the 2 of the living project", n)
	}
}

// Someone sends a file that only an erased project has used, and a storage that was left still
// has it. That storage is away, or waits for an administrator: the request does not depend on it.
func TestAFileOfAnErasedProjectIsSentAgain(t *testing.T) {
	for _, unconfirmed := range []bool{false, true} {
		e, token, sum, req, raw, _ := newDIFEnv(t)
		ctx := context.Background()
		dir := t.TempDir() + "/old"
		old, err := replay.NewDiskStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		for key, text := range map[string]string{raw: "old", "storage-move/left": "", "supermetry-installation.txt": "own-id"} {
			if _, err := old.PutIfAbsent(ctx, key, strings.NewReader(text)); err != nil {
				t.Fatal(err)
			}
		}
		secret := make([]byte, 32)
		sealed, err := replay.SealStoredStorage(secret, replay.StoredStorage{Backend: "disk", Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		e.mustExec(t, `update instance_settings set settings=settings || jsonb_build_object('replay_storage_owner', '{"id":"own-id"}'::jsonb, 'replay_left_storages',
			jsonb_build_array(jsonb_build_object('id','left','marker','left','reason','stopped','left_at',now(),'storage',$1::jsonb,'unconfirmed',$2::bool)))`, string(sealed), unconfirmed)
		if err := os.Rename(dir, dir+"-away"); err != nil {
			t.Fatal(err)
		}
		e.eraseProject(t, 10)
		e.sendDIF(t, token, "appsite00020", sum, req)
		if !e.hasBlob(t, raw) {
			t.Error("the new upload has no file")
		}
		if err := os.Rename(dir+"-away", dir); err != nil {
			t.Fatal(err)
		}
		running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: t.TempDir()})
		blobs := replay.Erasing(e.blobs, replay.NewLeftStorages(e.deps.Pool, secret, running, e.blobs, func(storage replay.StorageSettings) (replay.BlobStore, error) {
			return replay.NewDiskStore(storage.Dir.V)
		}))
		// The file has the same content as the one of the living project: it goes with that.
		if err := SweepErased(ctx, e.deps.Pool, blobs); err != nil {
			t.Errorf("unconfirmed %v: %v", unconfirmed, err)
		}
		if files, err := old.List(ctx, "difs/"); err != nil || len(files) != 1 {
			t.Errorf("unconfirmed %v: the old storage has %v, %v", unconfirmed, files, err)
		}
		if !e.hasBlob(t, raw) {
			t.Error("the file of the living project is gone")
		}
		e.eraseProject(t, 20)
		if err := SweepErased(ctx, e.deps.Pool, blobs); unconfirmed != (err != nil) {
			t.Errorf("unconfirmed %v: %v", unconfirmed, err)
		}
		if files, err := old.List(ctx, "difs/"); err != nil || (len(files) != 0) != unconfirmed {
			t.Errorf("unconfirmed %v: the old storage has %v, %v", unconfirmed, files, err)
		}
		if e.hasBlob(t, raw) {
			t.Error("the storage in use still has the file")
		}
	}
}

// Before a move has begun, nothing can be noted for its old storage.
func TestAFileOfAnErasedProjectWaitsForTheMove(t *testing.T) {
	e, token, sum, req, _, _ := newDIFEnv(t)
	e.eraseProject(t, 10)
	e.h.deps.Blobs = replay.NewMovingStore(e.deps.Pool, &replay.MoveRequest{}, e.blobs, func() (replay.BlobStore, error) { return replay.NewDiskStore(t.TempDir()) })
	status, body := e.difs(t, token, "appsite00020", map[string]map[string]any{sum: req})
	detail, _ := body["detail"].(string)
	if status != http.StatusServiceUnavailable || body["code"] != "old_storage_unreachable" || !strings.Contains(detail, "older storage") {
		t.Errorf("status %d, body %v", status, body)
	}
	if n := e.countOf(t, `select count(*) from app_dif_uploads`); n != 1 {
		t.Errorf("%d uploads, want the one with the names of the files", n)
	}
	e.h.deps.Blobs = e.blobs
	e.sendDIF(t, token, "appsite00020", sum, req)
}
