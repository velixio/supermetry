package installer

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"supermetry/internal/updatehelper"
)

func TestLostSecretsNameEveryPlaceToLook(t *testing.T) {
	t.Run("running service", func(t *testing.T) {
		host := newFakeHost()
		host.runOut["systemctl show supermetry --property=MainPID --value"] = []byte("4242\n")
		err := host.install(t, true, "", upgradeOptions())
		if err == nil || !strings.Contains(err.Error(), "sudo cat /proc/4242/environ") || !strings.Contains(err.Error(), "Do not stop") {
			t.Fatalf("error = %v", err)
		}
		if len(host.files) != 0 || slices.Contains(host.calls, "systemctl restart supermetry") {
			t.Fatalf("something was changed: %v", host.calls)
		}
	})
	const list = "docker ps --all --filter label=com.docker.compose.project=supermetry --format {{.Names}}"
	const volumes = "docker volume ls --filter label=com.docker.compose.project=supermetry --format {{.Name}}"
	for call, want := range map[string]string{list: "sudo docker inspect --format", volumes: "volume left-over"} {
		t.Run(call, func(t *testing.T) {
			host := newFakeHost()
			host.runOut[call] = []byte("left-over\n")
			opts := upgradeOptions()
			opts.Mode = "docker"
			err := host.install(t, true, "", opts)
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), keyPostgresPassword) {
				t.Fatalf("error = %v, want %q", err, want)
			}
			if len(host.files) != 0 {
				t.Fatal("files were written")
			}
		})
	}
	t.Run("accounts in the database", func(t *testing.T) {
		host := newFakeHost()
		sys := host.system(true)
		sys.AdminExists = func(context.Context, string) (bool, error) { return true, nil }
		err := Run(context.Background(), upgradeOptions(), NewPrompter(strings.NewReader(""), &host.output), sys)
		if err == nil || !strings.Contains(err.Error(), "accounts in the database") || len(host.files) != 0 {
			t.Fatalf("error = %v, files = %d", err, len(host.files))
		}
		// The key of an adopted .env belongs to that database.
		opts := upgradeOptions()
		opts.adoptedSecret = oldSecret
		if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &host.output), sys); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(host.files[linuxEnvFile]), oldSecret) {
			t.Fatal("the adopted key was not used")
		}
	})
}

func TestFailedStartNamesWhatWasReplaced(t *testing.T) {
	installedAt := func(day int) *fstest.MapFile {
		return &fstest.MapFile{ModTime: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)}
	}
	for _, tt := range []struct {
		name, current, want string
		versions            fstest.MapFS
	}{
		{"upgrade", "0.1.37", "Previous version: 0.1.37\n", nil},
		{"retry", "0.1.38", "Another version on this machine: 0.1.9 (the installer cannot tell which version ran before)\n", fstest.MapFS{
			"0.1.38/supermetry": installedAt(9), "0.1.9/supermetry": installedAt(8), "0.1.10/supermetry": installedAt(7), "0.1.39/partial": installedAt(10),
		}},
		{"retry of the only version", "0.1.38", "", fstest.MapFS{"0.1.38/supermetry": installedAt(9)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := newFakeHost()
			host.files[linuxEnvFile] = []byte(operatorEnv)
			host.current, host.versions, host.ready = tt.current, tt.versions, errors.New("not ready")
			if err := host.install(t, false, "", upgradeOptions()); err == nil {
				t.Fatal("no error")
			}
			got := host.output.String()
			for _, want := range []string{tt.want, "may still be migrating", "curl http://127.0.0.1:9000/readyz", "sudo journalctl -u supermetry -f", "Previous settings: " + linuxEnvFile + ".bak-test"} {
				if !strings.Contains(got, want) {
					t.Errorf("output missing %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "Previous version") != (tt.name == "upgrade") || strings.Contains(got, "restore a database backup made before") != (tt.want != "") {
				t.Errorf("wrong claim about the previous version:\n%s", got)
			}
			for _, part := range []string{"into a new, empty database", "Do not restore it over the upgraded database", "deploy/README.md#go-back-to-the-previous-version"} {
				if strings.Contains(got, part) != (tt.want != "") {
					t.Errorf("wrong advice for going back, %q:\n%s", part, got)
				}
			}
			if strings.Contains(strings.ToLower(got), "safe") {
				t.Errorf("output judges whether going back is safe:\n%s", got)
			}
		})
	}
}

func TestDockerFailedStartNamesPreviousImage(t *testing.T) {
	const images = "docker image ls --digests --format {{.Tag}} {{.Digest}} ghcr.io/velixio/supermetry"
	for _, tt := range []struct{ name, installed, images, want string }{
		{"upgrade", "0.1.37", "", "ghcr.io/velixio/supermetry:0.1.37"},
		{"retry", "0.1.38", "0.1.38 sha256:c\nlatest sha256:c\n0.1.37 sha256:b\n0.1.36 sha256:a\n", "ghcr.io/velixio/supermetry:0.1.37"},
		{"retry after a dashboard update", "0.1.38", "0.1.38 sha256:c\n<none> sha256:b\n", "ghcr.io/velixio/supermetry@sha256:b"},
		{"retry of the only image", "0.1.38", "0.1.38 sha256:c\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, ".env"), operatorDockerEnv)
			writeTestFile(t, filepath.Join(dir, "docker-compose.yml"), dockerCompose(tt.installed))
			var output bytes.Buffer
			sys := System{
				GOOS: "linux", IsRoot: true, LookPath: allCommands,
				Runner: &fakeRunner{outputs: map[string][]byte{images: []byte(tt.images)}},
				Ready:  func(context.Context, string, time.Duration) error { return errors.New("not ready") },
			}
			opts := upgradeOptions()
			opts.Mode, opts.Dir = "docker", dir
			if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &output), sys); err == nil {
				t.Fatal("no error")
			}
			got := output.String()
			for _, want := range []string{"may still be migrating", "curl http://127.0.0.1:8787/readyz", " logs --follow supermetry", "Previous settings: " + filepath.Join(dir, ".env.bak-")} {
				if !strings.Contains(got, want) {
					t.Errorf("output missing %q:\n%s", want, got)
				}
			}
			label := "Another version on this machine: "
			if tt.name == "upgrade" {
				label = "Previous version: "
			}
			if tt.want != "" && !strings.Contains(got, label+tt.want) || strings.Contains(got, "Previous version") != (tt.name == "upgrade") {
				t.Errorf("want %q%q:\n%s", label, tt.want, got)
			}
			if strings.Contains(got, "by hand") || len(backupsOf(t, filepath.Join(dir, "docker-compose.yml"))) != 0 {
				t.Errorf("an unedited Compose file was treated as edited:\n%s", got)
			}
		})
	}
}

func TestEditDuringInstallSurvives(t *testing.T) {
	for _, name := range []string{".env", "docker-compose.yml"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, filepath.Join(dir, ".env"), operatorDockerEnv)
			writeTestFile(t, filepath.Join(dir, "docker-compose.yml"), dockerCompose("0.1.37"))
			edited := "# saved in an editor during the download\n"
			runner := &fakeRunner{onRun: func(call string) {
				if strings.HasPrefix(call, "docker pull") {
					writeTestFile(t, filepath.Join(dir, name), edited)
				}
			}}
			sys := System{GOOS: "linux", IsRoot: true, LookPath: allCommands, Runner: runner}
			opts := upgradeOptions()
			opts.Mode, opts.Dir = "docker", dir
			err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &bytes.Buffer{}), sys)
			if err == nil || !strings.Contains(err.Error(), "was changed while the installer was running") {
				t.Fatalf("error = %v", err)
			}
			if got, _ := os.ReadFile(filepath.Join(dir, name)); string(got) != edited {
				t.Fatalf("the edit was lost: %q", got)
			}
		})
	}
}

func TestReplaceFileChecksContentAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	writeTestFile(t, path, "edited\n")
	if _, err := replaceFile(path, []byte("read earlier\n"), []byte("new\n"), true); err == nil {
		t.Fatal("an edit was overwritten")
	}
	if got, _ := os.ReadFile(path); string(got) != "edited\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestDashboardUpdateStopsInstaller(t *testing.T) {
	host := newFakeHost()
	host.files[linuxEnvFile] = []byte(operatorEnv)
	host.updating = []string{"0.1.39"}
	before := maps.Clone(host.files)
	err := host.install(t, true, "", upgradeOptions())
	if err == nil || !strings.Contains(err.Error(), "dashboard update to 0.1.39") || !maps.EqualFunc(before, host.files, bytes.Equal) {
		t.Fatalf("error = %v", err)
	}
	// One that starts later is not interrupted by restarting its helper.
	host.updating = []string{"", "0.1.39"}
	if err := host.install(t, true, "", upgradeOptions()); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(host.calls, "systemctl try-restart supermetry-updater.service") || !strings.Contains(host.output.String(), "was not restarted") {
		t.Fatalf("the helper was restarted during an update: %v", host.calls)
	}
	host.calls = nil
	if err := host.install(t, true, "", upgradeOptions()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(host.calls, "systemctl try-restart supermetry-updater.service") {
		t.Fatal("an idle helper keeps the old version")
	}
}

func TestActiveUpdateReadsHelperJobs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "jobs")
	check := func(want string) {
		t.Helper()
		if got, err := activeUpdate(dir); err != nil || got != want {
			t.Fatalf("activeUpdate() = %q, %v, want %q", got, err, want)
		}
	}
	check("")
	store := updatehelper.NewFileStore(dir)
	job := updatehelper.Job{ID: "12", TargetVersion: "v0.1.39", State: updatehelper.StateComplete}
	if err := store.Save(job); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, job.ID+".receipt.json"), `{"job_id":"x","target_version":"v0.1.39"}`)
	check("")
	job.State = updatehelper.StateBackup
	if err := store.Save(job); err != nil {
		t.Fatal(err)
	}
	check("v0.1.39")
}

func TestCutOffPlanChangesNothing(t *testing.T) {
	host := newFakeHost()
	err := Run(context.Background(), Options{Apply: "-"}, NewPrompter(strings.NewReader(`{"options":{"Mode":"binary"`), &host.output), host.system(true))
	if err == nil || len(host.files) != 0 || len(host.calls) != 0 {
		t.Fatalf("error = %v, calls = %v", err, host.calls)
	}
}

func TestSaveBackupNeverReusesAName(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	mode := func(file *os.File) error { return file.Chmod(0o600) }
	names := map[string]bool{}
	for _, content := range []string{"one", "two", "three", "one"} {
		name, err := saveBackup(path, []byte(content), mode)
		if err != nil {
			t.Fatal(err)
		}
		names[name] = true
		if got, _ := os.ReadFile(name); string(got) != content {
			t.Fatalf("%s = %q, want %q", name, got, content)
		}
	}
	if len(names) != 3 || len(backupsOf(t, path)) != 3 {
		t.Fatalf("backups = %v, want one per distinct content", names)
	}
}

func TestValuesPerReader(t *testing.T) {
	for _, tt := range []struct {
		name           string
		reader         dialect
		line           string
		value, comment string
		fails          bool
	}{
		{"compose comment", composeDialect, `A=x # note`, "x", " # note", false},
		{"compose quoted comment", composeDialect, `A="x # y" # note`, "x # y", " # note", false},
		{"hash without space", composeDialect, `A=x#y`, "x#y", "", false},
		{"compose backslash", composeDialect, `A=C:\data\`, `C:\data\`, "", false},
		{"dotenv backslash", dotenvDialect, `A=C:\data\`, `C:\data\`, "", false},
		{"systemd backslash", systemdDialect, `A=C:\data\`, "", "", true},
		{"systemd open quote", systemdDialect, `A="x`, "", "", true},
		{"dotenv open quote", dotenvDialect, `A="x`, `"x`, "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, err := loadSettings("x.env", tt.reader, func(string) ([]byte, error) { return []byte(tt.line), nil })
			if (err != nil) != tt.fails {
				t.Fatalf("error = %v", err)
			}
			if !tt.fails && (file.lines[0].value != tt.value || file.lines[0].comment != tt.comment) {
				t.Fatalf("line = %+v", file.lines[0])
			}
		})
	}
	file, err := loadSettings("x.env", composeDialect, func(string) ([]byte, error) { return []byte("A=x # note\n"), nil })
	if err != nil {
		t.Fatal(err)
	}
	if merged, _ := file.merge([]setting{{"A", "y", true}}); string(merged.data) != "A=y # note\n" {
		t.Fatalf("merged = %q", merged.data)
	}
}

func TestComposeListenAndEdited(t *testing.T) {
	for line, want := range map[string]string{
		`"127.0.0.1:8787:8787"`: "127.0.0.1:8787",
		`"[::]:9000:8787"`:      "[::]:9000",
		`"8080:8787"`:           "0.0.0.0:8080",
		`8080:8787`:             "0.0.0.0:8080",
		`"127.0.0.1:1:9999"`:    "",
	} {
		if got := composeListen([]byte("    ports:\n      - " + line + "\n")); got != want {
			t.Errorf("composeListen(%s) = %q, want %q", line, got, want)
		}
	}
	for _, values := range []ComposeValues{
		{Version: "0.1.37", Image: "download", ListenHost: "127.0.0.1", Port: "8787"},
		{Version: "0.1.37", Image: "download", ListenHost: "[::]", Port: "9000", Updater: true, UpdaterGID: "987"},
		{Version: "0.1.37", Image: "build", ListenHost: "0.0.0.0", Port: "80"},
	} {
		compose := RenderCompose(values)
		if composeEdited(compose) {
			t.Errorf("edited = true for %+v", values)
		}
		if !composeEdited(append(compose, "# note\n"...)) {
			t.Errorf("edited = false after an edit of %+v", values)
		}
	}
	digest := strings.Replace(dockerCompose("0.1.37"), ":0.1.37", "@sha256:"+strings.Repeat("a", 64), 1)
	if composeEdited([]byte(digest)) {
		t.Error("a dashboard update counts as an edit by hand")
	}
}

func TestIPv6DefaultIsAccepted(t *testing.T) {
	host := newFakeHost()
	host.files[linuxEnvFile] = []byte(strings.Replace(operatorEnv, "0.0.0.0:9000", "[::]:9000", 1))
	opts := upgradeOptions()
	opts.Yes = false
	if err := host.install(t, true, "\ny\n", opts); err != nil {
		t.Fatalf("%v\n%s", err, host.output.String())
	}
	if got := host.output.String(); !strings.Contains(got, "[[::]:9000]") || strings.Contains(got, "must be HOST:PORT") || !strings.Contains(got, "every network interface") {
		t.Fatalf("output:\n%s", got)
	}
}

func TestMissingComposePluginIsReportedFirst(t *testing.T) {
	host := newFakeHost()
	host.runErr["docker compose version"] = errors.New("exit status 1")
	host.runOut["docker compose version"] = []byte("docker: 'compose' is not a docker command.\n")
	opts := Options{Mode: "docker"}
	if err := host.install(t, true, "", opts); err == nil || !strings.Contains(err.Error(), "Compose plugin") {
		t.Fatalf("error = %v", err)
	}
	if host.output.Len() != 0 || len(host.calls) != 1 {
		t.Fatalf("asked or did something first: %q %v", host.output.String(), host.calls)
	}
}

func TestEditedUnitIsBackedUp(t *testing.T) {
	host := newFakeHost()
	host.files[linuxEnvFile] = []byte(operatorEnv)
	host.files[serviceFile] = []byte("[Service]\nMemoryMax=2G\n")
	if err := host.install(t, true, "", upgradeOptions()); err != nil {
		t.Fatal(err)
	}
	if got := string(host.files[serviceFile+".bak-test"]); !strings.Contains(got, "MemoryMax=2G") || !strings.Contains(host.output.String(), "systemctl edit supermetry") {
		t.Fatalf("backup = %q, output:\n%s", got, host.output.String())
	}
}
