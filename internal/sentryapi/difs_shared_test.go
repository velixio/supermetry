package sentryapi

import (
	"context"
	"io"
	"testing"

	"supermetry/internal/debugfile"
	"supermetry/internal/replay"
)

const secondMappingID = "11111111-1111-1111-1111-111111111111"

func TestDIFProjectJoinsBeforeObjects(t *testing.T) {
	e := newEnv(t, nil)
	e.h.Close()
	token := e.svc(t, e.owner, []string{Scope}, nil)
	sum, a := e.difReq(proguardFile, proguardName)
	_, b := e.difReq(proguardFile, "mapping.txt")
	b["debug_id"] = secondMappingID
	e.upload(t, token, "file", sum, proguardFile)
	send := func(site string, req map[string]any) {
		t.Helper()
		status, resp := e.difs(t, token, site, map[string]map[string]any{sum: req})
		if status != 200 || resp[sum].(map[string]any)["state"] != "created" {
			t.Fatal(status, resp)
		}
	}
	send("10", a)
	send("20", b)
	if len(e.h.difQueue) != 1 {
		t.Fatal("expected one upload")
	}
	e.h.processDIF(t.Context(), <-e.h.difQueue)
	if e.countOf(t, "select count(*) from app_debug_files where site_id=20 and debug_id=$1", proguardID) != 0 {
		t.Error("worker gave project 20 the UUID of project 10")
	}
	got := e.waitDIF(t, token, "20", sum, b)
	if got["state"] != "ok" || got["dif"].(map[string]any)["uuid"] != secondMappingID ||
		e.countOf(t, "select count(*) from app_debug_files") != 2 ||
		e.countOf(t, "select count(*) from app_debug_files where site_id=10 and debug_id=$1", proguardID) != 1 {
		t.Fatal(got)
	}
}

func TestDIFSharedMappingNeedsUUID(t *testing.T) {
	e, token, sum, _, _, _ := newDIFEnv(t)
	_, req := e.difReq(proguardFile, "mapping.txt")
	got := e.waitDIF(t, token, "20", sum, req)
	if got["state"] != "error" || got["detail"] != "invalid debug file: a ProGuard mapping needs a UUID in its name or a debug_id" || got["dif"] != nil || len(got["missingChunks"].([]any)) != 0 {
		t.Errorf("missing UUID: %v", got)
	}
	if e.countOf(t, "select count(*) from app_debug_files where site_id=20") != 0 ||
		e.countOf(t, "select count(*) from app_dif_uploads where site_ids='{10}' and state='ok'") != 1 {
		t.Fatal("invalid request changed the shared upload")
	}
}

type delayedDIFStore struct {
	replay.BlobStore
	raw       string
	beforePut func()
}

func (s delayedDIFStore) PutIfAbsent(ctx context.Context, key string, r io.Reader) (bool, error) {
	if key == s.raw {
		s.beforePut()
	}
	return s.BlobStore.PutIfAbsent(ctx, key, r)
}

func TestDIFLateWorkerKeepsUUIDs(t *testing.T) {
	builds := 0
	e := newEnv(t, func(d *Deps) {
		d.Builders = map[string]CacheBuilder{"proguard": {Version: 1, Build: func(_ context.Context, _ debugfile.Object, _ io.ReaderAt, _ int64, out io.Writer) ([]string, error) {
			builds++
			_, err := io.WriteString(out, "cache")
			return nil, err
		}}}
	})
	e.h.Close()
	token := e.svc(t, e.owner, []string{Scope}, nil)
	sum, req := e.difReq(proguardFile, proguardName)
	e.upload(t, token, "file", sum, proguardFile)
	if status, _ := e.difs(t, token, "10", map[string]map[string]any{sum: req}); status != 200 || len(e.h.difQueue) != 1 {
		t.Fatalf("queue upload: %d", status)
	}
	id := <-e.h.difQueue
	slow := New(e.deps)
	var key string
	// Let the other server finish and accept another UUID after detection
	// but before the slow server publishes its objects.
	slow.deps.Blobs = delayedDIFStore{e.blobs, "difs/" + itoa(e.owner.OrgID) + "/" + sum, func() {
		e.h.processDIF(t.Context(), id)
		req["debug_id"], req["name"] = secondMappingID, "mapping.txt"
		if got := e.waitDIF(t, token, "10", sum, req); got["state"] != "ok" || got["dif"].(map[string]any)["uuid"] != secondMappingID {
			t.Fatal(got)
		}
		if err := e.deps.Pool.QueryRow(t.Context(), "select cache_key from app_debug_files where debug_id=$1", proguardID).Scan(&key); err != nil {
			t.Fatal(err)
		}
	}}
	slow.processDIF(t.Context(), id)
	if e.countOf(t, "select count(distinct debug_id) from app_debug_files where cache_key=$1 and cache_state='ok'", key) != 2 || builds != 1 || !e.hasBlob(t, key) {
		t.Fatalf("late worker replaced accepted mappings, builds=%d", builds)
	}
}
