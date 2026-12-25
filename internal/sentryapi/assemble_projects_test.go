package sentryapi

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	t.Run("a key with a project that is gone", func(t *testing.T) {
		e, token := setup(t)
		send(t, e, token, 200, twenty)
		both := e.svc(t, e.owner, []string{Scope}, []int32{10, 20})
		e.eraseProject(t, 10)
		e.mustExec(t, `update app_artifact_bundles set site_ids='{20}'`)
		send(t, e, both, 200)
		check(t, e, "{20} 20:N")
	})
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

// A bundle that is to be assembled again but finds no place in the queue counts as failed,
// also if the client is gone. The next call assembles it. A new one leaves nothing.
func TestBundleWithoutAPlaceInTheQueue(t *testing.T) {
	b := fixtureBundle(t)
	request := func(project string) map[string]any {
		return map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{project}}
	}
	ctx := context.Background()
	setup := func(t *testing.T) (*env, string) {
		e := newEnv(t, nil)
		token := e.svc(t, e.owner, []string{Scope}, nil)
		e.upload(t, token, "file", sha(b), b)
		if resp := e.waitState(t, token, request("appsite00010")); resp["state"] != "ok" {
			t.Fatalf("first upload = %v", resp)
		}
		e.eraseProject(t, 10)
		return e, token
	}
	const state = `select coalesce(string_agg(state || ' ' || site_ids::text, ', '), '') from app_artifact_bundles`
	read := func(t *testing.T, e *env) (got string) {
		t.Helper()
		if err := e.deps.Pool.QueryRow(ctx, state).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Run("full queue", func(t *testing.T) {
		e, token := setup(t)
		e.h.Close() // nothing takes from the queue
		for range assembleQueue {
			e.h.queue <- 0
		}
		send := func(want int) {
			t.Helper()
			if s, resp := e.json(t, "POST", assemblePath, token, request("appsite00020")); s != want || (want == 200 && resp["state"] != "created") {
				t.Fatalf("assemble = %d %v, want %d", s, resp, want)
			}
		}
		for range 2 {
			send(503)
			if got := read(t, e); got != "error {20}" {
				t.Fatalf("bundle = %q", got)
			}
		}
		<-e.h.queue
		send(200)
		if got := read(t, e); got != "created {20}" {
			t.Errorf("bundle = %q", got)
		}
	})
	t.Run("the client is gone", func(t *testing.T) {
		e, _ := setup(t)
		gone, cancel := context.WithCancel(ctx)
		cancel()
		var id int64
		if err := e.deps.Pool.QueryRow(ctx, `update app_artifact_bundles set state='created', site_ids='{20}' returning id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		e.h.dropQueued(gone, id, true)
		if got := read(t, e); got != "error {20}" {
			t.Errorf("a bundle that was there before = %q", got)
		}
		e.h.dropQueued(gone, id, false)
		if got := read(t, e); got != "" {
			t.Errorf("a new bundle = %q", got)
		}
	})
	t.Run("a chunk is missing", func(t *testing.T) {
		e, token := setup(t)
		if _, err := e.blobs.Delete(ctx, chunkKey(sha(b))); err != nil {
			t.Fatal(err)
		}
		before := e.bundleFiles(t)
		if s, resp := e.json(t, "POST", assemblePath, token, request("appsite00020")); s != 200 || resp["state"] != "not_found" {
			t.Fatalf("assemble = %d %v", s, resp)
		}
		if got := e.bundleFiles(t); got != before {
			t.Errorf("the bundle changed from %q to %q", before, got)
		}
		e.upload(t, token, "file", sha(b), b)
		if resp := e.waitState(t, token, request("appsite00020")); resp["state"] != "ok" {
			t.Fatalf("upload = %v", resp)
		}
		e.checkBundleBlobs(t)
	})
}

// A bundle that failed answers with its error for a minute; then an upload assembles it
// again, for the projects that it has and the new ones.
func TestFailedBundleIsUploadedAgain(t *testing.T) {
	b := fixtureBundle(t)
	e := newEnv(t, nil)
	all := e.svc(t, e.owner, []string{Scope}, nil)
	ten, twenty := e.svc(t, e.owner, []string{Scope}, []int32{10}), e.svc(t, e.owner, []string{Scope}, []int32{20})
	request := map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}}
	e.upload(t, all, "file", sha(b), b)
	fail := func(sites, ago string) {
		e.mustExec(t, `delete from app_artifact_bundles`)
		e.mustExec(t, `insert into app_artifact_bundles(org_id,site_ids,checksum,chunks,state,detail,created_at) values ($1,$2::text::int[],$3,array[$3],'error','no space',now()-$4::text::interval)`, e.owner.OrgID, sites, sha(b), ago)
	}
	fail("{10,20}", "10 seconds")
	if s, resp := e.json(t, "POST", assemblePath, ten, request); s != 200 || resp["state"] != "error" || resp["detail"] != "no space" {
		t.Fatalf("a call right after the failure = %d %v", s, resp)
	}
	fail("{10}", "2 minutes")
	if s, _ := e.json(t, "POST", assemblePath, twenty, request); s != 404 {
		t.Fatalf("a key for another project = %d, want 404", s)
	}
	for _, c := range []struct{ before, token, after string }{{"{10,20}", ten, "{10,20} "}, {"{10}", all, "{} "}, {"{}", ten, "{} "}} {
		fail(c.before, "2 minutes")
		if resp := e.waitState(t, c.token, request); resp["state"] != "ok" {
			t.Fatalf("upload for %s = %v", c.before, resp)
		}
		if got := e.bundleFiles(t); !strings.HasPrefix(got, c.after) || len(strings.Fields(got)) < 2 {
			t.Errorf("files = %q, want them for %s", got, c.after)
		}
	}
	// A failure starts the minute again.
	var id int64
	if err := e.deps.Pool.QueryRow(context.Background(), `update app_artifact_bundles set state='assembling', created_at=now()-interval '1 hour' returning id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	e.h.fail(context.Background(), id, "again")
	if s, resp := e.json(t, "POST", assemblePath, all, request); s != 200 || resp["state"] != "error" {
		t.Errorf("a call after a late failure = %d %v", s, resp)
	}
	// Two clients at the same moment: one assembly, and both projects get the files once.
	project := func(name string) map[string]any {
		return map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{name}}
	}
	for range 10 {
		fail("{10}", "2 minutes")
		start := make(chan struct{})
		var clients sync.WaitGroup
		for _, name := range []string{"appsite00010", "appsite00020"} {
			clients.Go(func() {
				<-start
				if s, resp := e.json(t, "POST", assemblePath, all, project(name)); s != 200 || resp["state"] == "error" || resp["state"] == "not_found" {
					t.Errorf("one of two clients = %d %v", s, resp)
				}
			})
		}
		close(start)
		clients.Wait()
		if resp := e.waitState(t, all, project("appsite00020")); resp["state"] != "ok" {
			t.Fatalf("upload = %v", resp)
		}
		got := strings.Fields(e.bundleFiles(t))
		if len(got) != 3 || got[0] != "{10,20}" {
			t.Fatalf("files = %v", got)
		}
		for _, files := range got[1:] {
			_, files, _ = strings.Cut(files, ":")
			if n, different, _ := strings.Cut(files, "/"); n != different || n == "0" {
				t.Errorf("files = %v", got)
			}
		}
	}
	// A project that was erased meanwhile gets no files, and they do not go to all projects.
	fail("{10,20}", "2 minutes")
	e.eraseProject(t, 10)
	if resp := e.waitState(t, all, project("appsite00020")); resp["state"] != "ok" {
		t.Fatalf("upload = %v", resp)
	}
	if got := strings.Fields(e.bundleFiles(t)); len(got) != 2 || !strings.HasPrefix(got[1], "20:") {
		t.Errorf("files = %v, want them for the living project", got)
	}
	e.mustExec(t, `update sites set deleted_at=now(), erasure_started_at=now() where id=20`)
	e.mustExec(t, `delete from app_artifact_files`)
	if err := e.deps.Pool.QueryRow(context.Background(), `update app_artifact_bundles set state='assembling' returning id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := e.h.saveBundle(context.Background(), id, e.owner.OrgID, 1, "", "", []storedFile{{key: "k"}}); err != nil {
		t.Fatal(err)
	}
	if n := e.countOf(t, `select count(*) from app_artifact_files`); n != 0 {
		t.Errorf("%d files without a living project", n)
	}
}

// The erase of the only project of a bundle starts while another one is added: the copy can
// miss files, so the bundle counts as unused.
func TestBundleIsErasedWhileAProjectIsAdded(t *testing.T) {
	b := fixtureBundle(t)
	for name, added := range map[string][]int32{"a project": {20}, "all projects": nil} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			ctx := context.Background()
			token := e.svc(t, e.owner, []string{Scope}, nil)
			e.upload(t, token, "file", sha(b), b)
			if resp := e.waitState(t, token, map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": []string{"appsite00010"}}); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			var id int64
			if err := e.deps.Pool.QueryRow(ctx, `select id from app_artifact_bundles`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			e.mustExec(t, `update sites set deleted_at=now(), erasure_started_at=now() where id=10`)
			e.mustExec(t, `delete from app_artifact_files where site_id=10`)
			err := pgx.BeginFunc(ctx, e.deps.Pool, func(tx pgx.Tx) error { return extendBundle(ctx, tx, id, []int32{10}, added) })
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("error = %v, want no rows", err)
			}
		})
	}
}

// A key whose only project is gone gets a clear answer, and nothing is assembled.
func TestBundleForAKeyWithoutALivingProject(t *testing.T) {
	b := fixtureBundle(t)
	e := newEnv(t, nil)
	// The server does not know it: it keeps no deleted projects.
	e.mustExec(t, `insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (40,$1,'appsite00040','Gone','UTC',30)`, e.owner.OrgID)
	token := e.svc(t, e.owner, []string{Scope}, []int32{40})
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=40`)
	e.upload(t, token, "file", sha(b), b)
	if s, _ := e.json(t, "POST", assemblePath, token, map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}}); s != 404 {
		t.Errorf("assemble = %d, want 404", s)
	}
	if n := e.countOf(t, `select count(*) from app_artifact_bundles`); n != 0 {
		t.Errorf("%d bundles", n)
	}
}

// A project that is deleted for good while the server still knows it is not stored with a
// bundle, neither with a new one nor with one that is assembled again.
func TestBundleIsNotStoredForAProjectThatIsGone(t *testing.T) {
	b := fixtureBundle(t)
	request := map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}}
	for name, failed := range map[string]string{"new": "", "failed": "{20}", "failed, of a project that is gone": "{10}"} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			token := e.svc(t, e.owner, []string{Scope}, []int32{10, 20})
			e.upload(t, token, "file", sha(b), b)
			if failed != "" {
				e.mustExec(t, `insert into app_artifact_bundles(org_id,site_ids,checksum,chunks,state,created_at) values ($1,$2::text::int[],$3,array[$3],'error',now()-interval '2 minutes')`, e.owner.OrgID, failed, sha(b))
			}
			e.eraseProject(t, 10)
			if resp := e.waitState(t, token, request); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			if got := strings.Fields(e.bundleFiles(t)); len(got) != 2 || got[0] != "{20}" || !strings.HasPrefix(got[1], "20:") {
				t.Errorf("files = %v, want them for project 20 only", got)
			}
			// Without any project left, the empty list must not stand for all of them.
			e.mustExec(t, `delete from app_artifact_bundles`)
			e.eraseProject(t, 20)
			if s, resp := e.json(t, "POST", assemblePath, token, request); s != 404 {
				t.Errorf("assemble without a living project = %d %v, want 404", s, resp)
			}
			if n := e.countOf(t, `select count(*) from app_artifact_bundles`); n != 0 {
				t.Errorf("%d bundles", n)
			}
		})
	}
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
// was listed, or while its files are deleted. One that failed long ago is uploaded again
// after it was listed.
func TestBundleIsUploadedDuringASweep(t *testing.T) {
	for _, name := range []string{"listed", "deleting", "failed"} {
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
			project, files := "appsite00020", "{20} 20:"
			if name == "failed" {
				project, files = "appsite00010", "{10} 10:"
				e.mustExec(t, `update app_artifact_bundles set state='error', created_at=now()-interval '8 days'`)
			} else {
				e.eraseProject(t, 10)
			}
			var upload sync.WaitGroup
			send := func() {
				if s, resp := e.json(t, "POST", assemblePath, token, request(project)); s != 200 || resp["state"] != "created" {
					t.Errorf("upload during the sweep = %d %v", s, resp)
				}
			}
			blobs := &deleteHook{BlobStore: e.blobs, call: func(prefix string) {
				switch {
				case name != "deleting" && strings.Contains(prefix, other):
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
			want := map[string]int{"listed": 1, "deleting": 2, "failed": 1}[name]
			if err != nil || res.Bundles != want {
				t.Fatalf("sweep = %+v, %v, want %d bundles", res, err, want)
			}
			if resp := e.waitState(t, token, request(project)); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			if got := e.bundleFiles(t); !strings.HasPrefix(got, files) {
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
