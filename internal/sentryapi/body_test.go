package sentryapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"supermetry/internal/intakeshare"
)

func many(entry string, n int) []byte {
	return []byte("[" + strings.Repeat(entry+",", n-1) + entry + "]")
}

// What is kept of a list is limited while it is read, not only refused afterwards.
func TestListsAreLimitedWhileTheyAreRead(t *testing.T) {
	const entries = 1_000_000
	var commits commitList
	if err := json.Unmarshal(many("{}", entries), &commits); err != nil || len(commits) != maxCommitsPerPut+1 || cap(commits) > 2*maxCommitsPerPut {
		t.Errorf("commits: %d kept, room for %d, %v", len(commits), cap(commits), err)
	}
	var refs refList
	if err := json.Unmarshal(many("{}", entries), &refs); err != nil || len(refs) != maxRefsPerPut+1 || cap(refs) > 2*maxRefsPerPut {
		t.Errorf("refs: %d kept, room for %d, %v", len(refs), cap(refs), err)
	}
	for _, entry := range []string{`""`, "0"} {
		var projects projectList
		if err := json.Unmarshal(many(entry, entries), &projects); !errors.Is(err, errTooManyProjects) || len(projects) != maxProjects {
			t.Errorf("projects of %s: %d kept, %v", entry, len(projects), err)
		}
	}
	commits, refs = nil, nil
	if err := json.Unmarshal(many("0", entries), &commits); err == nil || len(commits) != 0 {
		t.Errorf("commits of 0: %d kept, %v", len(commits), err)
	}
	if err := json.Unmarshal(many("0", entries), &refs); err == nil || len(refs) != 0 {
		t.Errorf("refs of 0: %d kept, %v", len(refs), err)
	}
	var files patchSet
	if err := json.Unmarshal(many("0", entries), &files); err == nil || len(files) != 0 {
		t.Errorf("files of 0: %d kept, %v", len(files), err)
	}
	late := strings.Repeat("{},", maxPathsRead) + `{"path":"late"}]`
	if err := json.Unmarshal([]byte("["+late), &files); err != nil || len(files) != 0 {
		t.Errorf("a file after %d entries: %v, %v", maxPathsRead, files, err)
	}

	// All commits together. The last one here is over the limit of one commit.
	var set strings.Builder
	for i := range maxPathsPerCommit + 5 {
		fmt.Fprintf(&set, `{"path":"f%d"},`, i)
	}
	commit := `{"id":"abcd","patch_set":[` + strings.TrimSuffix(set.String(), ",") + `]}`
	if err := json.Unmarshal(many(commit, 150), &commits); err != nil || len(commits) != 150 {
		t.Fatalf("%d commits, %v", len(commits), err)
	}
	kept := 0
	for _, c := range commits {
		kept += len(c.PatchSet)
	}
	if kept < maxPathsPerPut || kept > maxPathsPerPut+maxPathsPerCommit {
		t.Errorf("%d files kept of all commits", kept)
	}
}

func TestEachElement(t *testing.T) {
	for _, list := range []string{
		`[]`, ` [ ] `, `[1]`, ` [ 1 , "a" ,null, true ] `, `["]","[",",","\"","\\","\\\"]"]`, `[[1,[2,"]"]],{"a":[1,{"b":"}"}],"c,":3},[]]`,
	} {
		var want []json.RawMessage
		if err := json.Unmarshal([]byte(list), &want); err != nil {
			t.Fatal(err)
		}
		var got []json.RawMessage
		if err := eachElement([]byte(list), func(e []byte) (bool, error) { got = append(got, e); return true, nil }); err != nil {
			t.Errorf("%s: %v", list, err)
		}
		if !slices.EqualFunc(got, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
			t.Errorf("%s = %s, want %s", list, got, want)
		}
	}
	calls := 0
	if err := eachElement([]byte(`[1,2,3]`), func([]byte) (bool, error) { calls++; return calls < 2, nil }); err != nil || calls != 2 {
		t.Errorf("%d calls, %v, want 2", calls, err)
	}
	for _, in := range []string{`{}`, `"[]"`, `1`} {
		if err := eachElement([]byte(in), nil); err == nil {
			t.Errorf("%s was taken for a list", in)
		}
	}
}

func TestReleaseWithTooManyEntries(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	for _, c := range []struct{ field, entry, detail string }{
		{"commits", "{}", "too many commits"}, {"commits", "0", "invalid JSON body"},
		{"refs", "{}", "too many refs"}, {"refs", "0", "invalid JSON body"},
		{"projects", `"x"`, "too many projects"}, {"projects", "0", "too many projects"},
	} {
		body := map[string]any{c.field: json.RawMessage(many(c.entry, 1_000_000))}
		if s, out := e.json(t, "PUT", relBase+"1.0.0/", token, body); s != 400 || out["detail"] != c.detail {
			t.Errorf("%s of %s = %d %v, want %q", c.field, c.entry, s, out, c.detail)
		}
	}
	if used, peak := e.h.large.Used(); used != 0 || peak != 1 {
		t.Errorf("places used now %d, at most %d, want 0 and 1", used, peak)
	}
}

// Only a large body needs a place, and it answers soon when all are taken.
func TestLargeReleaseBodiesTakePlaces(t *testing.T) {
	e := newEnv(t, nil)
	token := e.svc(t, e.owner, []string{Scope}, nil)
	e.createRel(t, token, "1.0.0", nil)
	large := map[string]any{"ref": "abc", "ignored": strings.Repeat("x", 2*largeBody)}
	put := func(body map[string]any, want int) {
		t.Helper()
		if s, out := e.json(t, "PUT", relBase+"1.0.0/", token, body); s != want {
			t.Fatalf("PUT = %d %v, want %d", s, out, want)
		}
	}
	put(large, http.StatusOK)
	var others []intakeshare.Client
	for i := range largeBodies {
		r := httptest.NewRequest(http.MethodPut, "/", nil)
		r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1000", i+1)
		client := intakeshare.ClientOf(r, nil, "other")
		if !e.h.large.Take(client, 1) {
			t.Fatalf("no place %d", i+1)
		}
		if e.h.large.Take(client, 1) {
			t.Fatal("one client got two places")
		}
		others = append(others, client)
	}
	put(large, http.StatusServiceUnavailable)
	put(map[string]any{"ref": "abc"}, http.StatusOK)
	e.h.large.Give(others[0], 1)
	put(large, http.StatusOK)
	e.h.large.Give(others[1], 1)
	if used, _ := e.h.large.Used(); used != 0 {
		t.Errorf("%d places are still taken", used)
	}
}

// readBody reads a body as a release PUT does, without a database.
func readBody(t *testing.T, h *Handler, r io.Reader) (releaseBody, bool, *httptest.ResponseRecorder) {
	t.Helper()
	var body releaseBody
	w := httptest.NewRecorder()
	ok := h.readRelease(w, httptest.NewRequest(http.MethodPut, "/", r), &call{orgID: 1}, &body)
	if used, _ := h.large.Used(); used != 0 {
		t.Errorf("%d places are still taken", used)
	}
	return body, ok, w
}

func TestReleaseBodyThatCannotBeRead(t *testing.T) {
	h := &Handler{large: intakeshare.New(largeBodies)}
	long := strings.Repeat("x", 2*largeBody)
	for name, c := range map[string]struct {
		body   io.Reader
		status int
		detail string
	}{
		"invalid UTF-8":       {strings.NewReader("{\"version\":\"\xff\"}"), 400, "invalid JSON body"},
		"large invalid UTF-8": {strings.NewReader(`{"ref":"` + strings.Repeat("\xff", 2*largeBody) + `"}`), 400, "invalid JSON body"},
		"slow":                {io.MultiReader(strings.NewReader(`{"ref":"`+long), iotest.ErrReader(os.ErrDeadlineExceeded)), 408, "the request body arrived too slowly"},
		"long project name":   {strings.NewReader(`{"projects":["` + long + `"]}`), 400, "a project name is too long"},
	} {
		_, ok, w := readBody(t, h, c.body)
		if ok || w.Code != c.status || !strings.Contains(w.Body.String(), c.detail) {
			t.Errorf("%s = %d %s, want %d %q", name, w.Code, w.Body, c.status, c.detail)
		}
	}
	if body, ok, w := readBody(t, h, strings.NewReader(`{"ref":"é😀"}`)); !ok || *body.Ref != "é😀" {
		t.Errorf("valid UTF-8 = %d %s", w.Code, w.Body)
	}
}

// Nothing of a long text stays in memory after the body is parsed.
func TestLongTextsOfAReleaseAreNotKept(t *testing.T) {
	const size = 4 << 20
	h := &Handler{large: intakeshare.New(largeBodies)}
	text, space := strings.Repeat("x", size), strings.Repeat(" ", size)
	for name, in := range map[string]string{
		"version":             `{"version":"` + text + `"}`,
		"message and authors": `{"commits":[{"id":"abcd","message":"` + text + `","author_name":"` + text + `","author_email":"` + text + `"}]}`,
		"commit ID":           `{"commits":[{"id":"abcd` + space + `"}]}`,
		"repository":          `{"commits":[{"id":"abcd","repository":"a` + space + `"}]}`,
		"refs":                `{"refs":[{"repository":"a` + space + `","commit":"abcd` + space + `","previousCommit":"abcd` + space + `"}]}`,
	} {
		used := func() uint64 {
			var m runtime.MemStats
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&m)
			return m.HeapAlloc
		}
		raw := bytes.NewReader([]byte(in))
		before := used()
		body, ok, w := readBody(t, h, raw)
		after := used()
		runtime.KeepAlive(raw)
		if !ok {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if after > before+size/4 {
			t.Errorf("%s: %d bytes are kept", name, after-before)
		}
		if body.Commits != nil {
			if out, msg := normalizeCommits(*body.Commits); msg != "" || out[0].ID != "abcd" {
				t.Errorf("%s: commits = %d, %s", name, len(out), msg)
			}
		}
		if body.Refs != nil {
			if out, msg := normalizeRefs(*body.Refs); msg != "" || out[0].Commit != "abcd" || out[0].Repository != "a" {
				t.Errorf("%s: refs = %d, %s", name, len(out), msg)
			}
		}
		runtime.KeepAlive(body)
	}
}

// The text after a space at the limit is not cut off without a word.
func TestLongIDsAndNamesAreRefused(t *testing.T) {
	h := &Handler{large: intakeshare.New(largeBodies)}
	sha, name := strings.Repeat("a", maxSHALen), strings.Repeat("n", maxRepoNameLen)
	for tail, refused := range map[string]bool{"": false, " ": false, " x": true, "x": true} {
		for _, c := range [][2]string{{sha + tail, "r"}, {"abcd", name + tail}} {
			in := fmt.Sprintf(`{"commits":[{"id":%q,"repository":%q}],"refs":[{"commit":%q,"repository":%q}]}`, c[0], c[1], c[0], c[1])
			body, ok, w := readBody(t, h, strings.NewReader(in))
			if !ok {
				t.Fatalf("%s: %d %s", in, w.Code, w.Body)
			}
			_, commit := normalizeCommits(*body.Commits)
			_, ref := normalizeRefs(*body.Refs)
			if (commit != "") != refused || (ref != "") != refused {
				t.Errorf("%q in %q: %q and %q, want refused = %t", c[0], c[1], commit, ref, refused)
			}
		}
	}
}

func TestClip(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{{"", 2, ""}, {"ab", 2, "ab"}, {"abc", 2, "ab"}, {"äöü", 2, "äö"}, {"äö", 2, "äö"}, {"a", 0, ""}} {
		if got := clip(c.in, c.n); got != c.want {
			t.Errorf("clip(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
