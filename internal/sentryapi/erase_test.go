package sentryapi

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/apprelease"
)

// Uploads that store the same commits again and again while unused ones are removed
// never lose one, and an upload to a release that is deleted meanwhile leaves none.
func TestEraseDuringUploads(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.mustExec(t, `insert into sites(org_id,public_id,name,timezone,retention_class,deleted_at,erased_at) values ($1,'appsite00040','Gone','UTC',30,now(),now())`, e.owner.OrgID)
	stop := make(chan struct{})
	var erase sync.WaitGroup
	erase.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
				t.Errorf("erase: %v", err)
				return
			}
		}
	})
	var uploads sync.WaitGroup
	for n := range 2 {
		uploads.Go(func() {
			for i := range 25 {
				path := relBase + fmt.Sprintf("v%d/", n)
				if s, _ := e.json(t, "POST", relBase, token, map[string]any{"version": fmt.Sprintf("v%d", n)}); s != 201 && s != 208 {
					t.Errorf("create = %d", s)
				}
				commits := []any{commitPayload("aaaa111", "one"), commitPayload(fmt.Sprintf("bbbb%d%02d", n, i), "two")}
				if s, rel := e.json(t, "PUT", path, token, map[string]any{"commits": commits}); s != 200 || rel["commitCount"] != 2.0 {
					t.Errorf("set commits = %d %v", s, rel["commitCount"])
				}
				if s, _ := e.do(t, "DELETE", path, token, nil); s != 204 {
					t.Errorf("delete = %d", s)
				}
			}
		})
	}
	uploads.Wait()
	close(stop)
	erase.Wait()
	if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := e.deps.Pool.QueryRow(ctx, `select (select count(*) from app_commits) + (select count(*) from app_repositories)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d commits and repositories are left, %v", left, err)
	}
}

// A project that is erased between two requests of an upload: the second one stores
// nothing, or the next run removes it.
func TestUploadToAnErasedProject(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	token := e.svc(t, e.owner, []string{Scope}, []int32{10})
	if s, _ := e.json(t, "POST", relBase, token, map[string]any{"version": "1"}); s != 201 {
		t.Fatalf("create = %d", s)
	}
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=10`)
	// This server has not heard of it yet.
	if s, _ := e.json(t, "PUT", relBase+"1/", token, map[string]any{"commits": []any{commitPayload("aaaa111", "one")}}); s != 200 {
		t.Fatalf("set commits = %d", s)
	}
	if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := e.deps.Pool.QueryRow(ctx, `select (select count(*) from app_commits) + (select count(*) from app_repositories) + (select count(*) from app_releases)
		+ (select count(*) from api_keys where site_ids = '{10}')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows are left, %v", left, err)
	}
}

// Deploys of a living project that arrive while the release of an erased one goes: each
// that was accepted is there at the end, and the others found no release.
func TestEraseDuringDeploysOfAnotherProject(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=10`)
	accepted, refused := 0, 0
	for round := 0; round < 25 || (accepted == 0 || refused == 0) && round < 500; round++ {
		version := fmt.Sprintf("r%d", round)
		e.mustExec(t, `insert into app_releases(org_id,version,site_ids) values ($1,$2,'{10}')`, e.owner.OrgID, version)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			time.Sleep(time.Duration(round%25) * 400 * time.Microsecond)
			if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
				t.Errorf("erase: %v", err)
			}
		})
		codes := make([]int, 4)
		for i := range codes {
			wg.Go(func() {
				<-start
				time.Sleep(time.Duration(i) * time.Millisecond)
				codes[i], _ = e.json(t, "POST", relBase+version+"/deploys/", token, map[string]any{"environment": "e", "projects": []string{"appsite00020"}})
			})
		}
		close(start)
		wg.Wait()
		want := 0
		for _, code := range codes {
			switch code {
			case 201:
				want++
			case 404:
				refused++
			default:
				t.Errorf("deploy = %d, want 201 or 404", code)
			}
		}
		accepted += want
		if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
			t.Fatal(err)
		}
		var got int
		if err := e.deps.Pool.QueryRow(ctx, `select count(*) from app_deploys d join app_releases r on r.id=d.release_id where r.version=$1 and d.site_ids='{20}'`, version).Scan(&got); err != nil || got != want {
			t.Fatalf("%d deploys are left of %d, %v", got, want, err)
		}
	}
	if accepted == 0 || refused == 0 {
		t.Errorf("%d accepted and %d refused: the two did not meet", accepted, refused)
	}
	t.Logf("%d accepted, %d refused", accepted, refused)
}

// A deploy of a living project is stored just before the erase takes the release: the
// erase waits for it, and sees it then.
func TestEraseWaitsForADeploy(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=10`)
	e.mustExec(t, `insert into app_releases(org_id,version,site_ids) values ($1,'1.0','{10}')`, e.owner.OrgID)
	tx, err := e.deps.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into app_deploys(release_id,org_id,site_ids,environment) select id,org_id,'{20}','e' from app_releases`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- EraseReleaseData(ctx, e.deps.Pool) }()
	waitForLock(t, tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var got string
	if err := e.deps.Pool.QueryRow(ctx, `select coalesce(string_agg(r.site_ids::text||d.site_ids::text, ','), '') from app_deploys d join app_releases r on r.id=d.release_id`).Scan(&got); err != nil || got != "{20}{20}" {
		t.Fatalf("release and deploy = %q, %v", got, err)
	}
}

// Two erases at the same time change the same deploys, in the batch of a table and with
// their release: they wait for each other. The living project keeps its deploys.
func TestErasesAtTheSameTime(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	deploys := func() int {
		t.Helper()
		return e.countOf(t, `select count(*) from app_deploys d join app_releases r on r.id=d.release_id where `+apprelease.DeployApplies("20"))
	}
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=10`)
	for round := range 10 {
		e.mustExec(t, `delete from app_releases`)
		e.mustExec(t, `insert into app_releases(org_id,version,site_ids) select $1, 'v'||n%20, case n%3 when 0 then '{10}'::int[] when 1 then '{10,20}' else '{20}' end from generate_series(1,60) n`, e.owner.OrgID)
		// The order in the table is not the one of the IDs.
		e.mustExec(t, `insert into app_deploys(id,release_id,org_id,site_ids,environment) overriding system value
			select $1+row_number() over (order by random()), id, org_id, case n%3 when 0 then '{10}'::int[] when 1 then '{20,10}' else '{}' end, 'e' from app_releases, generate_series(1,12) n order by random()`, round*1000)
		before := deploys()
		var erases sync.WaitGroup
		for range 3 {
			erases.Go(func() {
				if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		erases.Wait()
		var left int
		if err := e.deps.Pool.QueryRow(ctx, `select (select count(*) from app_releases where 10=any(site_ids)) + (select count(*) from app_deploys where 10=any(site_ids))`).Scan(&left); err != nil || left != 0 {
			t.Fatalf("round %d: %d rows still name the project, %v", round, left, err)
		}
		if after := deploys(); before == 0 || after != before {
			t.Fatalf("round %d: %d deploys of the living project, before %d", round, after, before)
		}
	}
}

// A bundle can belong to several projects. The erase of one leaves it to the others, with
// their files, and the erase of the last one removes it. One for the whole organization
// stays as it is.
func TestEraseLeavesABundleToItsOtherProjects(t *testing.T) {
	b := fixtureBundle(t)
	ctx := context.Background()
	send := func(t *testing.T, e *env, token string, projects ...string) {
		t.Helper()
		if resp := e.waitState(t, token, map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": projects}); resp["state"] != "ok" {
			t.Fatalf("upload for %v = %v", projects, resp)
		}
	}
	erase := func(t *testing.T, e *env, site int32) {
		t.Helper()
		e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=$1`, site)
		if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
			t.Fatal(err)
		}
		if err := SweepErased(ctx, e.deps.Pool, e.blobs); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(t *testing.T) (*env, string) {
		e := newEnv(t, nil)
		token := e.svc(t, e.owner, []string{Scope}, nil)
		e.upload(t, token, "file", sha(b), b)
		send(t, e, token, "appsite00010")
		return e, token
	}
	t.Run("two projects", func(t *testing.T) {
		e, token := setup(t)
		send(t, e, token, "appsite00020")
		erase(t, e, 10)
		if got := strings.Fields(e.bundleFiles(t)); len(got) != 2 || got[0] != "{20}" || !strings.HasPrefix(got[1], "20:") {
			t.Errorf("files = %v, want them for the living project only", got)
		}
		e.checkBundleBlobs(t)
		erase(t, e, 20)
		list, err := e.blobs.List(ctx, "bundles/")
		if n := e.countOf(t, `select (select count(*) from app_artifact_bundles) + (select count(*) from app_artifact_files)`); err != nil || n != 0 || len(list) != 0 {
			t.Errorf("%d rows and %d files are left, %v", n, len(list), err)
		}
	})
	t.Run("all projects", func(t *testing.T) {
		e, token := setup(t)
		send(t, e, token)
		before := e.bundleFiles(t)
		erase(t, e, 10)
		if got := e.bundleFiles(t); got != before || !strings.HasPrefix(got, "{} all:") {
			t.Errorf("files = %q, before %q", got, before)
		}
		e.checkBundleBlobs(t)
	})
}

// The erase of the only project of a bundle starts after a request for another one has looked
// at the bundle, and before it copies the rows. They are gone then, so the bundle is
// assembled again, and the rest of the erase leaves it alone.
func TestEraseDuringTheExtensionOfABundle(t *testing.T) {
	b := fixtureBundle(t)
	for name, c := range map[string]struct {
		projects []string
		want     string
	}{"a project": {[]string{"appsite00020"}, "{20} 20:"}, "all projects": {nil, "{} all:"}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			ctx := context.Background()
			token := e.svc(t, e.owner, []string{Scope}, nil)
			request := func(projects []string) map[string]any {
				return map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": projects}
			}
			e.upload(t, token, "file", sha(b), b)
			if resp := e.waitState(t, token, request([]string{"appsite00010"})); resp["state"] != "ok" {
				t.Fatalf("first upload = %v", resp)
			}
			tx, err := e.deps.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			for _, statement := range []string{
				`update sites set deleted_at=now(), erasure_started_at=now() where id=10`,
				`lock table app_artifact_files in exclusive mode`, // stops the copy
				`delete from app_artifact_files where site_id=10`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			var status int
			var resp map[string]any
			done := make(chan struct{})
			go func() {
				defer close(done)
				status, resp = e.json(t, "POST", assemblePath, token, request(c.projects))
			}()
			waitForLock(t, tx)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			<-done
			if status != 200 || resp["state"] != "created" {
				t.Fatalf("request during the erase = %d %v, want a new assembly", status, resp)
			}
			if resp := e.waitState(t, token, request(c.projects)); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			e.finishErase(t, 10)
			if got := e.bundleFiles(t); !strings.HasPrefix(got, c.want) || strings.HasSuffix(got, ":0/0") {
				t.Errorf("files = %q, want them for %s", got, c.want)
			}
			e.checkBundleBlobs(t)
		})
	}
}

// finishErase marks a project as erased and removes what it left behind.
func (e *env) finishErase(t *testing.T, id int32) {
	t.Helper()
	ctx := context.Background()
	e.mustExec(t, `update sites set deleted_at=now(), erased_at=now() where id=$1`, id)
	if err := EraseReleaseData(ctx, e.deps.Pool); err != nil {
		t.Fatal(err)
	}
	if err := SweepErased(ctx, e.deps.Pool, e.blobs); err != nil {
		t.Fatal(err)
	}
}

// A failed bundle keeps its projects when it is assembled again. Of a list with an erased
// project, only the living one gets files and stays, before or after the erase has cleaned
// up. A bundle for all projects of the organization does not go with one of them.
func TestFailedBundleOfAnErasedProjectIsUploadedAgain(t *testing.T) {
	b := fixtureBundle(t)
	for name, c := range map[string]struct {
		failed   string
		projects []string
		cleaned  bool // the erase is finished before the upload
		want     string
	}{
		"mixed list":                       {"{10,20}", []string{"appsite00020"}, false, "{20} 20:"},
		"mixed list, cleaned up":           {"{10,20}", []string{"appsite00020"}, true, "{20} 20:"},
		"mixed list, for all projects":     {"{10,20}", nil, false, "{} all:"},
		"erased project, for all projects": {"{10}", nil, false, "{} all:"},
		"living project, for all projects": {"{20}", nil, false, "{} all:"},
		"erased project, for a living one": {"{10}", []string{"appsite00020"}, false, "{20} 20:"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			token := e.svc(t, e.owner, []string{Scope}, nil)
			request := map[string]any{"checksum": sha(b), "chunks": []string{sha(b)}, "projects": c.projects}
			e.upload(t, token, "file", sha(b), b)
			e.mustExec(t, `insert into app_artifact_bundles(org_id,site_ids,checksum,chunks,state,created_at) values ($1,$2::text::int[],$3,array[$3],'error',now()-interval '2 minutes')`, e.owner.OrgID, c.failed, sha(b))
			if c.cleaned {
				e.finishErase(t, 10)
			} else {
				e.eraseProject(t, 10)
			}
			if resp := e.waitState(t, token, request); resp["state"] != "ok" {
				t.Fatalf("upload = %v", resp)
			}
			if files := strings.Fields(e.bundleFiles(t)); len(files) != 2 || !strings.HasPrefix(files[1], strings.Fields(c.want)[1]) {
				t.Errorf("files = %v, want them for %s only", files, c.want)
			}
			e.finishErase(t, 10)
			if got := e.bundleFiles(t); !strings.HasPrefix(got, c.want) {
				t.Errorf("after the erase: files = %q, want them for %s", got, c.want)
			}
			e.checkBundleBlobs(t)
		})
	}
}
