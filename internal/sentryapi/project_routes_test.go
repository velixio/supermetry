package sentryapi

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const projBase = "/api/0/projects/acme/"

func (e *env) releaseSites(t *testing.T, version string) []int32 {
	t.Helper()
	var ids []int32
	if err := e.deps.Pool.QueryRow(context.Background(), `select site_ids from app_releases where org_id=$1 and version=$2`, e.owner.OrgID, version).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

// sentry-cli 4.x resolves a numeric SENTRY_PROJECT through the project
// endpoint and creates the release with the slug it gets back.
func TestProjectInfoResolvesIDAndSlug(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, []int32{10})
	for _, p := range []string{"10", "appsite00010"} {
		s, got := e.json(t, "GET", projBase+p+"/?collapse=organization", token, nil)
		if s != 200 || len(got) != 3 || got["id"] != "10" || got["slug"] != "appsite00010" || got["name"] != "appsite00010" {
			t.Fatalf("project %s = %d %v", p, s, got)
		}
	}
	if s, _ := e.json(t, "POST", relBase, token, map[string]any{"version": "1.0", "projects": []string{"appsite00010"}}); s != 201 {
		t.Fatalf("create with the returned slug = %d", s)
	}
}

// sentry-cli 2.x sends releases new, info, finalize and delete to the project
// routes, with the numeric project id as a string.
func TestProjectReleaseLifecycle(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, []int32{10})
	for _, p := range []string{"10", "appsite00010"} {
		base := projBase + p + "/releases/"
		if s, _ := e.json(t, "POST", base, token, map[string]any{"version": "app@1.0", "projects": []string{p}}); s != 201 {
			t.Fatalf("%s: create = %d", p, s)
		}
		if got := e.releaseSites(t, "app@1.0"); !slices.Equal(got, []int32{10}) {
			t.Fatalf("%s: site_ids = %v", p, got)
		}
		if s, _ := e.json(t, "POST", base, token, map[string]any{"version": "app@1.0"}); s != 208 {
			t.Fatalf("%s: repeated create = %d", p, s)
		}
		s, rel := e.json(t, "PUT", base+"app@1.0/", token, map[string]any{"projects": []string{p}, "dateReleased": "2026-12-01T10:00:00Z"})
		if s != 200 || rel["dateReleased"] != "2026-12-01T10:00:00Z" {
			t.Fatalf("%s: finalize = %d %v", p, s, rel)
		}
		if s, rel = e.json(t, "GET", base+"app@1.0/", token, nil); s != 200 || rel["version"] != "app@1.0" {
			t.Fatalf("%s: get = %d %v", p, s, rel)
		}
		if s, _ = e.json(t, "DELETE", base+"app@1.0/", token, nil); s != 204 {
			t.Fatalf("%s: delete = %d", p, s)
		}
	}
}

// Two projects of one organization may release the same version. The project
// route adds its project, and shows only releases of that project.
func TestProjectReleaseSharedVersion(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.json(t, "POST", projBase+"10/releases/", token, map[string]any{"version": "1.0"})
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		var body any
		if m == "PUT" {
			body = map[string]any{"ref": "x"}
		}
		if s, _ := e.json(t, m, projBase+"20/releases/1.0/", token, body); s != 404 {
			t.Fatalf("%s through another project = %d", m, s)
		}
	}
	if s, _ := e.json(t, "POST", projBase+"20/releases/", token, map[string]any{"version": "1.0"}); s != 208 {
		t.Fatalf("second project = %d", s)
	}
	if got := e.releaseSites(t, "1.0"); !slices.Equal(got, []int32{10, 20}) {
		t.Fatalf("site_ids = %v", got)
	}
	// An organization-wide release stays organization-wide.
	e.json(t, "POST", relBase, token, map[string]any{"version": "all"})
	if s, _ := e.json(t, "POST", projBase+"10/releases/", token, map[string]any{"version": "all"}); s != 208 {
		t.Fatalf("repeat of an org-wide release = %d", s)
	}
	for _, base := range []string{projBase + "10/releases/", relBase} { // finalize
		if s, _ := e.json(t, "PUT", base+"all/", token, map[string]any{"projects": []string{"10"}}); s != 200 {
			t.Fatalf("finalize of an org-wide release = %d", s)
		}
	}
	if got := e.releaseSites(t, "all"); len(got) != 0 {
		t.Fatalf("org-wide release narrowed to %v", got)
	}
	// A key without a site restriction binds only the project in the path, and a
	// key for several projects does too.
	both := e.svc(t, e.owner, []string{Scope}, []int32{10, 20})
	e.json(t, "POST", projBase+"20/releases/", both, map[string]any{"version": "one"})
	if got := e.releaseSites(t, "one"); !slices.Equal(got, []int32{20}) {
		t.Fatalf("site_ids = %v, want [20]", got)
	}
	e.json(t, "PUT", projBase+"20/releases/one/", both, map[string]any{"ref": "main"})
	if got := e.releaseSites(t, "one"); !slices.Equal(got, []int32{20}) {
		t.Fatalf("site_ids = %v after an update that names no project, want [20]", got)
	}
}

// A finalize must keep what another job wrote to the release at the same time.
func TestFinalizeKeepsConcurrentChanges(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.json(t, "POST", projBase+"10/releases/", token, map[string]any{"version": "1.0"})
	tx, err := e.deps.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int
	if err := tx.QueryRow(ctx, `update app_releases set site_ids='{10,20}', ref='main' where version='1.0' returning pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		s, _ := e.json(t, "PUT", projBase+"10/releases/1.0/", token, map[string]any{"projects": []string{"10"}, "dateReleased": "2026-12-01T10:00:00Z"})
		done <- s
	}()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) { // the finalize has read the release and wants to write
		if err := e.deps.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if s := <-done; s != 200 {
		t.Fatalf("finalize = %d", s)
	}
	if got := e.releaseSites(t, "1.0"); !slices.Equal(got, []int32{10, 20}) {
		t.Fatalf("site_ids = %v, want both projects", got)
	}
	if _, rel := e.json(t, "GET", projBase+"20/releases/1.0/", token, nil); rel["ref"] != "main" || rel["dateReleased"] == nil {
		t.Fatalf("release = %v", rel)
	}
}

func TestProjectRoutesAccess(t *testing.T) {
	e := newEnv(t, nil)
	full := e.svc(t, e.owner, []string{Scope}, nil)
	if s, _ := e.json(t, "POST", projBase+"10/releases/", full, map[string]any{"version": "1.0"}); s != 201 {
		t.Fatalf("setup = %d", s)
	}
	routes := []struct{ method, path string }{
		{"GET", "10/"}, {"POST", "10/releases/"}, {"GET", "10/releases/1.0/"}, {"PUT", "10/releases/1.0/"}, {"DELETE", "10/releases/1.0/"},
	}
	call := func(token, method, path string) (int, map[string]any) {
		var body any
		if method == "POST" || method == "PUT" {
			body = map[string]any{"version": "1.0", "ref": "stolen"}
		}
		return e.json(t, method, path, token, body)
	}
	for name, c := range map[string]struct {
		token  string
		status int
	}{
		"other organization": {e.svc(t, e.other, []string{Scope}, nil), http.StatusNotFound},
		"read-only":          {e.svc(t, e.owner, []string{"stats:read"}, nil), http.StatusForbidden},
		"other project":      {e.svc(t, e.owner, []string{Scope}, []int32{20}), http.StatusNotFound},
		"missing":            {"", http.StatusUnauthorized},
		"unknown":            {"pnl_aaaaaaaa_" + strings.Repeat("a", 35), http.StatusUnauthorized},
	} {
		for _, r := range routes {
			if s, body := call(c.token, r.method, projBase+r.path); s != c.status {
				t.Errorf("%s token: %s %s = %d %v, want %d", name, r.method, r.path, s, body, c.status)
			}
		}
	}
	// A project of another organization and one the key may not use look like
	// one that does not exist.
	_, want := e.json(t, "GET", projBase+"nope/", full, nil)
	narrow := e.svc(t, e.owner, []string{Scope}, []int32{10})
	for _, c := range []struct{ token, project string }{{full, "30"}, {full, "appsite00030"}, {narrow, "20"}, {narrow, "appsite00020"}} {
		if s, got := e.json(t, "GET", projBase+c.project+"/", c.token, nil); s != 404 || got["detail"] != want["detail"] {
			t.Errorf("project %s = %d %v, want 404 %v", c.project, s, got, want)
		}
	}
	if s, rel := e.json(t, "GET", projBase+"10/releases/1.0/", full, nil); s != 200 || rel["ref"] != nil {
		t.Fatalf("release changed by a refused request: %d %v", s, rel)
	}
}

// A SENTRY_ORG left over from the old Sentry account: the 404 names the
// token's own organization, and nothing about the requested one.
func TestWrongOrganizationText(t *testing.T) {
	e := newEnv(t, nil)
	detail := func(org, token string) string {
		t.Helper()
		s, body := e.json(t, "GET", "/api/0/organizations/"+org+"/chunk-upload/", token, nil)
		if s != 404 {
			t.Fatalf("%s = %d %v", org, s, body)
		}
		return body["detail"].(string)
	}
	token := e.svc(t, e.owner, []string{Scope}, []int32{10})
	missing, foreign := detail("old-sentry-org", token), detail("other", token)
	if !strings.Contains(missing, `"acme"`) || !strings.Contains(missing, "SENTRY_ORG") {
		t.Fatalf("detail = %q", missing)
	}
	if missing != foreign {
		t.Fatalf("an existing organization is told apart: %q and %q", missing, foreign)
	}
	if got := detail("acme", e.svc(t, e.other, []string{Scope}, nil)); strings.Contains(got, "acme") || !strings.Contains(got, `"other"`) {
		t.Fatalf("other organization's token = %q", got)
	}
	if got := detail("old-sentry-org", e.svc(t, e.owner, []string{"stats:read"}, nil)); strings.Contains(got, "acme") {
		t.Fatalf("token without %s = %q", Scope, got)
	}
	for _, bad := range []string{"", "bogus"} {
		if s, body := e.json(t, "GET", "/api/0/organizations/old-sentry-org/", bad, nil); s != 401 || strings.Contains(body["detail"].(string), "acme") {
			t.Fatalf("token %q = %d %v", bad, s, body)
		}
	}
}

// sentry-cli 4.x lists one project's releases with ?project=<id>.
func TestOrgReleaseListProjectFilter(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.json(t, "POST", relBase, token, map[string]any{"version": "ten", "projects": []int{10}})
	e.json(t, "POST", relBase, token, map[string]any{"version": "twenty", "projects": []int{20}})
	e.json(t, "POST", relBase, token, map[string]any{"version": "all"})
	for query, want := range map[string]string{
		"?project=10&per_page=25&sort=date&status=open": "all,ten",
		"?project=30":            "all",
		"?project=-1":            "all,twenty,ten",
		"?project=10&project=20": "all,twenty,ten",
		"":                       "all,twenty,ten",
	} {
		if _, rows, _ := e.list(t, relBase+query, token); versions(rows) != want {
			t.Errorf("%q = %s, want %s", query, versions(rows), want)
		}
	}
}
