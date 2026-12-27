package updatebinary

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"supermetry/internal/appbackup"
	"supermetry/internal/updatehelper"
	"supermetry/internal/updater/release"
)

func TestBackendRunsVerifiedBinaryUpdate(t *testing.T) {
	t.Parallel()
	backend, fixture := newFixture(t, release.Schema{Version: 150, RollbackCompatible: false})
	job := updatehelper.Job{ID: "12345678", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	steps := []updatehelper.State{
		updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified,
		updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating,
		updatehelper.StateRestarting, updatehelper.StateHealthCheck,
	}
	for _, step := range steps {
		if err := backend.RunStep(context.Background(), step, job); err != nil {
			t.Fatalf("RunStep(%s): %v", step, err)
		}
	}

	commands := serviceCommands(fixture.runner)
	wantCommands := []commandCall{
		{executable: systemctlPath, args: []string{"stop", "supermetry.service"}},
		{executable: systemctlPath, args: []string{"start", "supermetry.service"}},
	}
	if !reflect.DeepEqual(commands, wantCommands) {
		t.Fatalf("commands = %#v, want %#v", commands, wantCommands)
	}
	if fixture.backup.request.Executable != "/opt/supermetry/versions/v1.1.0/supermetry" {
		t.Fatalf("backup executable = %q", fixture.backup.request.Executable)
	}
	if !reflect.DeepEqual(fixture.backup.request.Environment, fixture.environment) {
		t.Fatalf("backup environment changed")
	}
	if !fixture.backup.verified {
		t.Fatal("mandatory backup was not verified")
	}
	current, err := fixture.fs.Readlink("/opt/supermetry/current")
	if err != nil {
		t.Fatal(err)
	}
	if current != "/opt/supermetry/versions/v1.2.0" {
		t.Fatalf("current link = %q", current)
	}
	oldBinary, err := fixture.fs.ReadFile("/opt/supermetry/versions/v1.1.0/supermetry")
	if err != nil || string(oldBinary) != "old binary" {
		t.Fatalf("old version was not preserved: %q, %v", oldBinary, err)
	}
	newBinary, err := fixture.fs.ReadFile("/opt/supermetry/versions/v1.2.0/supermetry")
	if err != nil || string(newBinary) != "new binary" {
		t.Fatalf("new binary = %q, %v", newBinary, err)
	}
	if len(fixture.fs.chowns) == 0 || len(fixture.fs.lchowns) == 0 {
		t.Fatal("version slot and current symlink were not assigned root ownership")
	}
}

func TestBackendRejectsOversizedArtifactBeforeActivation(t *testing.T) {
	t.Parallel()
	backend, fixture := newFixture(t, release.Schema{Version: 150})
	fixture.source.extraArtifactByte = true
	job := updatehelper.Job{ID: "12345679", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	if err := backend.RunStep(context.Background(), updatehelper.StatePreflight, job); err != nil {
		t.Fatal(err)
	}
	if err := backend.RunStep(context.Background(), updatehelper.StateDownload, job); err == nil {
		t.Fatal("oversized artifact accepted")
	}
	if len(fixture.runner.calls) != 0 {
		t.Fatalf("service command ran before verification: %#v", fixture.runner.calls)
	}
}

func TestBackendRecoveryRestoresOldVersionOnlyWhenSchemaAllows(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		schema     release.Schema
		liveSchema int64
		wantErr    error
		wantOld    bool
	}{
		{name: "schema unchanged", schema: release.Schema{Version: 150}, liveSchema: 149, wantOld: true},
		{name: "manifest permits rollback", schema: release.Schema{Version: 150, RollbackCompatible: true}, liveSchema: 150, wantOld: true},
		{name: "migration blocks rollback", schema: release.Schema{Version: 150}, liveSchema: 150, wantErr: ErrRecoveryRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend, fixture := newFixture(t, tt.schema)
			job := updatehelper.Job{ID: "12345680", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
			for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating} {
				if err := backend.RunStep(context.Background(), step, job); err != nil {
					t.Fatalf("RunStep(%s): %v", step, err)
				}
			}
			job.State = updatehelper.StateActivating
			fixture.probe.schema = tt.liveSchema
			if tt.wantOld {
				fixture.probe.statuses = []HealthStatus{{Version: "v1.1.0", SchemaVersion: 149}}
			}
			err := backend.Recover(context.Background(), updatehelper.RecoveryFailSafely, job)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Recover error = %v, want %v", err, tt.wantErr)
			}
			current, readErr := fixture.fs.Readlink("/opt/supermetry/current")
			if readErr != nil {
				t.Fatal(readErr)
			}
			want := "/opt/supermetry/versions/v1.2.0"
			if tt.wantOld {
				want = "/opt/supermetry/versions/v1.1.0"
			}
			if current != want {
				t.Fatalf("current link = %q, want %q", current, want)
			}
		})
	}
}

// A person repairs the host while the helper waits for the database. The helper
// leaves alone what it finds.
func TestRepairByHandWhileTheHelperWaits(t *testing.T) {
	t.Parallel()
	const old, activated, other = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0", "/opt/supermetry/versions/v1.1.5"
	for _, tt := range []struct {
		name    string
		link    string // empty when there is none
		running bool
		schema  int64
		ready   bool // the old version, once started
		wantErr error
		after   string
	}{
		{"another version runs", other, true, 149, true, ErrRecoveryRequired, other},
		{"another version with a newer schema runs", other, true, 151, true, ErrRecoveryRequired, other},
		{"another version is installed", other, false, 149, true, ErrRecoveryRequired, other},
		{"the new version runs again", activated, true, 150, true, ErrRecoveryRequired, activated},
		{"the old version runs", old, true, 149, true, nil, old},
		{"the link is gone", "", false, 149, true, ErrRecoveryRequired, ""},
		{"the database is converted", activated, false, 150, true, ErrRecoveryRequired, activated},
		{"nothing, and the old version does not get ready", activated, false, 149, false, ErrRecoveryRequired, old},
		{"nothing", activated, false, 149, true, nil, old},
	} {
		backend, fixture := newFixture(t, release.Schema{Version: 150})
		job := updatehelper.Job{ID: "12345680", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
		for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating} {
			if err := backend.RunStep(context.Background(), step, job); err != nil {
				t.Fatal(err)
			}
			job.State = step
		}
		fixture.probe.statuses = nil
		fixture.probe.schemaErr = errors.New("the database does not answer")
		for range 2 {
			if err := backend.Recover(context.Background(), updatehelper.RecoveryFailSafely, job); err == nil || errors.Is(err, ErrRecoveryRequired) {
				t.Fatalf("without a database: %v", err)
			}
		}

		if err := fixture.fs.Remove("/opt/supermetry/current"); err != nil {
			t.Fatal(err)
		}
		if tt.link != "" {
			if err := fixture.fs.Symlink(tt.link, "/opt/supermetry/current"); err != nil {
				t.Fatal(err)
			}
		}
		if tt.ready {
			fixture.probe.statuses = []HealthStatus{{Version: "v1.1.0", SchemaVersion: 149}}
		}
		fixture.probe.schema, fixture.probe.schemaErr, fixture.runner.active = tt.schema, nil, tt.running
		if err := backend.Recover(context.Background(), updatehelper.RecoveryFailSafely, job); !errors.Is(err, tt.wantErr) {
			t.Errorf("%s: %v", tt.name, err)
		}
		if link, _ := fixture.fs.Readlink("/opt/supermetry/current"); link != tt.after || fixture.runner.active != (tt.running || tt.after == old) {
			t.Errorf("%s: link %q, running %t", tt.name, link, fixture.runner.active)
		}
	}
}

// Whole updates with production times: the job ends with the version that runs.
func TestUpdateOfABinaryInstall(t *testing.T) {
	t.Parallel()
	const old, activated = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0"
	for _, tt := range []struct {
		name     string
		answers  time.Duration // the new version, after its start; 0 is never
		crashes  bool
		failing  bool  // systemd cannot start the new version
		stopped  int64 // schema after the new version was stopped
		outage   time.Duration
		state    updatehelper.State
		link     string // of the version that runs, or stays stopped with recovery_required
		min, max time.Duration
	}{
		{name: "starts at once", answers: time.Second, state: updatehelper.StateComplete, link: activated, max: 2 * time.Second},
		{name: "long migration", answers: 20 * time.Minute, state: updatehelper.StateComplete, link: activated, min: 20 * time.Minute, max: 21 * time.Minute},
		{name: "never answers", stopped: 149, state: updatehelper.StateFailed, link: old, min: 30 * time.Minute, max: 31 * time.Minute},
		{name: "ends by itself", crashes: true, stopped: 149, state: updatehelper.StateFailed, link: old, max: time.Minute},
		{name: "cannot start", failing: true, stopped: 149, state: updatehelper.StateFailed, link: old, max: time.Minute},
		{name: "finishes its migration while it is stopped", crashes: true, stopped: 150, state: updatehelper.StateRecoveryRequired, link: activated, max: time.Minute},
		{name: "database away for a while", crashes: true, stopped: 149, outage: 5 * time.Minute, state: updatehelper.StateFailed, link: old, min: 5 * time.Minute, max: 7 * time.Minute},
		{name: "database away", crashes: true, stopped: 149, outage: time.Hour, state: updatehelper.StateRecoveryRequired, link: activated, min: 30 * time.Minute, max: 32 * time.Minute},
	} {
		backend, fixture := newFixture(t, release.Schema{Version: 150})
		begin := time.Unix(0, 0)
		now, started, stopped := begin, begin, time.Time{}
		backend.healthTimeout, backend.pollInterval = 30*time.Second, time.Second
		backend.now = func() time.Time { return now }
		backend.sleep = func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			if tt.crashes && fixture.runner.active && now.Sub(started) > 5*time.Second {
				fixture.runner.restarts++
			}
			return nil
		}
		link := func() string {
			target, err := fixture.fs.Readlink("/opt/supermetry/current")
			if err != nil {
				t.Fatal(err)
			}
			return target
		}
		fixture.runner.on = func(operation string) error {
			if operation == "stop" {
				if link() == activated && stopped.IsZero() {
					stopped = now
				}
				return nil
			}
			started, fixture.runner.restarts = now, 0
			if tt.failing && link() == activated {
				return errors.New("systemctl start exited with status 1")
			}
			return nil
		}
		fixture.probe.schemaOf = func() (int64, error) {
			switch {
			case stopped.IsZero():
				return 149, nil
			case now.Sub(stopped) < tt.outage:
				return 0, errors.New("the database does not answer")
			}
			return tt.stopped, nil
		}
		fixture.probe.check = func() (HealthStatus, error) {
			switch {
			case !fixture.runner.active:
			case link() == old:
				return HealthStatus{Version: "v1.1.0", SchemaVersion: 149}, nil
			case tt.answers > 0 && now.Sub(started) >= tt.answers:
				return HealthStatus{Version: "v1.2.0", SchemaVersion: 150}, nil
			}
			return HealthStatus{}, updatehelper.ErrNoAnswer
		}
		engine := updatehelper.Engine{Store: updatehelper.NewFileStore(t.TempDir()), Backend: backend, Now: backend.now, Sleep: backend.sleep}
		job, err := engine.Run(context.Background(), updatehelper.Job{ID: "12345683", TargetVersion: "v1.2.0", State: updatehelper.StateRequested})
		if job.State != tt.state || link() != tt.link || fixture.runner.active != (tt.state != updatehelper.StateRecoveryRequired) {
			t.Errorf("%s: job %s, link %s, running %t (%v)", tt.name, job.State, link(), fixture.runner.active, err)
		}
		if took := now.Sub(begin); took < tt.min || took > tt.max {
			t.Errorf("%s: took %s", tt.name, took)
		}
	}
}

func TestBackendHealthRequiresExactTargetVersion(t *testing.T) {
	t.Parallel()
	backend, fixture := newFixture(t, release.Schema{Version: 150})
	fixture.probe.statuses = []HealthStatus{{Version: "v1.1.0", SchemaVersion: 149}}
	backend.healthTimeout = time.Millisecond
	backend.pollInterval = time.Millisecond
	job := updatehelper.Job{ID: "12345681", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating, updatehelper.StateRestarting} {
		if err := backend.RunStep(context.Background(), step, job); err != nil {
			t.Fatal(err)
		}
	}
	err := backend.RunStep(context.Background(), updatehelper.StateHealthCheck, job)
	if !errors.Is(err, updatehelper.ErrRolledBack) {
		t.Fatalf("health error = %v, want verified rollback", err)
	}
	current, readErr := fixture.fs.Readlink("/opt/supermetry/current")
	if readErr != nil || current != "/opt/supermetry/versions/v1.1.0" {
		t.Fatalf("current link = %q, err=%v", current, readErr)
	}
}

type fixture struct {
	fs          *rootedFS
	runner      *fakeRunner
	source      *fakeSource
	backup      *fakeBackup
	probe       *fakeProbe
	environment []string
}

func newFixture(t *testing.T, schema release.Schema) (*Backend, *fixture) {
	t.Helper()
	root := t.TempDir()
	fs := &rootedFS{root: root}
	if err := fs.MkdirAll("/opt/supermetry/versions/v1.1.0", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.WriteFile("/opt/supermetry/versions/v1.1.0/supermetry", []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.MkdirAll("/opt/supermetry", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fs.Symlink("/opt/supermetry/versions/v1.1.0", "/opt/supermetry/current"); err != nil {
		t.Fatal(err)
	}
	archive := testArchive(t, []byte("new binary"))
	sum := sha256.Sum256(archive)
	artifact := release.Artifact{Name: "supermetry_linux_amd64.tar.gz", OS: "linux", Arch: "amd64", Size: int64(len(archive)), SHA256: hex.EncodeToString(sum[:])}
	manifest := release.Manifest{
		FormatVersion: release.ManifestFormatVersion, Version: "v1.2.0", Commit: "0123456789abcdef0123456789abcdef01234567",
		PublishedAt: "2026-10-14T00:00:00Z", Stable: true, MinimumVersion: "v1.0.0", Schema: schema, Artifacts: []release.Artifact{artifact},
	}
	manifestBytes, err := release.MarshalCanonical(manifest)
	if err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signatureBytes, err := release.MarshalSignature(release.DetachedSignature{KeyID: "test-key", Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(private, manifestBytes))})
	if err != nil {
		t.Fatal(err)
	}
	keyring, err := release.NewKeyring(map[string]ed25519.PublicKey{"test-key": public})
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{fs: fs}
	source := &fakeSource{manifest: manifestBytes, signature: signatureBytes, artifact: archive}
	backup := &fakeBackup{}
	probe := &fakeProbe{schema: 149, statuses: []HealthStatus{{Version: "v1.2.0", SchemaVersion: schema.Version}}}
	environment := []string{"SUPERMETRY_DATABASE_HOST=db", "SUPERMETRY_DATABASE_USER=supermetry"}
	backend, err := New(Config{
		Descriptor: testDescriptor(), Client: source, Keyring: keyring, Runner: runner, Filesystem: fs,
		Backup: backup, Probe: probe, CurrentVersion: "v1.1.0", CurrentSchema: upTo(149), Environment: environment,
		GOOS: "linux", GOARCH: "amd64", StagingDir: "/var/lib/supermetry-updater/staging",
		PollInterval: time.Millisecond, HealthTimeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return backend, &fixture{fs: fs, runner: runner, source: source, backup: backup, probe: probe, environment: environment}
}

func testDescriptor() updatehelper.DeploymentDescriptor {
	return updatehelper.DeploymentDescriptor{Version: 1, Mode: updatehelper.DeploymentBinary, ServiceName: "supermetry.service", VersionsDir: "/opt/supermetry/versions", CurrentLink: "/opt/supermetry/current", ComposeDir: "/opt/supermetry", ComposeService: "supermetry", BackupDir: "/var/lib/supermetry-updater/backups", ReadinessURL: "http://127.0.0.1:8080/readyz", SocketGroup: "supermetry-updater"}
}

func testArchive(t *testing.T, binary []byte) []byte {
	t.Helper()
	var output bytes.Buffer
	gz := gzip.NewWriter(&output)
	tarWriter := tar.NewWriter(gz)
	for name, contents := range map[string][]byte{"supermetry": binary, "LICENSE": []byte("license"), "NOTICE": []byte("notice"), "supermetry.service": []byte("service")} {
		if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(contents)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

type fakeSource struct {
	manifest, signature, artifact []byte
	extraArtifactByte             bool
}

func (s *fakeSource) FetchManifest(context.Context, string) ([]byte, []byte, error) {
	return bytes.Clone(s.manifest), bytes.Clone(s.signature), nil
}
func (s *fakeSource) FetchArtifact(_ context.Context, _ string, _ release.Artifact, destination io.Writer) error {
	data := bytes.Clone(s.artifact)
	if s.extraArtifactByte {
		data = append(data, 0)
	}
	_, err := destination.Write(data)
	return err
}

type commandCall struct {
	executable string
	args       []string
}
type fakeRunner struct {
	calls    []commandCall
	fs       *rootedFS
	active   bool   // the service runs
	program  string // file of the running program, empty for the version behind the link
	starting bool   // systemd waits before it starts the service again
	on       func(operation string) error
	onShow   func() error
	restarts int
}

func (r *fakeRunner) Run(_ context.Context, executable string, args []string, _ updatehelper.RunOptions) (updatehelper.RunResult, error) {
	r.calls = append(r.calls, commandCall{executable: executable, args: append([]string(nil), args...)})
	switch args[0] {
	case "start", "stop":
		if r.on != nil {
			if err := r.on(args[0]); err != nil {
				return updatehelper.RunResult{}, err
			}
		}
		if args[0] == "stop" {
			r.active, r.program = false, ""
		} else if !r.active {
			r.active = true
			r.run(r.linked())
		}
	case "show":
		if r.onShow != nil {
			if err := r.onShow(); err != nil {
				return updatehelper.RunResult{}, err
			}
		}
		if r.active && r.starting {
			return updatehelper.RunResult{Stdout: []byte("MainPID=0\nNRestarts=1\nActiveState=activating\n")}, nil
		}
		if r.active {
			if r.program == "" {
				r.run(r.linked())
			}
			return updatehelper.RunResult{Stdout: fmt.Appendf(nil, "MainPID=4242\nNRestarts=%d\nActiveState=active\n", r.restarts)}, nil
		}
		return updatehelper.RunResult{Stdout: []byte("ActiveState=inactive\n")}, nil
	}
	return updatehelper.RunResult{}, nil
}

func (r *fakeRunner) linked() string {
	link, _ := r.fs.Readlink("/opt/supermetry/current")
	return link + "/supermetry"
}

// run makes program the one that the service runs.
func (r *fakeRunner) run(program string) {
	r.program = program
	_ = r.fs.MkdirAll("/proc/4242", 0o755)
	_ = r.fs.Remove("/proc/4242/exe")
	_ = r.fs.Symlink(program, "/proc/4242/exe")
	// The kernel answers for a program whose file is gone, too.
	if _, err := r.fs.Stat("/proc/4242/exe"); err != nil {
		_ = r.fs.MkdirAll(filepath.Dir(program), 0o755)
		_ = r.fs.WriteFile(program, []byte(program), 0o755)
	}
}

type fakeBackup struct {
	request  BackupRequest
	verified bool
	schema   int64 // 0 means 149
	on       func()
}

func (b *fakeBackup) CreateAndVerify(_ context.Context, request BackupRequest) (appbackup.Result, error) {
	b.request = request
	if b.on != nil {
		b.on()
	}
	b.verified = true
	return appbackup.Result{Path: request.OutputPath, SchemaVersion: int(cmp.Or(b.schema, 149))}, nil
}

// upTo is a schema with every migration up to version.
func upTo(version int64) updatehelper.Schema {
	schema := updatehelper.Schema{Version: version, Migrations: []int64{}}
	for n := int64(1); n <= version; n++ {
		schema.Migrations = append(schema.Migrations, n)
	}
	return schema
}

type fakeProbe struct {
	marked    updatehelper.MarkedDays
	markedErr error
	applied   func() updatehelper.Schema // instead of every migration up to schema
	schema    int64
	schemaErr error
	schemaOf  func() (int64, error)
	check     func() (HealthStatus, error)
	statuses  []HealthStatus
}

func (p *fakeProbe) MarkedDays(context.Context) (updatehelper.MarkedDays, error) {
	return p.marked, p.markedErr
}

func (p *fakeProbe) CurrentSchema(context.Context) (updatehelper.Schema, error) {
	if p.applied != nil {
		return p.applied(), p.schemaErr
	}
	if p.schemaOf != nil {
		version, err := p.schemaOf()
		return upTo(version), err
	}
	return upTo(p.schema), p.schemaErr
}
func (p *fakeProbe) Check(context.Context, string) (HealthStatus, error) {
	if p.check != nil {
		return p.check()
	}
	if len(p.statuses) == 0 {
		return HealthStatus{}, errors.New("not ready")
	}
	status := p.statuses[0]
	if len(p.statuses) > 1 {
		p.statuses = p.statuses[1:]
	}
	return status, nil
}

type rootedFS struct {
	root            string
	chowns, lchowns []string
}

func (f *rootedFS) path(name string) string { return filepath.Join(f.root, filepath.Clean("/"+name)) }
func (f *rootedFS) logical(name string) string {
	if relative, err := filepath.Rel(f.root, name); err == nil {
		return "/" + filepath.ToSlash(relative)
	}
	return name
}
func (f *rootedFS) MkdirAll(name string, mode os.FileMode) error {
	return os.MkdirAll(f.path(name), mode)
}
func (f *rootedFS) Open(name string) (File, error) { return os.Open(f.path(name)) }
func (f *rootedFS) OpenFile(name string, flag int, mode os.FileMode) (File, error) {
	return os.OpenFile(f.path(name), flag, mode)
}
func (f *rootedFS) CreateTemp(dir, pattern string) (File, error) {
	return os.CreateTemp(f.path(dir), pattern)
}
func (f *rootedFS) Rename(oldName, newName string) error {
	return os.Rename(f.path(oldName), f.path(newName))
}
func (f *rootedFS) Remove(name string) error    { return os.Remove(f.path(name)) }
func (f *rootedFS) RemoveAll(name string) error { return os.RemoveAll(f.path(name)) }
func (f *rootedFS) Readlink(name string) (string, error) {
	value, err := os.Readlink(f.path(name))
	return f.logical(value), err
}
func (f *rootedFS) Symlink(oldName, newName string) error {
	return os.Symlink(f.path(oldName), f.path(newName))
}
func (f *rootedFS) Stat(name string) (os.FileInfo, error)     { return os.Stat(f.path(name)) }
func (f *rootedFS) Lstat(name string) (os.FileInfo, error)    { return os.Lstat(f.path(name)) }
func (f *rootedFS) Chmod(name string, mode os.FileMode) error { return os.Chmod(f.path(name), mode) }
func (f *rootedFS) Chown(name string, uid, gid int) error {
	f.chowns = append(f.chowns, name)
	return nil
}
func (f *rootedFS) Lchown(name string, uid, gid int) error {
	f.lchowns = append(f.lchowns, name)
	return nil
}
func (f *rootedFS) ReadFile(name string) ([]byte, error) { return os.ReadFile(f.path(name)) }
func (f *rootedFS) WriteFile(name string, data []byte, mode os.FileMode) error {
	return os.WriteFile(f.path(name), data, mode)
}
func (f *rootedFS) SyncDir(name string) error {
	directory, err := os.Open(f.path(name))
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

// The helper runs with a restrictive umask. The new version directory must stay enterable by
// the service user, or the restarted service cannot execute the binary and the update rolls back.
func TestBackendVersionSlotIsEnterableUnderRestrictiveUmask(t *testing.T) {
	previous := syscall.Umask(0o077)
	defer syscall.Umask(previous)
	backend, fixture := newFixture(t, release.Schema{Version: 150, RollbackCompatible: false})
	job := updatehelper.Job{ID: "12345678", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	for _, step := range []updatehelper.State{
		updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified,
		updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating,
	} {
		if err := backend.RunStep(context.Background(), step, job); err != nil {
			t.Fatalf("RunStep(%s): %v", step, err)
		}
	}
	info, err := fixture.fs.Stat("/opt/supermetry/versions/v1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("version slot mode = %o, want 755", got)
	}
}

func TestPreflightChecksFreeDiskSpace(t *testing.T) {
	t.Parallel()
	job := updatehelper.Job{ID: "12345678", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	for _, tt := range []struct {
		name    string
		free    uint64
		wantErr bool
	}{
		{name: "enough space", free: minFreeBytes},
		{name: "one byte short", free: minFreeBytes - 1, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			backend, _ := newFixture(t, release.Schema{Version: 150})
			backend.freeBytes = func(string) (uint64, error) { return tt.free, nil }
			err := backend.RunStep(context.Background(), updatehelper.StatePreflight, job)
			if (err != nil) != tt.wantErr {
				t.Fatalf("preflight error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// The helper or the whole server ends after activation has begun. With the
// server, systemd starts the version that the link names.
func TestInterruptedActivation(t *testing.T) {
	t.Parallel()
	const old, activated, other = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0", "/opt/supermetry/versions/v1.1.5"
	steps := []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating, updatehelper.StateRestarting, updatehelper.StateHealthCheck}
	for _, tt := range []struct {
		name    string
		saved   updatehelper.State
		link    string
		running bool
		schema  int64
		want    updatehelper.State
		after   string
		runs    bool
	}{
		{"before the link", updatehelper.StateActivating, old, false, 149, updatehelper.StateComplete, activated, true},
		{"before the link, server restarted", updatehelper.StateActivating, old, true, 149, updatehelper.StateFailed, old, true},
		{"after the link", updatehelper.StateActivating, activated, false, 149, updatehelper.StateComplete, activated, true},
		{"before the start", updatehelper.StateRestarting, activated, false, 149, updatehelper.StateComplete, activated, true},
		{"after the start", updatehelper.StateRestarting, activated, true, 150, updatehelper.StateComplete, activated, true},
		{"during the check", updatehelper.StateHealthCheck, activated, true, 149, updatehelper.StateComplete, activated, true},
		{"during the check, not running", updatehelper.StateHealthCheck, activated, false, 150, updatehelper.StateComplete, activated, true},
		{"another version runs", updatehelper.StateHealthCheck, other, true, 149, updatehelper.StateRecoveryRequired, other, true},
		{"another version is installed", updatehelper.StateActivating, other, false, 149, updatehelper.StateRecoveryRequired, other, false},
		{"newer schema", updatehelper.StateRestarting, activated, false, 151, updatehelper.StateRecoveryRequired, activated, false},
		{"old link, converted database", updatehelper.StateActivating, old, false, 150, updatehelper.StateRecoveryRequired, old, false},
	} {
		backend, fixture := newFixture(t, release.Schema{Version: 150})
		store := updatehelper.NewFileStore(t.TempDir())
		job := updatehelper.Job{ID: "12345684", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
		for _, step := range steps[:slices.Index(steps, updatehelper.StateActivating)] {
			if err := backend.RunStep(context.Background(), step, job); err != nil {
				t.Fatal(err)
			}
		}
		job.State = tt.saved
		if err := store.Save(job); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(fixture.fs.Remove("/opt/supermetry/current"), fixture.fs.Symlink(tt.link, "/opt/supermetry/current")); err != nil {
			t.Fatal(err)
		}
		fixture.runner.active, fixture.probe.schema = tt.running, tt.schema
		engine := updatehelper.Engine{Store: store, Backend: backend}
		got, err := engine.Recover(context.Background(), job.ID)
		link, _ := fixture.fs.Readlink("/opt/supermetry/current")
		if got.State != tt.want || link != tt.after || fixture.runner.active != tt.runs {
			t.Errorf("%s: job %s, link %s, running %t (%v)", tt.name, got.State, link, fixture.runner.active, err)
		}
	}
}

// A person points the version link to another version and starts it at some
// moment of the update. The helper neither stops it nor sets the link back.
func TestAnotherVersionDuringTheUpdate(t *testing.T) {
	t.Parallel()
	const other = "/opt/supermetry/versions/v1.1.5"
	for _, tt := range []struct {
		when string
		want updatehelper.State
		runs bool
	}{
		{"backup", updatehelper.StateFailed, true},
		{"stop", updatehelper.StateRecoveryRequired, false},
		{"health wait", updatehelper.StateRecoveryRequired, true},
		{"database wait after a restart", updatehelper.StateRecoveryRequired, true},
	} {
		backend, fixture := newFixture(t, release.Schema{Version: 150})
		now, repaired := time.Unix(0, 0), 0
		install := func(runs bool) {
			if err := errors.Join(fixture.fs.Remove("/opt/supermetry/current"), fixture.fs.Symlink(other, "/opt/supermetry/current")); err != nil {
				t.Fatal(err)
			}
			fixture.runner.program = ""
			fixture.runner.active, repaired = runs, len(serviceCommands(fixture.runner))
		}
		backend.healthTimeout, backend.pollInterval = 30*time.Second, time.Second
		backend.now = func() time.Time { return now }
		backend.sleep = func(_ context.Context, d time.Duration) error {
			if now = now.Add(d); tt.when == "health wait" && repaired == 0 && now.Sub(time.Unix(0, 0)) > 5*time.Minute {
				install(true)
			}
			return nil
		}
		fixture.runner.active = true
		fixture.probe.check = func() (HealthStatus, error) { return HealthStatus{}, updatehelper.ErrNoAnswer }
		fixture.backup.on = func() {
			if tt.when == "backup" {
				install(true)
			}
		}
		fixture.runner.on = func(operation string) error {
			if tt.when == "stop" && operation == "stop" && repaired == 0 {
				install(false)
				repaired = 1 // the stop itself
			}
			return nil
		}
		store := updatehelper.NewFileStore(t.TempDir())
		engine := updatehelper.Engine{Store: store, Backend: backend, Now: backend.now, Sleep: backend.sleep}
		job := updatehelper.Job{ID: "12345685", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
		if tt.when != "database wait after a restart" {
			job, _ = engine.Run(context.Background(), job)
		} else {
			for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating} {
				if err := backend.RunStep(context.Background(), step, job); err != nil {
					t.Fatal(err)
				}
			}
			job.State = updatehelper.StateRestarting
			if err := store.Save(job); err != nil {
				t.Fatal(err)
			}
			fixture.probe.schemaOf = func() (int64, error) { install(true); return 149, nil }
			job, _ = engine.Recover(context.Background(), job.ID)
		}
		link, err := fixture.fs.Readlink("/opt/supermetry/current")
		commands := serviceCommands(fixture.runner)
		if job.State != tt.want || link != other || fixture.runner.active != tt.runs || len(commands) != repaired {
			t.Errorf("%s: job %s, link %s, running %t, commands %v (%v)", tt.when, job.State, link, fixture.runner.active, commands, err)
		}
	}
}

// The way back reads the link again directly before it changes or starts anything.
func TestAnotherVersionDuringTheLastLook(t *testing.T) {
	t.Parallel()
	const old, activated, other = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0", "/opt/supermetry/versions/v1.1.5"
	for _, before := range []string{activated, old} {
		backend, fixture := newFixture(t, release.Schema{Version: 149})
		job := updatehelper.Job{ID: "12345687", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
		for _, step := range []updatehelper.State{updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup, updatehelper.StateStopping, updatehelper.StateActivating} {
			if err := backend.RunStep(context.Background(), step, job); err != nil {
				t.Fatal(err)
			}
			job.State = step
		}
		link := func(target string) {
			if err := errors.Join(fixture.fs.Remove("/opt/supermetry/current"), fixture.fs.Symlink(target, "/opt/supermetry/current")); err != nil {
				t.Fatal(err)
			}
		}
		link(before)
		looks, commands := 0, len(serviceCommands(fixture.runner))
		fixture.runner.onShow = func() error {
			if looks++; looks == 2 {
				link(other)
			}
			return nil
		}
		err := backend.Recover(context.Background(), updatehelper.RecoveryFailSafely, job)
		after, _ := fixture.fs.Readlink("/opt/supermetry/current")
		if !errors.Is(err, ErrRecoveryRequired) || looks != 2 || after != other || len(serviceCommands(fixture.runner)) != commands {
			t.Errorf("from %s: %v, link %s, looks %d, commands %v", before, err, after, looks, serviceCommands(fixture.runner)[commands:])
		}
	}
}

// systemd does not answer for a while just when the way back begins.
func TestRollbackAsksSystemdAgain(t *testing.T) {
	t.Parallel()
	backend, fixture := newFixture(t, release.Schema{Version: 149})
	runner := fixture.runner
	runner.active = true
	now, silent := time.Unix(0, 0), time.Time{}
	backend.healthTimeout, backend.pollInterval = 30*time.Second, 250*time.Millisecond
	backend.now = func() time.Time { return now }
	backend.sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	runner.onShow = func() error {
		if !silent.IsZero() && now.Sub(silent) < 15*time.Second {
			return errors.New("no answer")
		}
		return nil
	}
	fixture.probe.check = func() (HealthStatus, error) {
		if runner.program == "/opt/supermetry/versions/v1.2.0/supermetry" {
			if silent.IsZero() && now.Sub(time.Unix(0, 0)) >= 25*time.Second {
				silent = now
			}
			return HealthStatus{}, errors.New("status 503")
		}
		return HealthStatus{Version: "v1.1.0", SchemaVersion: 149}, nil
	}
	engine := updatehelper.Engine{Store: updatehelper.NewFileStore(t.TempDir()), Backend: backend, Now: backend.now, Sleep: backend.sleep}
	job, err := engine.Run(context.Background(), updatehelper.Job{ID: "12345688", TargetVersion: "v1.2.0", State: updatehelper.StateRequested})
	if job.State != updatehelper.StateFailed || runner.program != "/opt/supermetry/versions/v1.1.0/supermetry" || !runner.active || silent.IsZero() {
		t.Errorf("job %s, runs %q (%v)", job.State, runner.program, err)
	}
}

// The wait for systemd is limited by the clock, however long each call hangs, and
// calls without an answer do not use up the looks at an unclear process.
func TestLookIsLimitedByTheClock(t *testing.T) {
	t.Parallel()
	const old = "/opt/supermetry/versions/v1.1.0"
	job, state := updatehelper.Job{ID: "12345689", TargetVersion: "v1.2.0"}, persistedState{OldTarget: old}
	for name, test := range map[string]struct {
		hang    time.Duration // of each call that fails
		failed  int           // calls that fail first; after them comes an unclear answer
		atMost  time.Duration
		version string
	}{
		"every call hangs":            {hang: 25 * time.Second, failed: 1000, atMost: 51 * time.Second},
		"every call fails at once":    {failed: 1000, atMost: 31 * time.Second},
		"unclear after many failures": {failed: 20, atMost: 6 * time.Second, version: old},
	} {
		t.Run(name, func(t *testing.T) {
			backend, fixture := newFixture(t, release.Schema{Version: 149})
			runner := fixture.runner
			runner.active = true
			runner.run("/usr/bin/bash")
			start := time.Unix(0, 0)
			now, calls := start, 0
			backend.pollInterval = 250 * time.Millisecond
			backend.now = func() time.Time { return now }
			backend.sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
			runner.onShow = func() error {
				if calls++; calls <= test.failed {
					now = now.Add(test.hang)
					return errors.New("no answer")
				}
				if calls == test.failed+2 {
					runner.run(old + "/supermetry")
				}
				return nil
			}
			found, err := backend.look(t.Context(), job, state)
			if (err == nil) != (test.version != "") || found.version != test.version || now.Sub(start) > test.atMost {
				t.Fatalf("version %q, err %v after %s", found.version, err, now.Sub(start))
			}
		})
	}
}

// A person starts the previous version, or something else, during the update. The
// helper goes by the program that runs, and stops only the new version.
func TestStartByHandDuringTheUpdate(t *testing.T) {
	t.Parallel()
	const old, activated, other = "/opt/supermetry/versions/v1.1.0", "/opt/supermetry/versions/v1.2.0", "/opt/supermetry/versions/v1.1.5"
	noAnswer, busy := updatehelper.ErrNoAnswer, errors.New("status 503")
	for _, tt := range []struct {
		name     string
		when     string // during the health check, unless given
		link     string // that the person sets; "gone" removes it
		program  string // that the person starts
		stopped  bool   // the person leaves the service stopped
		starting bool
		answer   error // of the new version; nil is ready
		noDB     bool  // the database is away from then on
		state    updatehelper.State
		after    string // link; a file name for what runs, empty for nothing
		runs     string
		commands string // of the helper, after the person
	}{
		{name: "previous", link: old, program: old, answer: noAnswer, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "previous, new one not ready", link: old, program: old, answer: busy, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "previous, no database", link: old, program: old, answer: noAnswer, noDB: true, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "previous, new one not ready, no database", link: old, program: old, answer: busy, noDB: true, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "previous, between two starts", link: old, starting: true, answer: noAnswer, noDB: true, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "previous, file replaced", link: old, program: old + "/supermetry (deleted)", answer: noAnswer, noDB: true, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "only the link", link: old, answer: noAnswer, state: updatehelper.StateFailed, after: old, runs: old, commands: "stop start"},
		{name: "script and previous link", link: old, program: "/usr/bin/bash", answer: noAnswer, state: updatehelper.StateRecoveryRequired, after: old, runs: "/usr/bin/bash"},
		{name: "script", link: activated, program: "/usr/bin/bash", answer: busy, state: updatehelper.StateRecoveryRequired, after: activated, runs: "/usr/bin/bash"},
		{name: "script and ready", when: "start", program: "/usr/bin/bash", state: updatehelper.StateComplete, after: activated, runs: "/usr/bin/bash", commands: "start"},
		{name: "other program, same link", link: activated, program: other, answer: busy, state: updatehelper.StateRecoveryRequired, after: activated, runs: other},
		{name: "stops the new one", link: activated, stopped: true, answer: noAnswer, state: updatehelper.StateFailed, after: old, runs: old, commands: "start"},

		{name: "before the switch", when: "stopped", link: old, program: old, state: updatehelper.StateFailed, after: old, runs: old},
		{name: "before the switch, a script", when: "stopped", link: old, program: "/usr/bin/bash", state: updatehelper.StateRecoveryRequired, after: old, runs: "/usr/bin/bash"},
		{name: "directly before the start", when: "start", program: old, state: updatehelper.StateFailed, after: old, runs: old, commands: "start"},
		{name: "link to another one before the start", when: "save", link: other, stopped: true, state: updatehelper.StateRecoveryRequired, after: other},
		{name: "link gone before the start", when: "save", link: "gone", stopped: true, state: updatehelper.StateRecoveryRequired},
		{name: "link back before the start", when: "save", link: old, stopped: true, state: updatehelper.StateFailed, after: old, runs: old, commands: "start"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend, fixture := newFixture(t, release.Schema{Version: 149}) // no schema change
			runner := fixture.runner
			runner.active = true
			now, calls := time.Unix(0, 0), -1
			link := func() string { target, _ := fixture.fs.Readlink("/opt/supermetry/current"); return target }
			byHand := func() {
				calls = len(serviceCommands(runner))
				if tt.link != "" && tt.link != link() {
					_ = fixture.fs.Remove("/opt/supermetry/current")
					if tt.link != "gone" {
						_ = fixture.fs.Symlink(tt.link, "/opt/supermetry/current")
					}
				}
				runner.active, runner.starting = !tt.stopped, tt.starting
				if tt.program != "" {
					program := tt.program
					if strings.HasPrefix(filepath.Base(program), "v") {
						program += "/supermetry"
					}
					runner.run(program)
				}
				if tt.noDB {
					fixture.probe.schemaErr = errors.New("the database does not answer")
				}
			}
			backend.healthTimeout, backend.pollInterval = 30*time.Second, time.Second
			backend.now = func() time.Time { return now }
			backend.sleep = func(_ context.Context, d time.Duration) error {
				if now = now.Add(d); tt.when == "" && calls < 0 && now.Sub(time.Unix(0, 0)) > 10*time.Second {
					byHand()
				}
				return nil
			}
			runner.on = func(operation string) error {
				if operation == "start" && tt.when == "start" && calls < 0 {
					byHand()
					calls-- // this start
				}
				return nil
			}
			fixture.probe.check = func() (HealthStatus, error) {
				switch {
				case fixture.probe.schemaErr != nil || !runner.active:
					return HealthStatus{}, updatehelper.ErrNoAnswer
				case runner.program == activated+"/supermetry" && tt.answer != nil:
					return HealthStatus{}, tt.answer
				case runner.program == "/usr/bin/bash" && tt.answer != nil:
					return HealthStatus{}, tt.answer
				}
				return HealthStatus{Version: filepath.Base(link()), SchemaVersion: 149}, nil // as the real one, from the link
			}
			store := updatehelper.NewFileStore(t.TempDir())
			store.InjectFault = func(updatehelper.PersistPoint) error {
				if calls < 0 && (tt.when == "save" && link() == activated || tt.when == "stopped" && !runner.active) {
					byHand()
				}
				return nil
			}
			engine := updatehelper.Engine{Store: store, Backend: backend, Now: backend.now, Sleep: backend.sleep}
			job, err := engine.Run(context.Background(), updatehelper.Job{ID: "12345686", TargetVersion: "v1.2.0", State: updatehelper.StateRequested})
			if calls < 0 {
				t.Fatalf("nothing happened by hand: job %s (%v)", job.State, err)
			}
			var commands []string
			for _, call := range serviceCommands(runner)[calls:] {
				commands = append(commands, call.args[0])
			}
			runs := ""
			if runner.active {
				runs = runner.program
				if runner.starting {
					runs = runner.linked()
				}
				runs = strings.TrimSuffix(strings.TrimSuffix(runs, " (deleted)"), "/supermetry")
			}
			if job.State != tt.state || link() != tt.after || runs != tt.runs || strings.Join(commands, " ") != tt.commands {
				t.Errorf("job %s, link %q, runs %q, commands %v (%v)", job.State, link(), runs, commands, err)
			}
			// While the new version still runs without an answer, it may be converting the database.
			patient := errors.Is(tt.answer, updatehelper.ErrNoAnswer) && (tt.program == "" && !tt.starting || tt.program == "/usr/bin/bash")
			if took := now.Sub(time.Unix(0, 0)); took > 2*time.Minute && !patient {
				t.Errorf("took %s", took)
			}
		})
	}
}

func serviceCommands(runner *fakeRunner) []commandCall {
	return slices.DeleteFunc(slices.Clone(runner.calls), func(call commandCall) bool { return call.args[0] == "show" })
}
