package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func deploymentText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHelmRelease(t *testing.T) {
	version := regexp.MustCompile(`(?m)^## v([0-9]+\.[0-9]+\.[0-9]+)(?: |$)`).FindStringSubmatch(deploymentText(t, "CHANGELOG.md"))
	if version == nil {
		t.Fatal("no release heading")
	}
	for file, pattern := range map[string]string{
		"Chart.yaml": `(?m)^appVersion: "?([^"\s]+)"?$`,
		"README.md":  `(?m)^helm upgrade .* --set image\.tag=(\S+)`,
	} {
		match := regexp.MustCompile(pattern).FindStringSubmatch(deploymentText(t, "deploy/helm/supermetry/"+file))
		if match == nil || match[1] != version[1] {
			t.Errorf("%s: got %v, want Supermetry %s", file, match, version[1])
		}
	}
}

func TestDockerBackupInstructions(t *testing.T) {
	var script string
	for _, block := range strings.Split(deploymentText(t, "deploy/README.md"), "```sh\n") {
		body, _, _ := strings.Cut(block, "```")
		if strings.Contains(body, "docker compose exec supermetry /supermetry backup --out") {
			script = body
			break
		}
	}
	if script == "" {
		t.Fatal("missing Docker backup instructions")
	}
	for _, tt := range []struct{ fail, calls string }{
		{"backup", "backup"}, {"cp", "backup cp"}, {"", "backup cp rm"},
	} {
		cmd := exec.Command("sh", "-c", `
docker() {
  case "$2" in
    exec) if [ "$4" = /supermetry ]; then action=$5; else action=$4; fi ;;
    cp) action=cp ;;
    *) exit 2 ;;
  esac
  echo "$action"
  [ "$action" != "$FAIL" ]
}
`+script)
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "FAIL="+tt.fail)
		out, err := cmd.CombinedOutput()
		if (err != nil) != (tt.fail != "") || strings.Join(strings.Fields(string(out)), " ") != tt.calls {
			t.Errorf("failure at %q: got %s (%v), want %s", tt.fail, out, err, tt.calls)
		}
	}
}

func TestReplayVisibilityDefault(t *testing.T) {
	guide := strings.Join(strings.Fields(deploymentText(t, "deploy/README.md")), " ")
	if !strings.Contains(guide, "Session replay stays visible until an administrator hides it, even when recording is off.") {
		t.Fatal("deployment guide must explain the default visibility of session replay")
	}
}
