package sentryapi

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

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
		files := strings.TrimPrefix(strings.Fields(e.bundleFiles(t))[1], "10:")
		files = strings.TrimPrefix(files, "all:")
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
