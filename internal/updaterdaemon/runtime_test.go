package updaterdaemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"supermetry/internal/updatedocker"
	"supermetry/internal/updatehelper"
)

func TestExecRunnerDoesNotUseShellAndBoundsOutput(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture uses Unix printf")
	}
	result, err := (ExecRunner{}).Run(context.Background(), "/usr/bin/printf", []string{"%s", "$(touch /tmp/should-not-exist)"}, updatehelper.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(result.Stdout) != "$(touch /tmp/should-not-exist)" {
		t.Fatalf("stdout = %q", result.Stdout)
	}
}

func TestLoadDescriptorRejectsWritableOrSymlinkedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	valid := []byte(`{"version":1,"mode":"binary","service_name":"supermetry.service","versions_dir":"/opt/supermetry/versions","current_link":"/opt/supermetry/current","compose_dir":"/opt/supermetry","compose_service":"supermetry","backup_dir":"/var/lib/supermetry-updater/backups","readiness_url":"http://127.0.0.1:8787/readyz","socket_group":"supermetry-updater"}`)
	path := filepath.Join(dir, "deployment.json")
	if err := os.WriteFile(path, valid, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDescriptor(path); err == nil {
		t.Fatal("writable descriptor accepted")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDescriptor(path); err != nil {
		t.Fatalf("valid descriptor: %v", err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDescriptor(link); err == nil {
		t.Fatal("symlink descriptor accepted")
	}
}

func TestParseVersionNormalizesReleaseOutput(t *testing.T) {
	for input, want := range map[string]string{
		"supermetry 1.2.3\n":  "v1.2.3",
		"supermetry v1.2.3\n": "v1.2.3",
		"supermetry dev\n":    "",
	} {
		if got := parseVersion([]byte(input)); got != want {
			t.Fatalf("parseVersion(%q)=%q, want %q", input, got, want)
		}
	}
}

type dockerOutput map[string]string // first Docker argument -> output

func (o dockerOutput) Run(_ context.Context, _ string, args []string, _ updatehelper.RunOptions) (updatehelper.RunResult, error) {
	return updatehelper.RunResult{Stdout: []byte(o[args[0]])}, nil
}

func TestContainer(t *testing.T) {
	started := time.Date(2026, 12, 23, 10, 0, 0, 5, time.UTC)
	for _, tt := range []struct {
		id, state string
		want      updatedocker.Container
		ok        bool
	}{
		{"abc\n", "true false 0 image@sha256:1 2026-12-23T10:00:00.000000005Z\n", updatedocker.Container{Image: "image@sha256:1", Running: true, Started: started}, true},
		{"abc\n", "true false 1 image 2026-12-23T10:00:00.000000005Z\n", updatedocker.Container{Image: "image", Running: true, Restarted: true, Started: started}, true},
		{"abc\n", "true true 0 image 2026-12-23T10:00:00.000000005Z\n", updatedocker.Container{Image: "image", Running: true, Restarted: true, Started: started}, true},
		{"abc\n", "false false 0 image 2026-12-23T10:00:00.000000005Z\n", updatedocker.Container{Image: "image", Started: started}, true},
		{"", "", updatedocker.Container{}, true},
		{"abc\ndef\n", "false false 0 left 2026-12-23T09:00:00Z True\ntrue true 3 image 2026-12-23T10:00:00.000000005Z False\n", updatedocker.Container{Image: "image", Running: true, Restarted: true, Started: started}, true},
		{"abc\n", "false false 0 left 2026-12-23T09:00:00Z True\n", updatedocker.Container{}, true},
		{"abc\ndef\n", "true false 0 image 2026-12-23T10:00:00Z False\nfalse false 0 image 2026-12-23T10:00:00Z False\n", updatedocker.Container{}, false},
		{"abc\n", "", updatedocker.Container{}, false},
	} {
		probe := &dockerProbe{runner: dockerOutput{"compose": tt.id, "inspect": tt.state}}
		if got, err := probe.Container(context.Background()); got != tt.want || (err == nil) != tt.ok {
			t.Errorf("container %q, state %q: %+v, %v", tt.id, tt.state, got, err)
		}
	}
}

func TestReadyTellsNoAnswerFromAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	if err := ready(context.Background(), server.Client(), server.URL); err == nil || errors.Is(err, updatedocker.ErrNoAnswer) {
		t.Errorf("HTTP 503: %v", err)
	}
	server.Close()
	if err := ready(context.Background(), server.Client(), server.URL); !errors.Is(err, updatedocker.ErrNoAnswer) {
		t.Errorf("closed port: %v", err)
	}
}
