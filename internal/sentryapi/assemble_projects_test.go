package sentryapi

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/replay"
)

// putHook calls once before the first file of a bundle is stored.
type putHook struct {
	replay.BlobStore
	once sync.Once
	call func()
}

func (b *putHook) PutIfAbsent(ctx context.Context, key string, r io.Reader) (bool, error) {
	if strings.HasPrefix(key, "bundles/") {
		b.once.Do(func() {
			if b.call != nil {
				b.call()
			}
		})
	}
	return b.BlobStore.PutIfAbsent(ctx, key, r)
}

const assemblePath = "/api/0/organizations/acme/artifactbundle/assemble/"

// bundleFiles is, for each project of the only bundle, the number of its files and of
// the different ones; "all" stands for the organization.
func (e *env) bundleFiles(t *testing.T) string {
	t.Helper()
	var out string
	if err := e.deps.Pool.QueryRow(context.Background(), `select b.site_ids::text || coalesce((select string_agg(' ' || site || ':' || n || '/' || different, '' order by site)
		from (select coalesce(site_id::text, 'all') site, count(*) n, count(distinct (debug_id, release, dist, url, type, blob_key, sourcemap_ref, size)) different
			from app_artifact_files where bundle_id=b.id group by 1) f), '') from app_artifact_bundles b`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBundleOfASecondProject(t *testing.T) {
	b := fixtureBundle(t)
	request := func(projects ...string) map[string]any {
		return map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": projects}
	}
	const ten, twenty = "appsite00010", "appsite00020"
	setup := func(t *testing.T) (*env, string) {
		e := newEnv(t, nil)
		token := e.svc(t, e.owner, []string{Scope}, nil)
		e.upload(t, token, "file", sha(b), b)
		if resp := e.waitState(t, token, request(ten)); resp["state"] != "ok" {
			t.Fatalf("first upload = %v", resp)
		}
		return e, token
	}
	send := func(t *testing.T, e *env, token string, want int, projects ...string) {
		t.Helper()
		if s, resp := e.json(t, "POST", assemblePath, token, request(projects...)); s != want || (want == 200 && resp["state"] != "ok") {
			t.Fatalf("assemble for %v = %d %v, want %d", projects, s, resp, want)
		}
	}
	check := func(t *testing.T, e *env, want string) {
		t.Helper()
		_, files, _ := strings.Cut(strings.Fields(e.bundleFiles(t))[1], ":")
		if n, different, _ := strings.Cut(files, "/"); n != different {
			t.Fatalf("a file is there twice: %q", files)
		}
		if got := strings.ReplaceAll(e.bundleFiles(t), files, "N"); got != want || files == "0/0" {
			t.Fatalf("files = %q, want %q", got, want)
		}
	}

	t.Run("added once", func(t *testing.T) {
		e, token := setup(t)
		check(t, e, "{10} 10:N")
		for range 2 {
			send(t, e, token, 200, twenty)
			check(t, e, "{10,20} 10:N 20:N")
		}
		send(t, e, token, 200, ten)
		send(t, e, token, 200, twenty, ten)
		check(t, e, "{10,20} 10:N 20:N")
	})
	t.Run("the whole organization", func(t *testing.T) {
		e, token := setup(t)
		send(t, e, token, 200, twenty)
		for range 2 {
			send(t, e, token, 200)
			check(t, e, "{} all:N")
		}
		send(t, e, token, 200, twenty)
		check(t, e, "{} all:N")
	})
	t.Run("a key for one of the projects", func(t *testing.T) {
		e, _ := setup(t)
		send(t, e, e.svc(t, e.owner, []string{Scope}, []int32{20}), 404, twenty)
		// Without a project, the key asks for the ones it is limited to.
		send(t, e, e.svc(t, e.owner, []string{Scope}, []int32{10}), 200)
		check(t, e, "{10} 10:N")
		send(t, e, e.svc(t, e.owner, []string{Scope}, []int32{10, 20}), 200)
		check(t, e, "{10,20} 10:N 20:N")
	})
	t.Run("a key for the first project later", func(t *testing.T) {
		e, token := setup(t)
		first := e.svc(t, e.owner, []string{Scope}, []int32{10})
		send(t, e, token, 200, twenty)
		send(t, e, first, 200, ten)
		send(t, e, first, 200)
		check(t, e, "{10,20} 10:N 20:N")
		send(t, e, token, 200)
		send(t, e, first, 200, ten)
		send(t, e, first, 200)
		check(t, e, "{} all:N")
	})
	for name, projects := range map[string][]string{"the first project is erased": {twenty}, "the first project is erased, for all": nil} {
		t.Run(name, func(t *testing.T) {
			e, token := setup(t)
			e.eraseProject(t, 10)
			if resp := e.waitState(t, token, request(projects...)); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			want := "{20} 20:N"
			if projects == nil {
				want = "{} all:N"
			}
			check(t, e, want)
			if res, err := Sweep(context.Background(), e.deps.Pool, e.blobs, time.Now(), ChunkGrace); err != nil || res.Bundles != 0 {
				t.Fatalf("sweep = %+v, %v", res, err)
			}
			e.checkBundleBlobs(t)
		})
	}
	t.Run("saved by another server", func(t *testing.T) {
		e, _ := setup(t)
		ctx := context.Background()
		var id int64
		if err := e.deps.Pool.QueryRow(ctx, `select id from app_artifact_bundles`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		e.h.assembleBundle(ctx, id)
		if err := e.h.saveBundle(ctx, id, e.owner.OrgID, 1, "late", "", []storedFile{{key: "late"}}); err != nil {
			t.Fatal(err)
		}
		e.h.fail(ctx, id, "late")
		check(t, e, "{10} 10:N")
		send(t, e, e.svc(t, e.owner, []string{Scope}, nil), 200, ten)
	})
}

// eraseProject does what the erase of a project does to its bundles before the sweep.
func (e *env) eraseProject(t *testing.T, id int32) {
	t.Helper()
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=$1`, id)
	e.mustExec(t, `delete from app_artifact_files where site_id=$1`, id)
}

func (e *env) checkBundleBlobs(t *testing.T) {
	t.Helper()
	var keys []string
	if err := e.deps.Pool.QueryRow(context.Background(), `select array_agg(blob_key) from app_artifact_files`).Scan(&keys); err != nil || len(keys) == 0 {
		t.Fatalf("files = %v, %v", keys, err)
	}
	for _, key := range keys {
		if !e.hasBlob(t, key) {
			t.Errorf("%s is not stored", key)
		}
	}
}

// deleteHook calls before the files of a bundle are deleted.
type deleteHook struct {
	replay.BlobStore
	call func(prefix string)
}

func (b *deleteHook) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	b.call(prefix)
	return b.BlobStore.DeletePrefix(ctx, prefix)
}

// A bundle of an erased project is uploaded for another one while the sweep runs: after it
// was listed, or while its files are deleted.
func TestBundleIsUploadedDuringASweep(t *testing.T) {
	for _, name := range []string{"listed", "deleting"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			ctx := context.Background()
			token := e.svc(t, e.owner, []string{Scope}, nil)
			b := fixtureBundle(t)
			request := func(project string) map[string]any {
				return map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{project}}
			}
			// The sweep comes to this one first.
			other := strings.Repeat("c", 40)
			e.mustExec(t, `insert into app_artifact_bundles(org_id,site_ids,checksum,state) values ($1,'{10}',$2,'ok')`, e.owner.OrgID, other)
			e.upload(t, token, "file", sha(b), b)
			if resp := e.waitState(t, token, request("appsite00010")); resp["state"] != "ok" {
				t.Fatalf("first upload = %v", resp)
			}
			e.eraseProject(t, 10)
			var upload sync.WaitGroup
			send := func() {
				if s, resp := e.json(t, "POST", assemblePath, token, request("appsite00020")); s != 200 || resp["state"] != "created" {
					t.Errorf("upload during the sweep = %d %v", s, resp)
				}
			}
			blobs := &deleteHook{BlobStore: e.blobs, call: func(prefix string) {
				switch {
				case name == "listed" && strings.Contains(prefix, other):
					send()
				case name == "deleting" && strings.Contains(prefix, sha(b)):
					upload.Go(send)
					for start, waiting := time.Now(), 0; waiting == 0; time.Sleep(5 * time.Millisecond) {
						if err := e.deps.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&waiting); err != nil || time.Since(start) > 30*time.Second {
							t.Errorf("the upload does not wait, %v", err)
							return
						}
					}
				}
			}}
			res, err := Sweep(ctx, e.deps.Pool, blobs, time.Now(), ChunkGrace)
			upload.Wait()
			want := map[string]int{"listed": 1, "deleting": 2}[name]
			if err != nil || res.Bundles != want {
				t.Fatalf("sweep = %+v, %v, want %d bundles", res, err, want)
			}
			if resp := e.waitState(t, token, request("appsite00020")); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			if got := e.bundleFiles(t); !strings.HasPrefix(got, "{20} 20:") {
				t.Errorf("files = %q", got)
			}
			e.checkBundleBlobs(t)
		})
	}
}

func TestBundleGetsAProjectDuringAssembly(t *testing.T) {
	b := fixtureBundle(t)
	blobs := &putHook{}
	e := newEnv(t, func(d *Deps) { blobs.BlobStore, d.Blobs = d.Blobs, blobs })
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.upload(t, token, "file", sha(b), b)
	request := func(project string) map[string]any {
		return map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{project}}
	}
	var status int
	var state any
	blobs.call = func() {
		s, resp := e.json(t, "POST", assemblePath, token, request("appsite00020"))
		status, state = s, resp["state"]
	}
	if resp := e.waitState(t, token, request("appsite00010")); resp["state"] != "ok" {
		t.Fatalf("assembly = %v", resp)
	}
	if status != 200 || state != "assembling" {
		t.Fatalf("call during the assembly = %d %v", status, state)
	}
	if got := strings.Fields(e.bundleFiles(t)); len(got) != 3 || got[0] != "{10,20}" || strings.TrimPrefix(got[1], "10:") != strings.TrimPrefix(got[2], "20:") {
		t.Fatalf("files = %v", got)
	}
}
