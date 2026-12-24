package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What git write-tree prints for releaseSource. a.txt sorts before a/, because
// Git compares the name of a folder with its slash.
const releaseTree = "d479a4e5a3103fc8dc139a1f1133beb64c8d64a9"

func releaseSource() []tar.Header {
	return []tar.Header{
		{Name: "go.mod", Mode: 0o664, Linkname: "module"},
		{Name: "a/x", Mode: 0o664, Linkname: "2"},
		{Name: "a.txt", Mode: 0o664, Linkname: "1"},
		{Name: "run.sh", Mode: 0o775, Linkname: "#!/bin/sh\n"},
		{Name: "docs/", Mode: 0o775, Typeflag: tar.TypeDir},
		{Name: "docs/link", Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: "deep/n.md"},
		{Name: "docs/deep/n.md", Mode: 0o664, Linkname: "é"},
	}
}

// packSource packs files as GitHub does. The content of a file is in Linkname.
func packSource(t *testing.T, files []tar.Header) []byte {
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for _, header := range files {
		content := ""
		if header.Typeflag == 0 {
			header.Typeflag, content, header.Linkname = tar.TypeReg, header.Linkname, ""
			header.Size = int64(len(content))
		}
		header.Name = "supermetry-1.2.3/" + header.Name
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func serveSource(archive []byte) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(archive))}, nil
	})}
}

func TestSourceOfAReleaseIsAccepted(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "new")
	if err := fetchDockerBuildSource(t.Context(), serveSource(packSource(t, releaseSource())), Options{Dir: dir, Version: "1.2.3"}, releaseTree); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "src", "docs", "link")); err != nil || string(got) != "é" {
		t.Fatalf("docs/link = %q, %v", got, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("left behind: %v, %v", entries, err)
	}
}

func TestAnotherSourceIsRefusedAndTheOldOneStays(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func([]tar.Header) []tar.Header{
		"content":        func(f []tar.Header) []tar.Header { f[0].Linkname = "Module"; return f },
		"name":           func(f []tar.Header) []tar.Header { f[0].Name = "go.sum"; return f },
		"runnable":       func(f []tar.Header) []tar.Header { f[0].Mode = 0o775; return f },
		"link":           func(f []tar.Header) []tar.Header { f[5].Linkname = "deep/m.md"; return f },
		"one more":       func(f []tar.Header) []tar.Header { return append(f, tar.Header{Name: "b", Mode: 0o664}) },
		"one less":       func(f []tar.Header) []tar.Header { return f[1:] },
		"twice":          func(f []tar.Header) []tar.Header { return append([]tar.Header{{Name: "go.mod", Mode: 0o664}}, f...) },
		"through a link": func(f []tar.Header) []tar.Header { return append(f, tar.Header{Name: "docs/link/x", Mode: 0o664}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			old := filepath.Join(dir, "src", "old")
			if err := errors.Join(os.Mkdir(filepath.Dir(old), 0o755), os.WriteFile(old, []byte("old"), 0o644)); err != nil {
				t.Fatal(err)
			}
			err := fetchDockerBuildSource(t.Context(), serveSource(packSource(t, change(releaseSource()))), Options{Dir: dir, Version: "1.2.3"}, releaseTree)
			if err == nil {
				t.Fatal("the source was accepted")
			}
			if (name == "content" || name == "runnable") && (!errors.Is(err, errSourceChanged) || !strings.Contains(err.Error(), "Nothing was changed")) {
				t.Errorf("err = %v", err)
			}
			if _, err := os.Stat(old); err != nil {
				t.Errorf("the old source is gone: %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Errorf("left behind: %v, %v", entries, err)
			}
		})
	}
}

func TestTheSourceIsAskedForAgain(t *testing.T) {
	t.Parallel()
	good := serveSource(packSource(t, releaseSource())).Transport
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if requests++; requests == 1 {
			return &http.Response{StatusCode: http.StatusBadGateway, Body: http.NoBody}, nil
		}
		return good.RoundTrip(request)
	})}
	if err := fetchDockerBuildSource(t.Context(), client, Options{Dir: t.TempDir(), Version: "1.2.3"}, releaseTree); err != nil || requests != 2 {
		t.Fatalf("err = %v after %d requests", err, requests)
	}
}

// A release can check its own source only. Other builds say so and go on.
func TestTheInstallerSaysWhetherTheSourceWasChecked(t *testing.T) {
	for name, test := range map[string]struct {
		release, tree, version string
		checked                bool
	}{
		"own version":     {"1.2.3", releaseTree, "v1.2.3", true},
		"another version": {"1.2.3", releaseTree, "1.2.4", false},
		"unreleased code": {"1.2.3", releaseTree, "latest", false},
		"a fork":          {"1.2.3", "", "1.2.3", false},
	} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			got := "not called"
			sys := System{
				LookPath: allCommands, Runner: &fakeRunner{}, GOOS: "darwin", ReplaceFile: noReplace,
				WriteFile: func(string, []byte, os.FileMode) error { return nil },
				Ready:     func(context.Context, string, time.Duration) error { return nil },
				Release:   test.release, SourceTree: test.tree,
				PrepareSource: func(_ context.Context, _ Options, tree string) error { got = tree; return nil },
			}
			opts := Options{Mode: "docker", BaseURL: "https://analytics.supermetry.com", Listen: "127.0.0.1:8787", Proxy: "none", Image: "build", Dir: "/srv/supermetry", Version: test.version, Yes: true}
			if err := Run(t.Context(), opts, NewPrompter(strings.NewReader(""), &output), sys); err != nil {
				t.Fatal(err)
			}
			want := ""
			if test.checked {
				want = releaseTree
			}
			if got != want || strings.Contains(output.String(), "was not checked") == test.checked {
				t.Fatalf("tree = %q, want %q; output:\n%s", got, want, output.String())
			}
		})
	}
}

// lastRead calls then when everything was read.
type lastRead struct {
	io.Reader
	then func()
}

func (r lastRead) Read(buffer []byte) (int, error) {
	n, err := r.Reader.Read(buffer)
	if err == io.EOF {
		r.then()
	}
	return n, err
}

func TestAStopAfterTheDownloadEndsTheInstaller(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(lastRead{bytes.NewReader(packSource(t, releaseSource())), stop})}, nil
	})}
	if err := fetchDockerBuildSource(ctx, client, Options{Dir: t.TempDir(), Version: "1.2.3"}, releaseTree); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the stop", err)
	}
}

func TestTheInstallerNamesFoldersLeftBehind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	left := filepath.Join(dir, ".src-1.old")
	if err := errors.Join(os.Mkdir(left, 0o755), os.Mkdir(filepath.Join(dir, "src"), 0o755)); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	sys := System{
		LookPath: allCommands, Runner: &fakeRunner{}, GOOS: "darwin", ReplaceFile: noReplace,
		WriteFile:     func(string, []byte, os.FileMode) error { return nil },
		Ready:         func(context.Context, string, time.Duration) error { return nil },
		PrepareSource: func(context.Context, Options, string) error { return nil },
	}
	opts := Options{Mode: "docker", BaseURL: "https://analytics.supermetry.com", Listen: "127.0.0.1:8787", Proxy: "none", Image: "build", Dir: dir, Version: "1.2.3", Yes: true}
	if err := Run(t.Context(), opts, NewPrompter(strings.NewReader(""), &output), sys); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "\n  "+left+"\n") {
		t.Errorf("the folder is not named:\n%s", output.String())
	}
	if _, err := os.Stat(left); err != nil {
		t.Error(err)
	}
}

func TestAFailedSwapKeepsTheOldSource(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	current := filepath.Join(dir, "src")
	if err := errors.Join(os.Mkdir(current, 0o755), os.WriteFile(filepath.Join(current, "old"), nil, 0o644)); err != nil {
		t.Fatal(err)
	}
	if err := swapFolder(filepath.Join(dir, "missing"), current); err == nil || !strings.Contains(err.Error(), "still there") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(current, "old")); err != nil {
		t.Fatal(err)
	}
}

// Settings such as export-ignore in a .gitattributes would make the archive
// differ from the tag, and then every installer of a release refuses the source.
func TestTheArchiveOfThisRepositoryHasTheHashOfItsTree(t *testing.T) {
	t.Parallel()
	git := func(args ...string) []byte {
		output, err := exec.CommandContext(t.Context(), "git", args...).Output()
		if err != nil {
			if os.Getenv("CI") == "" {
				t.Skipf("no Git repository here: %v", err)
			}
			t.Fatalf("git %s: %v", args[0], err)
		}
		return output
	}
	root := strings.TrimSpace(string(git("rev-parse", "--show-toplevel")))
	want := strings.TrimSpace(string(git("rev-parse", "HEAD^{tree}")))
	got, err := extractSourceArchive(bytes.NewReader(git("-C", root, "archive", "--format=tar.gz", "--prefix=supermetry-1.2.3/", "HEAD")), t.TempDir())
	if err != nil || got != want {
		t.Fatalf("the archive has the hash %s, the tree %s (%v)", got, want, err)
	}
}
