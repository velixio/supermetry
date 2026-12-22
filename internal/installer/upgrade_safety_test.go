package installer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// backupsOf returns the content of every backup next to path.
func backupsOf(t *testing.T, path string) []string {
	t.Helper()
	names, err := filepath.Glob(path + ".bak*")
	if err != nil {
		t.Fatal(err)
	}
	var contents []string
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		contents = append(contents, string(data))
	}
	return contents
}

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func dockerCompose(version string) string {
	return string(RenderCompose(ComposeValues{Version: version, Image: "download", ListenHost: "127.0.0.1", Port: "8787"}))
}

func TestUpgradeNeverOverwritesABackup(t *testing.T) {
	dir, run := dockerUpgrade(t, operatorDockerEnv)
	path := filepath.Join(dir, ".env")
	writeTestFile(t, path+".bak", "the only copy of the original key\n")
	if output, err := run(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if got, _ := os.ReadFile(path + ".bak"); string(got) != "the only copy of the original key\n" {
		t.Fatalf("the operator's own backup was overwritten: %q", got)
	}
	if got := strings.Join(backupsOf(t, path), "|"); !strings.Contains(got, operatorDockerEnv) {
		t.Fatalf("no backup of the replaced file: %q", got)
	}
}

func TestTwoUpgradesKeepEveryEdit(t *testing.T) {
	dir, run := dockerUpgrade(t, operatorDockerEnv, "replace-compose")
	env, compose := filepath.Join(dir, ".env"), filepath.Join(dir, "docker-compose.yml")
	first := strings.Replace(dockerCompose("0.1.36"), "volumes:\n", "volumes: # first edit\n", 1)
	second := strings.Replace(dockerCompose("0.1.37"), "volumes:\n", "volumes: # second edit\n", 1)
	for _, edited := range []string{first, second} {
		writeTestFile(t, compose, edited)
		output, err := run()
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		if !strings.Contains(output, "changes made to it by hand are not carried over") {
			t.Errorf("no warning that edits are dropped:\n%s", output)
		}
	}
	if got := strings.Join(backupsOf(t, compose), "|"); !strings.Contains(got, "first edit") || !strings.Contains(got, "second edit") {
		t.Fatalf("an edited Compose file was lost; backups: %q", got)
	}
	if got := backupsOf(t, env); len(got) != 1 || got[0] != operatorDockerEnv {
		t.Fatalf("settings backups = %q, want one: the second upgrade changed nothing", got)
	}
}

func TestMissingSettingsOfUsedInstallStop(t *testing.T) {
	t.Run("docker compose file", func(t *testing.T) {
		dir, run := dockerUpgrade(t, "")
		if err := os.Remove(filepath.Join(dir, ".env")); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "docker-compose.yml"), dockerCompose("0.1.37"))
		writeTestFile(t, filepath.Join(dir, ".env.old"), operatorDockerEnv)
		output, err := run()
		if err == nil || !strings.Contains(err.Error(), "Nothing was changed") || !strings.Contains(err.Error(), filepath.Join(dir, ".env.old")) {
			t.Fatalf("error = %v, want a stop that names the old copy\n%s", err, output)
		}
		if _, statErr := os.Stat(filepath.Join(dir, ".env")); statErr == nil {
			t.Fatal("new secrets were generated")
		}
		if strings.Contains(output+err.Error(), oldSecret) {
			t.Fatal("the key was printed")
		}
	})
	for _, sign := range []string{"/etc/systemd/system/supermetry.service", "/opt/supermetry/current"} {
		for _, root := range []bool{true, false} {
			t.Run(sign, func(t *testing.T) {
				host := newFakeHost()
				host.files[sign] = []byte("installed")
				host.runOut["systemctl show supermetry --property=MainPID --value"] = []byte("4242\n")
				before := maps.Clone(host.files)
				err := host.install(t, root, "", upgradeOptions())
				output := host.output.String()
				if err != nil {
					output += err.Error()
				}
				if err == nil || !strings.Contains(output, "Nothing was changed") || !strings.Contains(output, "/proc/4242/environ") {
					t.Fatalf("error = %v, want a stop that names the running process\n%s", err, output)
				}
				if !maps.EqualFunc(before, host.files, bytes.Equal) {
					t.Fatal("files were changed")
				}
			})
		}
	}
}

// interruptedRunner is a sudo that never gets past its password prompt.
type interruptedRunner struct {
	t    *testing.T
	temp string
}

func (r interruptedRunner) Run(_ context.Context, name string, _ ...string) ([]byte, error) {
	if name != "sudo" {
		return nil, nil
	}
	left, err := os.ReadDir(r.temp)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(left) != 0 {
		r.t.Errorf("the plan is on disk while sudo waits for a password: %v", left)
	}
	return nil, errors.New("signal: interrupt")
}

func (r interruptedRunner) RunAttached(ctx context.Context, _ io.Reader, _ io.Writer, name string, args ...string) error {
	_, err := r.Run(ctx, name, args...)
	return err
}

func TestInterruptedHandoffLeavesNoPlan(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	host := newFakeHost()
	sys := host.system(false)
	sys.WriteFile = writeFile
	sys.Runner = interruptedRunner{t, temp}
	if err := Run(context.Background(), upgradeOptions(), NewPrompter(strings.NewReader(""), &host.output), sys); err == nil {
		t.Fatal("an interrupted handoff reported success")
	}
}

func TestInlineCommentInKeptURL(t *testing.T) {
	t.Run("docker reads it like Compose", func(t *testing.T) {
		env := strings.Replace(operatorDockerEnv, "https://old.example.com", "https://old.example.com # office", 1)
		dir, _ := dockerUpgrade(t, env)
		var output bytes.Buffer
		sys := System{
			GOOS: "linux", IsRoot: true, Runner: &fakeRunner{}, LookPath: allCommands,
			Ready: func(context.Context, string, time.Duration) error { return nil },
		}
		opts := Options{Mode: "docker", Listen: "127.0.0.1:8787", Proxy: "none", Image: "download", Dir: dir, Version: "0.1.38"}
		if err := Run(context.Background(), opts, NewPrompter(strings.NewReader("\ny\n"), &output), sys); err != nil {
			t.Fatalf("%v\n%s", err, output.String())
		}
		if !strings.Contains(output.String(), "with https://old.example.com/setup?token=") {
			t.Errorf("the comment became part of the URL:\n%s", output.String())
		}
		if got, _ := os.ReadFile(filepath.Join(dir, ".env")); string(got) != env {
			t.Errorf("settings = %s", got)
		}
	})
	for _, bad := range []string{"https://old.example.com # office", "http://%zz", "old.example.com"} {
		t.Run("systemd stops before changes: "+bad, func(t *testing.T) {
			host := newFakeHost()
			host.files[linuxEnvFile] = []byte(strings.Replace(operatorEnv, "https://old.example.com", bad, 1))
			host.rootOnly[linuxEnvFile] = true
			before := maps.Clone(host.files)
			opts := upgradeOptions()
			opts.Yes, opts.BaseURL, opts.Proxy = false, "", "nginx"
			err := host.install(t, false, "\n\ny\n", opts)
			if err == nil || !strings.Contains(host.output.String(), "Nothing was changed") || !strings.Contains(host.output.String(), "SUPERMETRY_BASE_URL") {
				t.Fatalf("error = %v, want a stop that names the setting\n%s", err, host.output.String())
			}
			if !maps.EqualFunc(before, host.files, bytes.Equal) {
				t.Fatal("files were changed")
			}
		})
	}
}

func TestLANListenAddressStopsBeforeChanges(t *testing.T) {
	want := []string{"192.168.1.5:8787", "127.0.0.1", "0.0.0.0", "every network interface", "firewall", "Nothing was changed"}
	check := func(t *testing.T, err error, output string) {
		t.Helper()
		if err == nil {
			t.Fatal("a LAN address was accepted")
		}
		for _, text := range want {
			if !strings.Contains(output+err.Error(), text) {
				t.Errorf("message missing %q: %v\n%s", text, err, output)
			}
		}
	}
	t.Run("binary", func(t *testing.T) {
		host := newFakeHost()
		host.files[linuxEnvFile] = []byte(strings.Replace(operatorEnv, "0.0.0.0:9000", "192.168.1.5:8787", 1))
		host.rootOnly[linuxEnvFile] = true
		before := maps.Clone(host.files)
		check(t, host.install(t, false, "", upgradeOptions()), host.output.String())
		if !maps.EqualFunc(before, host.files, bytes.Equal) {
			t.Fatal("files were changed")
		}
	})
	for _, dir := range []string{"/opt/supermetry", "/srv/supermetry"} {
		t.Run("docker "+dir, func(t *testing.T) {
			host := newFakeHost()
			host.files[dir+"/.env"] = []byte(operatorDockerEnv)
			host.files[dir+"/docker-compose.yml"] = []byte(strings.Replace(dockerCompose("0.1.37"), "127.0.0.1:8787", "192.168.1.5:8787", 1))
			before := maps.Clone(host.files)
			opts := upgradeOptions()
			opts.Mode, opts.Dir = "docker", dir
			check(t, host.install(t, true, "", opts), host.output.String())
			if !maps.EqualFunc(before, host.files, bytes.Equal) {
				t.Fatal("files were changed")
			}
		})
	}
}
