package installer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const (
	oldSecret = "b2xkLXNlY3JldC1vbGQtc2VjcmV0LW9sZC1zZWNyZXQ="
)

// operatorEnv is an installed settings file the operator has edited.
const operatorEnv = `# Managed by ops, ticket 42
SUPERMETRY_DATABASE_URL=postgres://supermetry:old-password@db.internal:5432/supermetry
SUPERMETRY_BASE_URL=https://old.example.com
SUPERMETRY_LISTEN=0.0.0.0:9000
SUPERMETRY_TRUSTED_PROXIES=10.0.0.0/8
SUPERMETRY_SECRET_KEY=` + oldSecret + `

SUPERMETRY_SMTP_HOST=smtp.example.com
export SUPERMETRY_SMTP_PASS="mail # password"
# keep this note
SUPERMETRY_CUSTOM='custom value'
`

// fakeHost is an in-memory Linux host. The unprivileged side cannot open the
// files in rootOnly; sudo runs the saved plan with root access to the same files.
type fakeHost struct {
	files    map[string][]byte
	rootOnly map[string]bool
	calls    []string
	output   bytes.Buffer
	runErr   map[string]error
	runOut   map[string][]byte
	ready    error
	current  string // version /opt/supermetry/current points to
	onCall   func(string)
	userErr  map[string]error // errors for commands run without root
	versions fstest.MapFS     // content of /opt/supermetry/versions
	updating []string
}

func newFakeHost() *fakeHost {
	return &fakeHost{files: map[string][]byte{}, rootOnly: map[string]bool{}, runErr: map[string]error{}, runOut: map[string][]byte{
		"getent group supermetry-updater": []byte("supermetry-updater:x:987:\n"),
	}}
}

type hostRunner struct {
	host *fakeHost
	root bool
}

func (r hostRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	r.host.calls = append(r.host.calls, call)
	if version, ok := strings.CutPrefix(call, "ln -sfn /opt/supermetry/versions/"); ok {
		r.host.current, _, _ = strings.Cut(version, " ")
	}
	if r.host.onCall != nil {
		r.host.onCall(call)
	}
	if err := r.host.userErr[call]; err != nil && !r.root {
		return nil, err
	}
	return r.host.runOut[call], r.host.runErr[call]
}

func (r hostRunner) RunAttached(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) error {
	if name != "sudo" {
		output, err := r.Run(ctx, name, args...)
		_, _ = out.Write(output)
		return err
	}
	if len(args) != 4 || args[1] != "install" || args[2] != "--apply" || args[3] != "-" {
		return errors.New("unexpected sudo command")
	}
	// A real child prints its error to stderr and exits 1.
	if err := Run(ctx, Options{Apply: args[3]}, NewPrompter(in, out), r.host.system(true)); err != nil {
		_, _ = io.WriteString(out, err.Error()+"\n")
		return errors.New("exit status 1")
	}
	return nil
}

func next[T any](queue *[]T) (value T) {
	if len(*queue) > 0 {
		value, *queue = (*queue)[0], (*queue)[1:]
	}
	return value
}

func (h *fakeHost) system(root bool) System {
	return System{
		GOOS: "linux", IsRoot: root, Runner: hostRunner{host: h, root: root},
		LookPath: func(file string) (string, error) { return "/usr/bin/" + file, nil },
		Check:    func(context.Context, string) (int, error) { return 180000, nil },
		Ready:    func(context.Context, string, time.Duration) error { return h.ready },
		ReadFile: func(path string) ([]byte, error) {
			if h.rootOnly[path] && !root {
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
			}
			data, ok := h.files[path]
			if !ok {
				return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
			}
			return data, nil
		},
		WriteFile: func(path string, data []byte, _ os.FileMode) error {
			if !root {
				return &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
			}
			h.files[path] = bytes.Clone(data)
			return nil
		},
		ReplaceFile: func(path string, previous, data []byte, backup bool) (string, error) {
			if !root {
				return "", &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}
			}
			h.files[path] = bytes.Clone(data)
			if !backup {
				return "", nil
			}
			h.files[path+".bak-test"] = bytes.Clone(previous)
			return path + ".bak-test", nil
		},
		Stat: func(path string) (os.FileInfo, error) {
			if name, ok := strings.CutPrefix(path, versionsDir+"/"); ok {
				return h.versions.Stat(name)
			}
			if _, ok := h.files[path]; !ok {
				return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
			}
			return nil, nil
		},
		Readlink: func(string) (string, error) {
			if h.current == "" {
				return "", fs.ErrNotExist
			}
			return "/opt/supermetry/versions/" + h.current, nil
		},
		ReadDir: func(path string) ([]os.DirEntry, error) {
			if path != versionsDir || h.versions == nil {
				return nil, fs.ErrNotExist
			}
			return h.versions.ReadDir(".")
		},
		ActiveUpdate: func() (string, error) { return next(&h.updating), nil },
	}
}

func (h *fakeHost) install(t *testing.T, root bool, input string, opts Options) error {
	t.Helper()
	return Run(context.Background(), opts, NewPrompter(strings.NewReader(input), &h.output), h.system(root))
}

func upgradeOptions() Options {
	return Options{
		Mode: "binary", BaseURL: "https://new.example.com", Version: "0.1.38", Proxy: "none", Yes: true,
		DB: DBConfig{URL: "postgres://supermetry:new-password@db.internal:5432/supermetry"},
	}
}

// wantUpgradedEnv is operatorEnv with only the values given in the run changed.
func wantUpgradedEnv() string {
	return strings.NewReplacer("old-password", "new-password", "https://old.example.com", "https://new.example.com").Replace(operatorEnv)
}

func TestUpgradeKeepsSecretAndOperatorSettings(t *testing.T) {
	for _, tt := range []struct {
		name string
		root bool
		yes  bool
	}{{"root", true, true}, {"sudo user", false, true}, {"sudo user confirms", false, false}} {
		t.Run(tt.name, func(t *testing.T) {
			host := newFakeHost()
			host.files[linuxEnvFile] = []byte(operatorEnv)
			host.rootOnly[linuxEnvFile] = true
			opts, input := upgradeOptions(), ""
			if !tt.yes {
				// Enter accepts the listen address suggested without knowing the
				// installed one, so it must not replace it.
				opts.Yes, input = false, "\ny\n"
			}
			if err := host.install(t, tt.root, input, opts); err != nil {
				t.Fatalf("%v\n%s", err, host.output.String())
			}
			if got := string(host.files[linuxEnvFile]); got != wantUpgradedEnv() {
				t.Fatalf("settings after upgrade:\n%s\nwant:\n%s", got, wantUpgradedEnv())
			}
			if got := string(host.files[linuxEnvFile+".bak-test"]); got != operatorEnv {
				t.Fatalf("backup = %q", got)
			}
			if got := string(host.files[deploymentDescriptorPath]); !strings.Contains(got, "http://127.0.0.1:9000/readyz") {
				t.Fatalf("descriptor ignores the kept listen address: %s", got)
			}
			for _, secret := range []string{oldSecret, "old-password", "new-password", "mail # password"} {
				if strings.Contains(host.output.String(), secret) {
					t.Fatalf("output leaks %q:\n%s", secret, host.output.String())
				}
			}
		})
	}
}

func TestUpgradeRestartsRunningService(t *testing.T) {
	host := newFakeHost()
	host.files[linuxEnvFile] = []byte(operatorEnv)
	if err := host.install(t, true, "", upgradeOptions()); err != nil {
		t.Fatal(err)
	}
	restart := slices.Index(host.calls, "systemctl restart supermetry")
	if restart < 0 || restart < slices.Index(host.calls, "systemctl daemon-reload") || restart < slices.Index(host.calls, "mv -Tf /opt/supermetry/current.next /opt/supermetry/current") {
		t.Fatalf("service was not restarted on the new version: %v", host.calls)
	}
	if !slices.Contains(host.calls, "systemctl enable supermetry") {
		t.Fatalf("service was not enabled: %v", host.calls)
	}
}

func TestSudoHandoffShowsFinishMessage(t *testing.T) {
	host := newFakeHost()
	if err := host.install(t, false, "", upgradeOptions()); err != nil {
		t.Fatalf("%v\n%s", err, host.output.String())
	}
	for _, want := range []string{"https://new.example.com", "sudo journalctl -u supermetry", "setup?token="} {
		if !strings.Contains(host.output.String(), want) {
			t.Errorf("output missing %q:\n%s", want, host.output.String())
		}
	}
}

func TestSudoHandoffShowsRealError(t *testing.T) {
	host := newFakeHost()
	call := "useradd --system --home /var/lib/supermetry --shell /usr/sbin/nologin supermetry"
	host.runErr["id -u supermetry"] = errors.New("exit status 1")
	host.runErr[call] = errors.New("exit status 9")
	host.runOut[call] = []byte("useradd: group supermetry exists - use -g\n")
	err := host.install(t, false, "", upgradeOptions())
	if err == nil {
		t.Fatal("failed privileged step reported success")
	}
	if !strings.Contains(host.output.String(), "useradd: group supermetry exists") {
		t.Fatalf("real error is hidden: error = %v, output:\n%s", err, host.output.String())
	}
}

func dockerUpgrade(t *testing.T, env string, flags ...string) (dir string, run func() (string, error)) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, func() (string, error) {
		var output bytes.Buffer
		sys := System{
			GOOS: "linux", IsRoot: true, Runner: &fakeRunner{},
			LookPath:      func(file string) (string, error) { return "/usr/bin/" + file, nil },
			Ready:         func(context.Context, string, time.Duration) error { return nil },
			SetupRequired: func(context.Context, string) (bool, error) { return true, nil },
		}
		opts := Options{Mode: "docker", BaseURL: "https://new.example.com", Proxy: "none", Image: "download", Dir: dir, Version: "0.1.38", Yes: true, ReplaceCompose: slices.Contains(flags, "replace-compose")}
		err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &output), sys)
		return output.String(), err
	}
}

const operatorDockerEnv = `SUPERMETRY_BASE_URL=https://old.example.com
SUPERMETRY_LISTEN=:8787
SUPERMETRY_SECRET_KEY=` + oldSecret + `
POSTGRES_PASSWORD=old-postgres-password
# mail
SUPERMETRY_SMTP_HOST=smtp.example.com
`

func TestDockerUpgradeKeepsOperatorSettings(t *testing.T) {
	dir, run := dockerUpgrade(t, operatorDockerEnv)
	path := filepath.Join(dir, ".env")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	compose := RenderCompose(ComposeValues{Version: "0.1.37", Image: "download", ListenHost: "0.0.0.0", Port: "9000"})
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), compose, 0o644); err != nil {
		t.Fatal(err)
	}
	if output, err := run(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(operatorDockerEnv, "old.example", "new.example", 1); string(got) != want {
		t.Fatalf(".env after upgrade:\n%s\nwant:\n%s", got, want)
	}
	backups, err := filepath.Glob(path + ".bak-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, %v, want one", backups, err)
	}
	for _, name := range []string{path, backups[0]} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Errorf("%s mode = %o, want 640", name, info.Mode().Perm())
		}
	}
	if backup, _ := os.ReadFile(backups[0]); string(backup) != operatorDockerEnv {
		t.Errorf("backup = %q", backup)
	}
	upgraded, err := os.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(upgraded), `"0.0.0.0:9000:8787"`) || !strings.Contains(string(upgraded), "supermetry:0.1.38") {
		t.Errorf("compose lost the published address or kept the old version:\n%s", upgraded)
	}
}

func TestUpgradeStopsWhenSettingsCannotBeUsed(t *testing.T) {
	for _, tt := range []struct {
		name, env, want string
		mode            os.FileMode
	}{
		{"unreadable", operatorDockerEnv, "permission denied", 0},
		{"not KEY=VALUE", "SUPERMETRY_SECRET_KEY " + oldSecret + "\n", ".env:1", 0o600},
		{"byte order mark", "\ufeffSUPERMETRY_SECRET_KEY=" + oldSecret + "\n", ".env:1", 0o600},
		{"two keys", operatorDockerEnv + "SUPERMETRY_SECRET_KEY=b3RoZXI=\n", "SUPERMETRY_SECRET_KEY", 0o600},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.mode == 0 && os.Geteuid() == 0 {
				t.Skip("root can read every file")
			}
			dir, run := dockerUpgrade(t, tt.env)
			path := filepath.Join(dir, ".env")
			if err := os.Chmod(path, tt.mode); err != nil {
				t.Fatal(err)
			}
			output, err := run()
			if err == nil || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "Nothing was changed") {
				t.Fatalf("error = %v, want %q and that nothing was changed", err, tt.want)
			}
			if strings.Contains(output+err.Error(), oldSecret) {
				t.Fatal("secret key leaked")
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(path); string(got) != tt.env {
				t.Fatalf("settings changed:\n%s", got)
			}
		})
	}
}

func TestUpgradeStopsWhenUsedSettingsLostTheirKey(t *testing.T) {
	dir, run := dockerUpgrade(t, "SUPERMETRY_BASE_URL=https://old.example.com\nPOSTGRES_PASSWORD=x\n")
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "has no SUPERMETRY_SECRET_KEY") {
		t.Fatalf("error = %v, want a refusal to generate a new key", err)
	}
}

func TestUpgradeStopsOnDanglingSettingsLink(t *testing.T) {
	dir, run := dockerUpgrade(t, "")
	path := filepath.Join(dir, ".env")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "gone"), path); err != nil {
		t.Skip(err)
	}
	if _, err := run(); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("error = %v", err)
	}
}

func TestMergeSettings(t *testing.T) {
	for _, tt := range []struct {
		name, installed, want string
		settings              []setting
	}{
		{"given value replaces every repeat", "A=1\nexport A='1'\n", "A=2\nexport A=2\n", []setting{{"A", "2", true}}},
		{"default does not replace", "A=1\n", "A=1\n", []setting{{"A", "2", false}}},
		{"default fills an empty value", "A=\nB=1\n", "A=2\nB=1\n", []setting{{"A", "2", false}}},
		{"equal value keeps the quotes", "A=\"1\"\n", "A=\"1\"\n", []setting{{"A", "1", true}}},
		{"no value changes nothing", "A=1\n", "A=1\n", []setting{{"A", "", true}}},
		{"missing final newline", "#A=1\nB=1", "#A=1\nB=1\nA=2\n", []setting{{"A", "2", true}}},
		{"Windows line endings", "A=1\r\nB=1\r\n", "A=2\r\nB=1\r\n", []setting{{"A", "2", true}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, err := loadSettings("x.env", dotenvDialect, func(string) ([]byte, error) { return []byte(tt.installed), nil })
			if err != nil {
				t.Fatal(err)
			}
			merged, err := file.merge(tt.settings)
			if err != nil {
				t.Fatal(err)
			}
			if string(merged.data) != tt.want {
				t.Fatalf("merged = %q, want %q", merged.data, tt.want)
			}
		})
	}
}

func TestAddTrustedProxyKeepsInstalledList(t *testing.T) {
	for _, tt := range []struct{ installed, proxy, want string }{
		{"", "127.0.0.1", "127.0.0.1"},
		{"10.0.0.0/8", "", ""},
		{"10.0.0.0/8", "127.0.0.1", "10.0.0.0/8,127.0.0.1"},
		{"127.0.0.1, 10.0.0.0/8", "127.0.0.1", ""},
		{"none", "127.0.0.1", "127.0.0.1"},
	} {
		if got := addTrustedProxy(tt.installed, tt.proxy); got != tt.want {
			t.Errorf("addTrustedProxy(%q, %q) = %q, want %q", tt.installed, tt.proxy, got, tt.want)
		}
	}
}

func TestDockerFinishShowsLogCommand(t *testing.T) {
	dir, run := dockerUpgrade(t, operatorDockerEnv)
	output, err := run()
	if err != nil {
		t.Fatal(err)
	}
	want := "sudo docker compose --project-directory " + dir + " logs --no-log-prefix supermetry | grep 'setup?token=' | tail -n 1"
	if !strings.Contains(output, want) {
		t.Fatalf("output missing %q:\n%s", want, output)
	}
}

func TestWindowsDockerFinishShowsPowerShellCommand(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Kim's project")
	sys := System{
		GOOS: "windows", Runner: &fakeRunner{}, LookPath: allCommands,
		Ready:         func(context.Context, string, time.Duration) error { return nil },
		SetupRequired: func(context.Context, string) (bool, error) { return true, nil },
	}
	opts := Options{Mode: "docker", BaseURL: "https://new.example.com", Proxy: "none", Image: "download", Dir: dir, Version: "0.1.38", Yes: true}
	var output bytes.Buffer
	if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &output), sys); err != nil {
		t.Fatal(err)
	}
	want := "docker compose --project-directory '" + strings.ReplaceAll(dir, "'", "''") + "' logs --no-log-prefix supermetry | Select-String -SimpleMatch 'setup?token=' | Select-Object -Last 1"
	if !strings.Contains(output.String(), "PowerShell:\n  "+want) || strings.Contains(output.String(), "| grep") {
		t.Fatalf("expected PowerShell setup command %q", want)
	}
}

func TestFailedStartShowsLogsWithoutSecrets(t *testing.T) {
	host := newFakeHost()
	host.ready = errors.New("Supermetry was not ready within 1m0s")
	host.runOut["journalctl -u supermetry -n 50 --no-pager"] = []byte("https://a.example.com/setup?token=one-time-token\ndial postgres://supermetry:db-password@db/s: refused\n")
	if err := host.install(t, false, "", upgradeOptions()); err == nil {
		t.Fatal("a service that is not ready reported success")
	}
	got := host.output.String()
	if !strings.Contains(got, "refused") || !strings.Contains(got, "was not ready within") {
		t.Fatalf("output hides the reason:\n%s", got)
	}
	if strings.Contains(got, "one-time-token") || strings.Contains(got, "db-password") {
		t.Fatalf("output leaks a secret:\n%s", got)
	}
}

func TestDatabaseRetryHidesPasswordInURL(t *testing.T) {
	host := newFakeHost()
	sys := host.system(true)
	checks := 0
	sys.Check = func(context.Context, string) (int, error) {
		if checks++; checks == 1 {
			return 0, &CheckError{Reason: "connection refused by PostgreSQL host"}
		}
		return 180000, nil
	}
	opts := upgradeOptions()
	opts.Yes, opts.Listen = false, "127.0.0.1:8787"
	if err := Run(context.Background(), opts, NewPrompter(strings.NewReader("\n"), &host.output), sys); err != nil {
		t.Fatal(err)
	}
	if got := host.output.String(); strings.Contains(got, "new-password") || !strings.Contains(got, "supermetry:xxxxx@db.internal") {
		t.Fatalf("retry prompt = %s", got)
	}
}
