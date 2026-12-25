package sentryapi

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// rows lists the releases with a version, oldest first: their projects, the number
// of commits and the environments of their deploys.
func (e *env) rows(t *testing.T, version string) string {
	t.Helper()
	var out string
	if err := e.deps.Pool.QueryRow(context.Background(), `select coalesce(string_agg(
		(select '{' || coalesce(string_agg(s::text, ',' order by s), '') || '}' from unnest(site_ids) s)
		|| ' ' || (select count(*) from app_release_commits where release_id=r.id)
		|| ' ' || (select coalesce(string_agg(environment, ',' order by id), '-') from app_deploys where release_id=r.id), '; ' order by id), '')
		from app_releases r where org_id=$1 and version=$2`, e.owner.OrgID, version).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Two projects with an upload token each release the same version. Everything one
// of them does stays with its own release.
func TestLimitedTokensReleaseTheSameVersion(t *testing.T) {
	for name, base := range map[string]func(site string) string{
		"organization routes": func(string) string { return relBase },
		"project routes":      func(site string) string { return projBase + site + "/releases/" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			for i, site := range []int32{10, 20} {
				token := e.svc(t, e.owner, []string{Scope}, []int32{site})
				id := fmt.Sprint(site)
				if s, _ := e.json(t, "GET", base(id)+"1.0/", token, nil); s != 404 {
					t.Fatalf("project %s sees a release before it has one: %d", id, s)
				}
				if s, _ := e.json(t, "PUT", base(id)+"1.0/", token, map[string]any{"ref": "stolen"}); s != 404 {
					t.Fatalf("project %s changes a release before it has one: %d", id, s)
				}
				for _, want := range []int{201, 208} {
					if s, _ := e.json(t, "POST", base(id), token, map[string]any{"version": "1.0", "projects": []string{id}}); s != want {
						t.Fatalf("project %s: create = %d, want %d", id, s, want)
					}
				}
				var commits []any
				for n := range i + 1 {
					commits = append(commits, commitPayload(fmt.Sprintf("%d%d00aaaa", i+1, n), "change"))
				}
				if s, rel := e.json(t, "PUT", base(id)+"1.0/", token, map[string]any{"commits": commits, "ref": "ref-" + id}); s != 200 || rel["commitCount"] != float64(i+1) {
					t.Fatalf("project %s: set commits = %d %v", id, s, rel)
				}
				if s, _ := e.json(t, "POST", relBase+"1.0/deploys/", token, map[string]any{"environment": "env" + id}); s != 201 {
					t.Fatalf("project %s: deploy = %d", id, s)
				}
				if s, rel := e.json(t, "GET", base(id)+"1.0/", token, nil); s != 200 || rel["ref"] != "ref-"+id || rel["deployCount"] != 1.0 || len(rel["projects"].([]any)) != 1 {
					t.Fatalf("project %s: get = %d %v", id, s, rel)
				}
				if _, list, _ := e.list(t, base(id), token); versions(list) != "1.0" {
					t.Fatalf("project %s: list = %s", id, versions(list))
				}
				if _, list, _ := e.list(t, relBase+"1.0/deploys/", token); len(list) != 1 || list[0]["environment"] != "env"+id {
					t.Fatalf("project %s: deploys = %v", id, list)
				}
				if _, list, _ := e.list(t, relBase+"1.0/commits/", token); len(list) != i+1 {
					t.Fatalf("project %s: commits = %v", id, list)
				}
				// The other project's release with this version is not an earlier one.
				if s, _ := e.do(t, "GET", relBase+"1.0/previous-with-commits/", token, nil); s != 404 {
					t.Fatalf("project %s: previous = %d", id, s)
				}
			}
			if got := e.rows(t, "1.0"); got != "{10} 1 env10; {20} 2 env20" {
				t.Fatalf("releases = %s", got)
			}
			token := e.svc(t, e.owner, []string{Scope}, []int32{20})
			if s, _ := e.json(t, "DELETE", base("20")+"1.0/", token, nil); s != 204 {
				t.Fatalf("delete = %d", s)
			}
			if s, _ := e.json(t, "DELETE", base("20")+"1.0/", token, nil); s != 404 {
				t.Fatalf("second delete = %d", s)
			}
			if got := e.rows(t, "1.0"); got != "{10} 1 env10" {
				t.Fatalf("releases after the delete = %s", got)
			}
		})
	}
}

// Which release a request means when several have its version.
func TestWhichReleaseARequestMeans(t *testing.T) {
	e := newEnv(t, nil)
	e.mustExec(t, `insert into app_releases(org_id, version, site_ids, ref) values
		($1,'v','{20}','twenty'), ($1,'v','{10,20}','both'), ($1,'v','{10}','ten'), ($1,'v','{10}','ten later'),
		($1,'w','{10}','ten'), ($1,'w','{10,20}','both'), ($1,'w','{}','all'),
		($1,'x','{20}','twenty'), ($1,'x','{10}','ten'), ($1,'y','{}','all'), ($1,'z','{10,20}','both')`, e.owner.OrgID)
	full, ten, both := e.svc(t, e.owner, []string{Scope}, nil), e.svc(t, e.owner, []string{Scope}, []int32{10}), e.svc(t, e.owner, []string{Scope}, []int32{10, 20})
	for _, c := range []struct{ name, token, want string }{ // the refs of v, w, x, y, z; - is 404
		{"no project, every project allowed", full, "both all twenty all both"},
		{"no project, one allowed", ten, "ten ten ten - -"},
		{"no project, two allowed", both, "both both twenty - both"},
		{"10 every project allowed", full, "ten ten ten all both"},
		{"10 one allowed", ten, "ten ten ten - -"},
		{"10 two allowed", both, "ten ten ten - both"},
		{"20 every project allowed", full, "twenty both twenty all both"},
		{"20 one other allowed", ten, "- - - - -"},
	} {
		base := relBase
		if site, _, _ := strings.Cut(c.name, " "); site != "no" {
			base = projBase + site + "/releases/"
		}
		var got []string
		for _, version := range []string{"v", "w", "x", "y", "z"} {
			ref := "-"
			if s, rel := e.json(t, "GET", base+version+"/", c.token, nil); s == 200 {
				ref = rel["ref"].(string)
			} else if s != 404 {
				t.Fatalf("get = %d", s)
			}
			got = append(got, ref)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// A body with projects chooses like the path.
	for project, want := range map[int]string{10: "ten", 20: "twenty"} {
		if s, rel := e.json(t, "PUT", relBase+"x/", full, map[string]any{"projects": []int{project}}); s != 200 || rel["ref"] != want {
			t.Errorf("update for %d = %d %v", project, s, rel["ref"])
		}
		if s, _ := e.json(t, "POST", relBase+"x/deploys/", full, map[string]any{"environment": want, "projects": []int{project}}); s != 201 {
			t.Errorf("deploy for %d = %d", project, s)
		}
	}
	if got := e.rows(t, "x"); got != "{20} 0 twenty; {10} 0 ten" {
		t.Errorf("x = %s", got)
	}
	// One release for each version in the list of a project.
	if _, list, _ := e.list(t, projBase+"10/releases/", full); versions(list) != "z,y,x,w,v" {
		t.Errorf("list = %s", versions(list))
	}
}

// A key for every project does not add a project to a release that exists, except on
// a project route. A token limited to one project can then no longer use it, and gets
// its own with its next `releases new`.
func TestSharedReleaseAndALimitedToken(t *testing.T) {
	e := newEnv(t, nil)
	full, ten := e.svc(t, e.owner, []string{Scope}, nil), e.svc(t, e.owner, []string{Scope}, []int32{10})
	create := func(token string, want int, rows string, projects ...int) {
		t.Helper()
		if s, _ := e.json(t, "POST", relBase, token, map[string]any{"version": "1.0", "projects": projects}); s != want {
			t.Fatalf("create = %d, want %d", s, want)
		}
		if got := e.rows(t, "1.0"); got != rows {
			t.Fatalf("releases = %s, want %s", got, rows)
		}
	}
	create(ten, 201, "{10} 0 -", 10)
	create(full, 208, "{10} 0 -", 20) // as sentry-cli 4.x
	create(full, 208, "{10} 0 -", 10, 20)
	if s, _ := e.json(t, "PUT", relBase+"1.0/", ten, map[string]any{"ref": "x"}); s != 200 {
		t.Fatalf("update of its own release = %d", s)
	}
	// sentry-cli 2.x with one project
	if s, _ := e.json(t, "POST", projBase+"20/releases/", full, map[string]any{"version": "1.0", "projects": []int{20}}); s != 208 || e.rows(t, "1.0") != "{10,20} 0 -" {
		t.Fatalf("create on a project route = %d, %s", s, e.rows(t, "1.0"))
	}
	if s, _ := e.json(t, "PUT", relBase+"1.0/", ten, map[string]any{"ref": "x"}); s != 404 {
		t.Fatalf("update of a shared release = %d", s)
	}
	if s, _ := e.json(t, "POST", relBase+"1.0/deploys/", ten, map[string]any{"environment": "production"}); s != 201 {
		t.Fatalf("deploy of a shared release = %d", s)
	}
	create(ten, 201, "{10,20} 0 production; {10} 0 -", 10)
	create(full, 208, "{10,20} 0 production; {10} 0 -", 20)
	create(full, 208, "{10,20} 0 production; {10} 0 -", 10, 20)
	create(full, 208, "{10,20} 0 production; {10} 0 -")
}

// The projects of a release change after a token found it and before it is changed.
func TestReleaseChangesWhileATokenCreatesIt(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]string{
		"shared":  `update app_releases set site_ids='{10,20}', ref='other' where version='1.0'`,
		"deleted": `delete from app_releases where version='1.0'`,
		"nothing": `update app_releases set ref='own' where version='1.0'`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			ten := e.svc(t, e.owner, []string{Scope}, []int32{10})
			if s, _ := e.json(t, "POST", relBase, ten, map[string]any{"version": "1.0"}); s != 201 {
				t.Fatalf("create = %d", s)
			}
			tx, err := e.deps.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, change); err != nil {
				t.Fatal(err)
			}
			var status int
			var rel map[string]any
			var wg sync.WaitGroup
			wg.Go(func() {
				status, rel = e.json(t, "POST", relBase, ten, map[string]any{"version": "1.0", "status": "archived"})
			})
			waitForLock(t, tx)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			wg.Wait()
			var got string
			if err := e.deps.Pool.QueryRow(ctx, `select string_agg(site_ids::text||' '||status||' '||ref, '; ' order by id) from app_releases`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			want, code, ref := map[string]string{
				"shared": "{10,20} open other; {10} archived ", "deleted": "{10} archived ", "nothing": "{10} archived own",
			}[name], 201, any(nil)
			if name == "nothing" {
				code, ref = 208, "own"
			}
			if got != want || status != code || rel["ref"] != ref {
				t.Errorf("%d %v, releases %q, want %d %v %q", status, rel["ref"], got, code, ref, want)
			}
		})
	}
}

// A release that gets another project while a limited token changes or deletes it is not
// the token's any more: the request finds nothing and leaves it alone.
func TestReleaseChangesWhileATokenUsesIt(t *testing.T) {
	ctx := context.Background()
	for _, method := range []string{"PUT", "DELETE"} {
		for name, change := range map[string]string{
			"shared":  `update app_releases set site_ids='{10,20}', ref='other' where version='1.0'`,
			"deleted": `delete from app_releases where version='1.0'`,
			"nothing": `update app_releases set ref='own' where version='1.0'`,
		} {
			t.Run(method+" "+name, func(t *testing.T) {
				e := newEnv(t, nil)
				ten := e.svc(t, e.owner, []string{Scope}, []int32{10})
				e.createRel(t, ten, "1.0", nil)
				e.setCommits(t, ten, "1.0", commitPayload("aaa1", "first"))
				tx, err := e.deps.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, change); err != nil {
					t.Fatal(err)
				}
				var status int
				var wg sync.WaitGroup
				wg.Go(func() {
					var body any
					if method == "PUT" {
						body = map[string]any{"status": "archived", "commits": []any{commitPayload("bbb2", "second")}}
					}
					status, _ = e.json(t, method, relBase+"1.0/", ten, body)
				})
				waitForLock(t, tx)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				wg.Wait()
				var got string
				if err := e.deps.Pool.QueryRow(ctx, `select coalesce(string_agg(site_ids::text||' '||status||' '||ref||' '||
					(select string_agg(c.sha, ',') from app_release_commits l join app_commits c on c.id=l.commit_id where l.release_id=r.id), '; '), '') from app_releases r`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				want, code := map[string]string{"shared": "{10,20} open other aaa1", "deleted": "", "nothing": ""}[name], 404
				if name == "nothing" {
					code = 204
					if method == "PUT" {
						want, code = "{10} archived own bbb2", 200
					}
				}
				if got != want || status != code {
					t.Errorf("%d, releases %q, want %d %q", status, got, code, want)
				}
			})
		}
	}
}

// waitForLock returns when another connection waits for a lock of tx.
func waitForLock(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	for waiting, start := 0, time.Now(); waiting < 1; time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 30*time.Second {
			t.Fatal("the request does not wait")
		}
		if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
}

// Requests for one version at the same time: one release for each token.
func TestParallelReleasesNew(t *testing.T) {
	e := newEnv(t, nil)
	tokens := []string{e.svc(t, e.owner, []string{Scope}, []int32{10}), e.svc(t, e.owner, []string{Scope}, []int32{20})}
	for round := range 10 {
		version := fmt.Sprint("p", round)
		var mu sync.Mutex
		created := 0
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				s, _ := e.do(t, "POST", relBase, tokens[i%2], strings.NewReader(`{"version":"`+version+`"}`))
				mu.Lock()
				defer mu.Unlock()
				if s == 201 {
					created++
				} else if s != 208 {
					t.Errorf("create = %d", s)
				}
			})
		}
		wg.Wait()
		if got := e.rows(t, version); created != 2 || got != "{10} 0 -; {20} 0 -" && got != "{20} 0 -; {10} 0 -" {
			t.Fatalf("%d created: %s", created, got)
		}
	}
}
