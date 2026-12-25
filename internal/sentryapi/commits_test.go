package sentryapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"supermetry/internal/apprelease"
)

func commitPayload(sha, msg string, files ...[2]string) map[string]any {
	c := map[string]any{
		"id": sha, "repository": "acme/app", "message": msg,
		"author_name": "Dev One", "author_email": "dev1@example.com", "timestamp": "2026-11-01T10:00:00Z",
	}
	if len(files) > 0 {
		var ps []map[string]string
		for _, f := range files {
			ps = append(ps, map[string]string{"path": f[0], "type": f[1]})
		}
		c["patch_set"] = ps
	}
	return c
}

func (e *env) createRel(t *testing.T, token, version string, body map[string]any) {
	t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	body["version"] = version
	if s, _ := e.json(t, "POST", relBase, token, body); s != 201 {
		t.Fatalf("create %s = %d", version, s)
	}
}

func (e *env) commitsOf(t *testing.T, token, version string) []map[string]any {
	t.Helper()
	s, rows, _ := e.list(t, relBase+version+"/commits/", token)
	if s != 200 {
		t.Fatalf("commits %s = %d", version, s)
	}
	return rows
}

func (e *env) countOf(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.deps.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSetCommitsStoresPatchSet(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{
		commitPayload("aaaa0003", "newest", [2]string{"src/pay.ts", "M"}, [2]string{"src/new.ts", "A"}),
		commitPayload("aaaa0002", "middle"),
		commitPayload("aaaa0001", "oldest"),
	}})
	if s != 200 {
		t.Fatalf("put = %d %v", s, out)
	}
	if out["commitCount"].(float64) != 3 {
		t.Fatalf("commitCount = %v", out["commitCount"])
	}
	last := out["lastCommit"].(map[string]any)
	if last["id"] != "aaaa0003" || last["message"] != "newest" {
		t.Fatalf("lastCommit = %v", last)
	}
	rows := e.commitsOf(t, token, "1.0.0")
	if len(rows) != 3 || rows[0]["id"] != "aaaa0003" || rows[2]["id"] != "aaaa0001" {
		t.Fatalf("commits = %v", rows)
	}
	if rows[0]["author"].(map[string]any)["email"] != "dev1@example.com" || rows[0]["repository"].(map[string]any)["name"] != "acme/app" {
		t.Fatalf("commit shape = %v", rows[0])
	}
	if n := e.countOf(t, `select count(*) from app_commit_files`); n != 2 {
		t.Fatalf("files = %d", n)
	}
	if n := e.countOf(t, `select count(*) from app_commit_files where path='src/new.ts' and change='A'`); n != 1 {
		t.Fatal("added file not stored with type A")
	}
}

func TestSetCommitsReplaces(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	three := []any{commitPayload("bbbb0003", "c"), commitPayload("bbbb0002", "b"), commitPayload("bbbb0001", "a")}
	for i := 0; i < 2; i++ { // CI retry
		if s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": three}); s != 200 || out["commitCount"].(float64) != 3 {
			t.Fatalf("retry %d = %d %v", i, s, out["commitCount"])
		}
	}
	if n := e.countOf(t, `select count(*) from app_release_commits`); n != 3 {
		t.Fatalf("links after retry = %d", n)
	}
	s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{commitPayload("bbbb0003", "c"), commitPayload("bbbb0002", "b")}})
	if s != 200 || out["commitCount"].(float64) != 2 {
		t.Fatalf("second payload = %d %v", s, out["commitCount"])
	}
	if n := e.countOf(t, `select count(*) from app_release_commits`); n != 2 {
		t.Fatalf("links = %d", n)
	}
	if n := e.countOf(t, `select count(*) from app_commits`); n != 3 {
		t.Fatalf("shared commit rows = %d, want 3 kept", n)
	}
	// An empty list clears the links.
	if s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{}}); s != 200 || out["commitCount"].(float64) != 0 {
		t.Fatalf("clear = %d %v", s, out["commitCount"])
	}
	// A PUT without commits leaves them alone.
	e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": three})
	if s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"url": "https://example.com/r"}); s != 200 || out["commitCount"].(float64) != 3 {
		t.Fatalf("no-commits put = %d %v", s, out["commitCount"])
	}
}

func TestSetCommitsSharedAcrossReleases(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	e.createRel(t, token, "1.1.0", nil)
	e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{commitPayload("abc1", "x")}})
	e.json(t, "PUT", relBase+"1.1.0/", token, map[string]any{"commits": []any{commitPayload("abc1", "x"), commitPayload("abc2", "y")}})
	if n := e.countOf(t, `select count(*) from app_commits where sha='abc1'`); n != 1 {
		t.Fatalf("commit rows = %d", n)
	}
	if n := e.countOf(t, `select count(*) from app_release_commits`); n != 3 {
		t.Fatalf("links = %d", n)
	}
	e.mustExec(t, `delete from app_releases where version='1.0.0'`)
	if n := e.countOf(t, `select count(*) from app_release_commits`); n != 2 {
		t.Fatalf("links after delete = %d", n)
	}
}

func TestSetCommitsLimits(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	many := make([]any, 5001)
	for i := range many {
		many[i] = map[string]any{"id": fmt.Sprintf("%08x", i+1), "repository": "r"}
	}
	s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": many})
	if s != 400 || out["detail"] != "too many commits" {
		t.Fatalf("5001 commits = %d %v", s, out)
	}
	long := commitPayload("abce", strings.Repeat("m", 3000))
	if s, _ := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{long}}); s != 200 {
		t.Fatalf("long message = %d", s)
	}
	if n := e.countOf(t, `select max(char_length(message)) from app_commits`); n != 2000 {
		t.Fatalf("message length = %d", n)
	}
	if s, _ := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{commitPayload("xyz", "x")}}); s != 400 {
		t.Fatalf("invalid sha = %d", s)
	}
	if s, _ := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{map[string]any{"repository": "r"}}}); s != 400 {
		t.Fatalf("missing sha = %d", s)
	}
	if n := e.countOf(t, `select count(*) from app_release_commits`); n != 1 {
		t.Fatalf("rejected payloads changed links: %d", n)
	}
}

// The list of files as sentry-cli sends it for the first release of a repository: the
// newest 20 commits, of which the oldest has every file. Another commit can be as large.
func TestFirstReleaseOfALargeRepository(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	put := func(version string, at int, large []patchEntry) (int, map[string]any) {
		commits := make([]any, 20)
		for i := range commits {
			files := []patchEntry{{fmt.Sprintf("src/changed%02d.ts", i), "M"}}
			if i == at {
				files = large
			}
			commits[i] = map[string]any{
				"id": fmt.Sprintf("%s%038d", version[:2], i), "repository": "acme/app", "message": "Change something\n", "author_name": "Dev One",
				"author_email": "dev1@example.com", "timestamp": "2026-11-01T10:00:00+01:00", "patch_set": files,
			}
		}
		e.createRel(t, token, version, map[string]any{"projects": []string{"appsite00010"}})
		return e.json(t, "PUT", relBase+version+"/", token, map[string]any{"commits": commits, "projects": []string{"appsite00010"}})
	}
	files := func(n int) []patchEntry {
		out := make([]patchEntry, n)
		for i := range out {
			out[i] = patchEntry{fmt.Sprintf("packages/some-module/src/components/dir%03d/File%06d.tsx", i/1000, i), "A"}
		}
		return out
	}
	stored := func(version string, at int) (n int, first, last string) {
		t.Helper()
		if err := e.deps.Pool.QueryRow(context.Background(), `select count(*), coalesce(min(path), ''), coalesce(max(path), '') from app_commit_files f join app_commits c on c.id = f.commit_id where c.sha = $1`,
			fmt.Sprintf("%s%038d", version[:2], at)).Scan(&n, &first, &last); err != nil {
			t.Fatal(err)
		}
		return n, first, last
	}
	all := files(120_000) // about 10 MB
	for version, c := range map[string]struct {
		at, sent, want int
	}{
		"10.0": {19, 1000, 1000}, "11.0": {19, 1001, 0}, "13.0": {19, len(all), 0}, "14.0": {18, len(all), 1000},
	} {
		if s, out := put(version, c.at, all[:c.sent]); s != 200 || out["commitCount"].(float64) != 20 {
			t.Fatalf("%d files = %d %v", c.sent, s, out)
		}
		n, first, last := stored(version, c.at)
		if n != c.want || n > 0 && (first != all[0].Path || last != all[n-1].Path) {
			t.Errorf("%s: %d files from %s to %s, want the first %d", version, n, first, last, c.want)
		}
		if n := e.countOf(t, `select count(*) from app_commit_files f join app_commits c on c.id=f.commit_id where c.sha like $1 and f.path like 'src/changed%'`, version[:2]+"%"); n != 19 {
			t.Errorf("%s: %d files of the other commits, want 19", version, n)
		}
	}

	// Paths that cannot be stored are left out and take no place. The first two do not
	// compress, so the index would refuse them.
	wide := func(n int) string {
		path := make([]rune, n)
		for i := range path {
			path[i] = rune(0x10000 + i*7919%50000)
		}
		return string(path)
	}
	mixed := append([]patchEntry{{wide(651), "A"}, {wide(1024), "A"}, {strings.Repeat("p", 1025), "A"}, {"", "A"}, {"\x00", "A"}}, files(1500)...)
	mixed[5], mixed[6], mixed[7] = patchEntry{wide(650), "A"}, patchEntry{strings.Repeat("p", 1024), "D"}, mixed[8]
	if s, out := put("12.0", 18, mixed); s != 200 {
		t.Fatalf("paths that are too long = %d %v", s, out)
	}
	if n, _, _ := stored("12.0", 18); n != maxPathsPerCommit {
		t.Errorf("%d files, want %d", n, maxPathsPerCommit)
	}
	if n := e.countOf(t, `select count(*) from app_commit_files where path in ($1, $2)`, wide(650), strings.Repeat("p", 1024)); n != 2 {
		t.Errorf("%d of 2 paths just under the limit", n)
	}
	if n := e.countOf(t, `select count(*) from app_commit_files where char_length(path) > 60 and path not in ($1, $2)`, wide(650), strings.Repeat("p", 1024)); n != 0 {
		t.Errorf("%d cut paths", n)
	}
	if n := e.countOf(t, `select count(*) from app_commit_files f join app_commits c on c.id=f.commit_id where c.sha like '12%' and f.path = $1`, mixed[8].Path); n != 1 {
		t.Errorf("the file that is there twice is stored %d times", n)
	}
}

func TestPatchSet(t *testing.T) {
	for in, want := range map[string]string{
		`null`: "", `[]`: "", `[{"path":"a","type":"X"},{"path":"b","type":"D"},{"path":"a","type":"A"}]`: "Ma Db ",
	} {
		var got patchSet
		if err := json.Unmarshal([]byte(in), &got); err != nil {
			t.Errorf("%s: %v", in, err)
		}
		text := ""
		for _, p := range got {
			text += p.Type + p.Path + " "
		}
		if text != want {
			t.Errorf("%s = %q, want %q", in, text, want)
		}
	}
	for _, in := range []string{`{}`, `"a"`, `1`, `["a"]`, `[{"path":1}]`} {
		if err := json.Unmarshal([]byte(in), new(patchSet)); err == nil {
			t.Errorf("%s was accepted", in)
		}
	}
	// All commits together: the newest ones come first and keep their files.
	in := make([]commitBody, maxPathsPerPut/maxPathsPerCommit+2)
	for i := range in {
		in[i] = commitBody{ID: fmt.Sprintf("%08x", i), PatchSet: make(patchSet, maxPathsPerCommit)}
	}
	in[0].PatchSet = in[0].PatchSet[:400]
	out, msg := normalizeCommits(in)
	if n := len(out); msg != "" || n != len(in) || len(out[0].PatchSet) != 400 || len(out[n-3].PatchSet) != maxPathsPerCommit || len(out[n-2].PatchSet) != 600 || len(out[n-1].PatchSet) != 0 {
		t.Errorf("%d commits, %q", len(out), msg)
	}
}

func TestReleaseBodyLimit(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	if s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"url": strings.Repeat("u", maxReleaseBody)}); s != 413 || out["detail"] != "request body is too large" {
		t.Fatalf("too large = %d %v", s, out)
	}
}

func TestSetCommitsCannotRewriteExistingCommit(t *testing.T) {
	e := newEnv(t, nil)
	owner := e.svc(t, e.owner, []string{Scope}, nil)
	narrow := e.svc(t, e.owner, []string{Scope}, []int32{10})
	e.createRel(t, owner, "1.0.0", map[string]any{"projects": []string{"appsite00020"}})
	e.createRel(t, narrow, "2.0.0", map[string]any{"projects": []string{"appsite00010"}})
	orig := commitPayload("9999aaaa", "original", [2]string{"a.ts", "M"})
	e.json(t, "PUT", relBase+"1.0.0/", owner, map[string]any{"commits": []any{orig}})
	evil := commitPayload("9999aaaa", "rewritten", [2]string{"a.ts", "D"})
	evil["author_name"], evil["author_email"] = "Mallory", "m@example.com"
	if s, _ := e.json(t, "PUT", relBase+"2.0.0/", narrow, map[string]any{"commits": []any{evil}}); s != 200 {
		t.Fatalf("put = %d", s)
	}
	rows := e.commitsOf(t, owner, "1.0.0")
	if len(rows) != 1 || rows[0]["message"] != "original" || rows[0]["author"].(map[string]any)["name"] != "Dev One" {
		t.Fatalf("commit rewritten: %v", rows)
	}
	if n := e.countOf(t, `select count(*) from app_commit_files where change='M'`); n != 1 {
		t.Fatal("file change rewritten")
	}
}

func TestRefsOnly(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	s, out := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"refs": []any{map[string]any{"repository": "acme/app", "commit": "abc1"}}})
	if s != 200 || out["commitCount"].(float64) != 0 {
		t.Fatalf("refs = %d %v", s, out)
	}
	if n := e.countOf(t, `select count(*) from app_release_refs where repository='acme/app' and commit_sha='abc1'`); n != 1 {
		t.Fatal("ref not stored")
	}
	if s, _ := e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"refs": []any{map[string]any{"repository": "acme/app", "commit": "zz"}}}); s != 400 {
		t.Fatalf("bad ref = %d", s)
	}
}

func TestPreviousWithCommits(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	other := e.svc(t, e.other, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	e.createRel(t, token, "1.1.0", nil)
	e.createRel(t, token, "1.2.0", nil)
	if s, _ := e.do(t, "GET", relBase+"1.0.0/previous-with-commits/", token, nil); s != 404 {
		t.Fatalf("first release = %d", s)
	}
	e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{commitPayload("cccc0002", "newer"), commitPayload("cccc0001", "older")}})
	// A release in another org with commits is never returned.
	if s, _ := e.json(t, "POST", "/api/0/organizations/other/releases/", other, map[string]any{"version": "0.9.0"}); s != 201 {
		t.Fatal("other create")
	}
	e.json(t, "PUT", "/api/0/organizations/other/releases/0.9.0/", other, map[string]any{"commits": []any{commitPayload("dddd0001", "x")}})
	s, out := e.json(t, "GET", relBase+"1.2.0/previous-with-commits/", token, nil)
	if s != 200 || out["version"] != "1.0.0" || out["lastCommit"].(map[string]any)["id"] != "cccc0002" {
		t.Fatalf("previous = %d %v", s, out)
	}
	if s, _ := e.do(t, "GET", relBase+"nope/previous-with-commits/", token, nil); s != 404 {
		t.Fatalf("unknown release = %d", s)
	}
}

func TestPreviousWithCommitsSharesASite(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", map[string]any{"projects": []string{"appsite00010"}})
	e.createRel(t, token, "1.1.0", map[string]any{"projects": []string{"appsite00020"}})
	e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{commitPayload("eeee0001", "x")}})
	if s, _ := e.do(t, "GET", relBase+"1.1.0/previous-with-commits/", token, nil); s != 404 {
		t.Fatalf("disjoint sites = %d", s)
	}
	e.createRel(t, token, "1.2.0", map[string]any{"projects": []string{"appsite00010", "appsite00020"}})
	if s, out := e.json(t, "GET", relBase+"1.2.0/previous-with-commits/", token, nil); s != 200 || out["version"] != "1.0.0" {
		t.Fatalf("overlap = %d %v", s, out)
	}
}

func TestReposStaysEmpty(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	e.json(t, "PUT", relBase+"1.0.0/", token, map[string]any{"commits": []any{commitPayload("ffff0001", "x")}})
	s, rows, _ := e.list(t, "/api/0/organizations/acme/repos/", token)
	if s != 200 || len(rows) != 0 {
		t.Fatalf("repos = %d %v", s, rows)
	}
}

func (e *env) setCommits(t *testing.T, token, version string, commits ...map[string]any) {
	t.Helper()
	if s, out := e.json(t, "PUT", relBase+version+"/", token, map[string]any{"commits": commits}); s != 200 {
		t.Fatalf("set commits of %s = %d %v", version, s, out)
	}
}

// commitText is what a token reads about the commits of a release.
func (e *env) commitText(t *testing.T, token, version string) string {
	t.Helper()
	var out []string
	for _, row := range e.commitsOf(t, token, version) {
		author, _ := row["author"].(map[string]any)
		out = append(out, fmt.Sprint(row["id"], " ", row["message"], " ", author["name"], " ", author["email"]))
	}
	return strings.Join(out, "; ")
}

// A release shows details of a commit only if they were sent to a release with the same
// projects. The ID and the repository are not enough.
func TestCommitDetailsStayWithTheirProjects(t *testing.T) {
	bare := func(sha string) map[string]any { return map[string]any{"id": sha, "repository": "acme/app"} }
	const full, empty = "abc1 secret plan Dev One dev1@example.com", "abc1   "
	setup := func(t *testing.T) (e *env, all, ten, twenty string) {
		e = newEnv(t, nil)
		all, ten, twenty = e.svc(t, e.owner, []string{Scope}, nil), e.svc(t, e.owner, []string{Scope}, []int32{10}), e.svc(t, e.owner, []string{Scope}, []int32{20})
		e.createRel(t, twenty, "theirs", nil)
		e.setCommits(t, twenty, "theirs", commitPayload("abc1", "secret plan", [2]string{"a.ts", "M"}))
		e.createRel(t, ten, "mine", nil)
		return e, all, ten, twenty
	}
	files := func(t *testing.T, e *env, version string) int {
		return e.countOf(t, `select count(*) from app_commit_files f join app_release_commits l on l.commit_id=f.commit_id join app_releases r on r.id=l.release_id where r.version=$1`, version)
	}
	check := func(t *testing.T, what, got, want string) {
		t.Helper()
		if strings.Join(strings.Fields(got), " ") != strings.Join(strings.Fields(want), " ") {
			t.Errorf("%s reads %q, want %q", what, got, want)
		}
	}

	t.Run("only the ID", func(t *testing.T) {
		e, _, ten, twenty := setup(t)
		e.setCommits(t, ten, "mine", bare("abc1"))
		check(t, "the other token", e.commitText(t, ten, "mine"), empty)
		if n := files(t, e, "mine"); n != 0 {
			t.Errorf("%d files of the other project", n)
		}
		check(t, "the owner", e.commitText(t, twenty, "theirs"), full)
		// Again, it is the same row and not one more for each upload.
		e.setCommits(t, ten, "mine", bare("abc1"))
		if n := e.countOf(t, `select count(*) from app_commits where sha='abc1'`); n != 2 {
			t.Errorf("%d rows, want 2", n)
		}
	})
	t.Run("another text", func(t *testing.T) {
		e, _, ten, twenty := setup(t)
		e.setCommits(t, ten, "mine", commitPayload("abc1", "my text"))
		check(t, "the other token", e.commitText(t, ten, "mine"), "abc1 my text Dev One dev1@example.com")
		check(t, "the owner", e.commitText(t, twenty, "theirs"), full)
	})
	t.Run("the same details", func(t *testing.T) {
		e, _, ten, twenty := setup(t)
		e.setCommits(t, ten, "mine", commitPayload("abc1", "secret plan", [2]string{"a.ts", "M"}))
		check(t, "the other token", e.commitText(t, ten, "mine"), full)
		check(t, "the owner", e.commitText(t, twenty, "theirs"), full)
		if n := e.countOf(t, `select count(*) from app_commits where sha='abc1'`); n != 2 {
			t.Errorf("%d rows for the commit in two projects, want 2", n)
		}
	})
	t.Run("the same text with other files", func(t *testing.T) {
		e, _, ten, _ := setup(t)
		e.setCommits(t, ten, "mine", commitPayload("abc1", "secret plan", [2]string{"b.ts", "A"}))
		if files(t, e, "mine") != 1 || files(t, e, "theirs") != 1 {
			t.Errorf("%d and %d files, want 1 and 1", files(t, e, "mine"), files(t, e, "theirs"))
		}
	})
	t.Run("a release of the whole organization", func(t *testing.T) {
		e, all, ten, _ := setup(t)
		e.createRel(t, all, "everyone", nil)
		e.mustExec(t, `update app_releases set site_ids='{}' where version='everyone'`)
		e.setCommits(t, all, "everyone", commitPayload("abc1", "secret plan", [2]string{"a.ts", "M"}))
		e.setCommits(t, ten, "mine", bare("abc1"))
		check(t, "the other token", e.commitText(t, ten, "mine"), empty)
	})
	t.Run("a shared release", func(t *testing.T) {
		e, _, ten, _ := setup(t)
		e.mustExec(t, `update app_releases set site_ids='{10,20}' where version='theirs'`)
		e.setCommits(t, ten, "mine", bare("abc1"))
		check(t, "the other token", e.commitText(t, ten, "mine"), empty)
	})
	t.Run("an own release", func(t *testing.T) {
		e, _, _, twenty := setup(t)
		e.createRel(t, twenty, "next", nil)
		e.setCommits(t, twenty, "next", bare("abc1"))
		check(t, "the owner", e.commitText(t, twenty, "next"), full)
	})
	t.Run("a key without a limit", func(t *testing.T) {
		e, all, ten, _ := setup(t)
		e.createRel(t, all, "later", map[string]any{"projects": []string{"appsite00010"}})
		e.setCommits(t, all, "later", bare("abc1"))
		check(t, "the token of the project", e.commitText(t, ten, "later"), empty)
	})
	t.Run("a release that got another project", func(t *testing.T) {
		e, all, ten, twenty := setup(t)
		e.mustExec(t, `update app_releases set site_ids='{20,10}' where version='theirs'`)
		check(t, "a key for both", e.commitText(t, all, "theirs"), full)
		e.setCommits(t, all, "theirs", commitPayload("abc1", "for both"))
		check(t, "a key for both", e.commitText(t, all, "theirs"), "abc1 for both Dev One dev1@example.com")
		e.setCommits(t, ten, "mine", bare("abc1"))
		check(t, "one of them", e.commitText(t, ten, "mine"), empty)
		e.createRel(t, twenty, "next", nil)
		e.setCommits(t, twenty, "next", bare("abc1"))
		check(t, "the first project", e.commitText(t, twenty, "next"), full)
	})
	t.Run("a row from before the upgrade", func(t *testing.T) {
		e, all, ten, twenty := setup(t)
		e.mustExec(t, `update app_commits set projects=null`)
		e.setCommits(t, ten, "mine", bare("abc1"))
		check(t, "the other token", e.commitText(t, ten, "mine"), empty)
		check(t, "the owner", e.commitText(t, twenty, "theirs"), full)
		e.setCommits(t, all, "theirs", commitPayload("abc1", "new text"))
		check(t, "the owner", e.commitText(t, twenty, "theirs"), "abc1 new text Dev One dev1@example.com")
		if n := e.countOf(t, `select count(*) from app_commits where projects is null and message='secret plan'`); n != 1 {
			t.Errorf("%d old rows, want 1 unchanged", n)
		}
	})
}

// A row that a release with more projects shows is not changed by uploads for the old set:
// the new project would get details that were never sent for it.
func TestCommitOfAReleaseThatGotAnotherProject(t *testing.T) {
	for _, first := range []int32{10, 20} { // the project of the first upload; the other one joins later
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			e := newEnv(t, nil)
			all, token := e.svc(t, e.owner, []string{Scope}, nil), e.svc(t, e.owner, []string{Scope}, []int32{first})
			details := func(version string) (text string) {
				t.Helper()
				if err := e.deps.Pool.QueryRow(context.Background(), `select concat_ws('|', c.message, coalesce(c.committed_at::date::text, '-'),
					(select string_agg(path, ',' order by path) from app_commit_files where commit_id=c.id))
					from app_release_commits l join app_commits c on c.id=l.commit_id join app_releases r on r.id=l.release_id where r.version=$1`, version).Scan(&text); err != nil {
					t.Fatal(err)
				}
				return text
			}
			short := commitPayload("abc1", "change", [2]string{"a.ts", "M"})
			delete(short, "timestamp")
			long := commitPayload("abc1", "change", [2]string{"a.ts", "M"}, [2]string{"later/b.ts", "A"})
			e.createRel(t, token, "joined", nil)
			e.setCommits(t, token, "joined", short)
			if s, out := e.json(t, "PUT", relBase+"joined/", all, map[string]any{"projects": []string{"appsite00010", "appsite00020"}}); s != 200 || len(out["projects"].([]any)) != 2 {
				t.Fatalf("add a project = %d %v", s, out)
			}
			e.createRel(t, token, "own", nil)
			e.setCommits(t, token, "own", long)
			for _, version := range []string{"joined", "own"} {
				if got := details(version); got != "change|-|a.ts" {
					t.Errorf("%s has %q after an upload for one project", version, got)
				}
			}
			// The release for both has its own row after its next upload, so the old one is free.
			e.setCommits(t, all, "joined", short)
			e.setCommits(t, token, "own", long)
			if got := details("joined"); got != "change|-|a.ts" {
				t.Errorf("the release for both has %q", got)
			}
			if got := details("own"); got != "change|2026-11-01|a.ts,later/b.ts" {
				t.Errorf("the release for one has %q", got)
			}
		})
	}
}

// A commit that is sent again with only its ID keeps the details that the release shows,
// also in a row from before the upgrade. Another release does not get them from there.
func TestCommitSentAgainWithOnlyItsID(t *testing.T) {
	for name, old := range map[string]string{"a row of the set": `select 1`, "a row without a set": `update app_commits set projects=null`} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			ten := e.svc(t, e.owner, []string{Scope}, []int32{10})
			e.createRel(t, ten, "1.0", nil)
			e.createRel(t, ten, "2.0", nil)
			e.setCommits(t, ten, "1.0", commitPayload("abc1", "change", [2]string{"a.ts", "M"}), commitPayload("abc2", "goes away"))
			e.mustExec(t, old)
			bare := func(sha string) map[string]any { return map[string]any{"id": sha, "repository": "acme/app"} }
			e.setCommits(t, ten, "1.0", bare("abc3"), bare("abc1"))
			if got := e.commitText(t, ten, "1.0"); got != "abc3   ; abc1 change Dev One dev1@example.com" {
				t.Errorf("commits = %q", got)
			}
			if n := e.countOf(t, `select count(*) from app_commit_files f join app_release_commits l on l.commit_id=f.commit_id`); n != 1 {
				t.Errorf("%d files, want 1", n)
			}
			if name == "a row without a set" {
				e.setCommits(t, ten, "2.0", bare("abc1"))
				if got := e.commitText(t, ten, "2.0"); got != "abc1   " {
					t.Errorf("another release has %q", got)
				}
			}
		})
	}
}

// What a limited token stored for a commit first has no part in what a wider key uploads
// for another project later, and does not get anything from it.
func TestCommitSentFirstByALimitedToken(t *testing.T) {
	first := map[string]map[string]any{
		"only the ID":         {"id": "abc1", "repository": "acme/app"},
		"a false text":        {"id": "abc1", "repository": "acme/app", "message": "FALSE"},
		"no files, same text": commitPayload("abc1", "secret plan"),
	}
	for name, sent := range first {
		for key, sites := range map[string][]int32{"organization key": nil, "key for both projects": {10, 20}} {
			for target, projects := range map[string][]string{"the other project": {"appsite00020"}, "both projects": {"appsite00010", "appsite00020"}} {
				t.Run(name+", "+key+", "+target, func(t *testing.T) {
					e := newEnv(t, nil)
					wide, ten := e.svc(t, e.owner, []string{Scope}, sites), e.svc(t, e.owner, []string{Scope}, []int32{10})
					e.createRel(t, ten, "mine", nil)
					e.setCommits(t, ten, "mine", sent)
					// The text, the date and the files, as a suspect commit has them too.
					details := func(version string, site int32) string {
						t.Helper()
						var text string
						if err := e.deps.Pool.QueryRow(context.Background(), `select concat_ws('|', c.message, c.author_name, coalesce(c.committed_at::date::text, '-'),
							(select string_agg(path, ',' order by path) from app_commit_files where commit_id=c.id))
							from app_release_commits l join app_commits c on c.id=l.commit_id where l.release_id = `+apprelease.SiteRow("$1", "$2", "$3::int"), e.owner.OrgID, version, site).Scan(&text); err != nil {
							t.Fatal(err)
						}
						return text
					}
					before, listed := details("mine", 10), fmt.Sprint(e.commitsOf(t, ten, "mine"))
					e.createRel(t, wide, "theirs", map[string]any{"projects": projects})
					e.setCommits(t, wide, "theirs", commitPayload("abc1", "secret plan", [2]string{"private/x.ts", "M"}))
					if got := details("mine", 10); got != before || strings.Contains(got, "x.ts") {
						t.Errorf("the token's commit changed from %q to %q", before, got)
					}
					if got := fmt.Sprint(e.commitsOf(t, ten, "mine")); got != listed {
						t.Errorf("the token reads %s, before %s", got, listed)
					}
					if got := details("theirs", 20); got != "secret plan|Dev One|2026-11-01|private/x.ts" {
						t.Errorf("the other project has %q", got)
					}
				})
			}
		}
	}
}

func TestProjectSet(t *testing.T) {
	many := make([]int32, 700)
	for i := range many {
		many[i] = int32(i + 1000)
	}
	for _, c := range []struct {
		sites []int32
		want  string
	}{{nil, "all"}, {[]int32{}, "all"}, {[]int32{20, 10, 20}, "10,20"}, {[]int32{7}, "7"}} {
		if got := projectSet(c.sites); got != c.want {
			t.Errorf("projectSet(%v) = %q, want %q", c.sites, got, c.want)
		}
	}
	if a, b := projectSet(many), projectSet(many[1:]); len(a) != 71 || a == b {
		t.Errorf("long sets = %q, %q", a, b)
	}
}

// Uploads of the same commits in other orders at the same time neither fail nor store a
// commit twice.
func TestParallelUploadsOfTheSameCommits(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	const uploads, commits = 6, 200
	var wg sync.WaitGroup
	for n := range uploads {
		e.createRel(t, token, fmt.Sprint("1.", n), nil)
	}
	for n := range uploads {
		list := make([]any, commits)
		for i := range list {
			at := i
			if n%2 == 1 {
				at = commits - 1 - i
			}
			list[i] = commitPayload(fmt.Sprintf("%08x", at), "change", [2]string{"b.ts", "M"}, [2]string{"a.ts", "M"})
		}
		wg.Go(func() {
			for range 5 {
				if s, out := e.json(t, "PUT", fmt.Sprint(relBase, "1.", n, "/"), token, map[string]any{"commits": list}); s != 200 || out["commitCount"] != float64(commits) {
					t.Errorf("upload %d = %d %v", n, s, out)
				}
			}
		})
	}
	wg.Wait()
	if n := e.countOf(t, `select count(*) from app_commits`); n != commits {
		t.Errorf("%d commit rows, want %d", n, commits)
	}
}
