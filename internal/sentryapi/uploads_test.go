package sentryapi

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/appdebug"
	"supermetry/internal/debugfile"
	"supermetry/internal/sentryingest"
)

func TestRetryFailedDIF(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.OrgCapBytes = int64(len(proguardFile)) })
	token := e.svc(t, e.owner, []string{Scope}, nil)
	sum, req := e.difReq(proguardFile, proguardName)
	e.upload(t, token, "file", sum, proguardFile)
	poll := func() map[string]any { return e.waitDIF(t, token, "10", sum, req) }
	e.mustExec(t, `insert into app_artifact_bundles(org_id,checksum,state,size) values ($1,$2,'ok',1)`, e.owner.OrgID, sum)
	failed := poll()
	if failed["state"] != "error" || poll()["detail"] != failed["detail"] {
		t.Fatal(failed)
	}
	if detail := failed["detail"].(string); !strings.Contains(detail, "Settings > Symbols") || strings.Contains(detail, "delete old releases") {
		t.Fatal(detail)
	}
	e.mustExec(t, `delete from app_artifact_bundles`)
	if _, err := e.deps.Pool.Exec(t.Context(), `update app_dif_uploads set created_at=now()-interval '2 minutes'`); err != nil {
		t.Fatal(err)
	}
	if got := poll(); got["state"] != "ok" || got["detail"] != nil {
		t.Fatal(got)
	}
}

func TestConcurrentDIFRetry(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	sum, req := e.difReq(proguardFile, proguardName)
	body := map[string]map[string]any{sum: req}
	e.h.Close()
	e.mustExec(t, `insert into app_dif_uploads(org_id,site_ids,checksum,state,detail,created_at)
		values ($1,'{10}',$2,'error','no space',now()-interval '2 minutes')`, e.owner.OrgID, sum)
	if status, resp := e.difs(t, token, "10", body); status != 200 || resp[sum].(map[string]any)["state"] != "not_found" {
		t.Fatal(status, resp)
	}
	e.upload(t, token, "file", sum, proguardFile)
	for range difQueueSize {
		e.h.difQueue <- 0
	}
	if status, _ := e.difs(t, token, "10", body); status != 503 {
		t.Fatalf("full queue: %d", status)
	}
	if e.countOf(t, `select count(*) from app_dif_uploads where state='error' and detail='no space'`) != 1 {
		t.Fatal("lost failure")
	}
	for range difQueueSize {
		<-e.h.difQueue
	}
	var wg sync.WaitGroup
	for _, site := range []string{"10", "20"} {
		wg.Go(func() {
			if status, resp := e.difs(t, token, site, body); status != 200 || resp[sum].(map[string]any)["state"] != "created" {
				t.Errorf("%s: %d %v", site, status, resp)
			}
		})
	}
	wg.Wait()
	if len(e.h.difQueue) != 1 || e.countOf(t, `select count(*) from app_dif_uploads where site_ids='{10,20}' and detail is null`) != 1 {
		t.Fatal("expected one queued upload for both projects")
	}
}

func TestRestoreSharedDIF(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	sum, req := e.difReq(proguardFile, proguardName)
	e.upload(t, token, "file", sum, proguardFile)
	upload := func(site string) int64 {
		got := e.waitDIF(t, token, site, sum, req)
		if got["dif"] == nil {
			t.Fatal(got)
		}
		id, err := strconv.ParseInt(got["dif"].(map[string]any)["id"].(string), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := upload("10"), upload("20")
	store := appdebug.NewStore(e.deps.Pool, e.blobs)
	for _, legacy := range []bool{false, true} {
		if err := store.Delete(t.Context(), e.owner.OrgID, 10, a, false); err != nil {
			t.Fatal(err)
		}
		var sites string
		if err := e.deps.Pool.QueryRow(t.Context(), `select site_ids::text from app_dif_uploads`).Scan(&sites); err != nil || sites != "{20}" {
			t.Fatalf("sites %s: %v", sites, err)
		}
		if legacy {
			if _, err := e.deps.Pool.Exec(t.Context(), `update app_dif_uploads set site_ids='{10,20}'`); err != nil {
				t.Fatal(err)
			}
		}
		a = upload("10")
		if upload("20") != b || upload("10") != a {
			t.Fatal("changed a surviving file")
		}
	}
}

func TestRecoverMoreThanOneBatch(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	bundle := fixtureBundle(t)
	for _, data := range [][]byte{bundle, proguardFile} {
		if status := e.upload(t, token, "file", sha(data), data); status != 200 {
			t.Fatalf("upload: %d", status)
		}
	}
	e.h.Close()
	for _, table := range []string{"app_artifact_bundles", "app_dif_uploads"} {
		if _, err := e.deps.Pool.Exec(t.Context(), `insert into `+table+`(org_id,site_ids,checksum,state)
			select $1,'{10}',lpad(i::text,40,'0'),case when i%2=0 then 'created' else 'assembling' end from generate_series(1,70) i`, e.owner.OrgID); err != nil {
			t.Fatal(err)
		}
	}
	e.mustExec(t, `insert into app_artifact_bundles(org_id,site_ids,checksum,chunks,state)
  values ($1,'{10}',$2,array[$2],'assembling')`, e.owner.OrgID, sha(bundle))
	e.mustExec(t, `insert into app_dif_uploads(org_id,site_ids,checksum,chunks,name)
  values ($1,'{10}',$2,array[$2],$3)`, e.owner.OrgID, sha(proguardFile), proguardName)
	h := New(e.deps)
	h.Start(t.Context())
	defer h.Close()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		if err := e.deps.Pool.QueryRow(t.Context(), `select (select count(*) from app_artifact_bundles where state in ('error','ok'))+(select count(*) from app_dif_uploads where state in ('error','ok'))`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 142 {
			if e.countOf(t, `select count(*) from app_artifact_bundles where state='ok' and checksum=$1`, sha(bundle)) != 1 ||
				e.countOf(t, `select count(*) from app_dif_uploads where state='ok' and checksum=$1`, sha(proguardFile)) != 1 {
				t.Fatal("valid uploads at the end of the backlog failed")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("finished %d/142", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestReuseProguardMapping(t *testing.T) {
	var builds atomic.Int32
	e := newEnv(t, func(d *Deps) {
		d.Builders = map[string]CacheBuilder{"proguard": {Version: 1, Build: func(_ context.Context, _ debugfile.Object, _ io.ReaderAt, _ int64, out io.Writer) ([]string, error) {
			builds.Add(1)
			_, err := io.WriteString(out, "cache")
			return nil, err
		}}}
	})
	token := e.svc(t, e.owner, []string{Scope}, nil)
	sum, req := e.difReq(proguardFile, proguardName)
	e.upload(t, token, "file", sum, proguardFile)
	const other = "11111111-1111-1111-1111-111111111111"
	for _, id := range []string{proguardID, other, other, proguardID} {
		delete(req, "debug_id")
		req["name"] = "/proguard/" + id + ".txt"
		if id == other {
			req["name"] = "mapping.txt"
			req["debug_id"] = id
		}
		got := e.waitDIF(t, token, "10", sum, req)
		if got["state"] != "ok" || got["dif"].(map[string]any)["uuid"] != id {
			t.Fatal(got)
		}
	}
	var first int64
	var key string
	if err := e.deps.Pool.QueryRow(t.Context(), `select min(id),min(cache_key) from app_debug_files
		having count(*)=2 and count(distinct cache_key)=1 and bool_and(cache_state='ok')`).Scan(&first, &key); err != nil || builds.Load() != 1 {
		t.Fatalf("cache: %v, builds %d", err, builds.Load())
	}
	artifacts := sentryingest.NewPGArtifactStore(e.deps.Pool)
	for _, uuid := range []string{proguardID, other} {
		if got, found, err := artifacts.CacheFor(t.Context(), 10, "proguard", uuid); err != nil || !found || got != key {
			t.Fatalf("cache for %s: %s %v", uuid, got, err)
		}
	}
	// Another project gets the UUID that it asks for, and no other.
	const third = "22222222-2222-2222-2222-222222222222"
	req["name"], req["debug_id"] = "mapping.txt", third
	if got := e.waitDIF(t, token, "20", sum, req); got["state"] != "ok" || got["dif"].(map[string]any)["uuid"] != third {
		t.Fatal(got)
	}
	for _, uuid := range []string{proguardID, other, third} {
		if _, found, err := artifacts.CacheFor(t.Context(), 20, "proguard", uuid); err != nil || found != (uuid == third) {
			t.Fatalf("other project, %s: %v %v", uuid, found, err)
		}
	}
	if _, err := e.deps.Pool.Exec(t.Context(), `delete from app_debug_files where site_id=20`); err != nil {
		t.Fatal(err)
	}
	store := appdebug.NewStore(e.deps.Pool, e.blobs)
	if err := store.Delete(t.Context(), e.owner.OrgID, 10, first, false); err != nil {
		t.Fatal(err)
	}
	if !e.hasBlob(t, key) {
		t.Fatal("shared cache removed")
	}
	var uploadID int64
	if err := e.deps.Pool.QueryRow(t.Context(), `update app_debug_files set cache_version=0 returning upload_id`).Scan(&uploadID); err != nil {
		t.Fatal(err)
	}
	e.h.processDIF(t.Context(), uploadID)
	if builds.Load() != 2 || e.countOf(t, `select count(*) from app_debug_files where cache_version=1 and cache_state='ok'`) != 1 {
		t.Fatal("remaining mapping did not rebuild")
	}
	files, err := store.List(t.Context(), e.owner.OrgID, 10)
	if err != nil || len(files.Files) != 1 || files.Files[0].DebugID != other {
		t.Fatalf("remaining mapping: %v %v", files, err)
	}
	if err := store.Delete(t.Context(), e.owner.OrgID, 10, files.Files[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if e.hasBlob(t, key) || e.hasBlob(t, "difs/"+itoa(e.owner.OrgID)+"/"+sum) {
		t.Fatal("last mapping left blobs")
	}
}

func TestReuseBundleForRelease(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	b := fixtureBundle(t)
	e.upload(t, token, "file", sha(b), b)
	req := map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{"10"}}
	pairs := [][2]string{{"1.0", ""}, {"1.1", ""}, {"1.1", "c"}, {"1.1", ""}}
	for _, pair := range pairs {
		req["version"], req["dist"] = pair[0], pair[1]
		if got := e.waitState(t, token, req); got["state"] != "ok" {
			t.Fatal(got)
		}
	}
	artifacts := sentryingest.NewPGArtifactStore(e.deps.Pool)
	var key string
	for _, pair := range pairs {
		got, found, err := artifacts.MapByURL(t.Context(), 10, pair[0], pair[1], "~/assets/app.js")
		if err != nil || !found || (key != "" && got != key) {
			t.Fatalf("map for %v: %s %v", pair, got, err)
		}
		key = got
	}
	if n := e.countOf(t, `select count(*) from app_artifact_files where site_id=10 and type='minified_source'`); n != 3 {
		t.Fatalf("got %d scripts, want 3", n)
	}
	req["projects"] = []string{"20"}
	req["version"] = "1.0"
	if got := e.waitState(t, token, req); got["state"] != "ok" {
		t.Fatal(got)
	}
	if _, found, err := artifacts.MapByURL(t.Context(), 20, "1.1", "", "~/assets/app.js"); err != nil || found {
		t.Fatalf("other project's release: %v %v", found, err)
	}
	var size int64
	if err := e.deps.Pool.QueryRow(t.Context(), `select sum(size) from app_artifact_bundles`).Scan(&size); err != nil || size != int64(len(b)) {
		t.Fatalf("usage %d: %v", size, err)
	}
}
