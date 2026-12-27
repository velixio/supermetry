// Package updatebinary applies signed releases to installer-managed Linux
// binary deployments. It never invokes a shell and preserves the previous
// version slot for explicit recovery.
package updatebinary

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"supermetry/internal/appbackup"
	"supermetry/internal/updatehelper"
	"supermetry/internal/updater/release"
)

const (
	DefaultStagingDir = "/var/lib/supermetry-updater/staging"
	systemctlPath     = "/usr/bin/systemctl"
	maxBinaryBytes    = int64(512 << 20)
	maxUnclearLooks   = 10
	maxLookTime       = 30 * time.Second // a way back that gives up leaves the new version running
)

var ErrRecoveryRequired = updatehelper.ErrRecoveryRequired

type ReleaseClient interface {
	FetchManifest(context.Context, string) ([]byte, []byte, error)
	FetchArtifact(context.Context, string, release.Artifact, io.Writer) error
}

type File interface {
	io.Reader
	io.ReaderAt
	io.Writer
	io.Seeker
	io.Closer
	Stat() (os.FileInfo, error)
	Sync() error
	Chmod(os.FileMode) error
}

type FileSystem interface {
	MkdirAll(string, os.FileMode) error
	Open(string) (File, error)
	OpenFile(string, int, os.FileMode) (File, error)
	Rename(string, string) error
	Remove(string) error
	RemoveAll(string) error
	Readlink(string) (string, error)
	Symlink(string, string) error
	Stat(string) (os.FileInfo, error)
	Lstat(string) (os.FileInfo, error)
	Chmod(string, os.FileMode) error
	Chown(string, int, int) error
	Lchown(string, int, int) error
	ReadFile(string) ([]byte, error)
	WriteFile(string, []byte, os.FileMode) error
	SyncDir(string) error
}

type BackupRequest struct {
	Executable  string
	Environment []string
	OutputPath  string
	Version     string
}

type BackupCreator interface {
	CreateAndVerify(context.Context, BackupRequest) (appbackup.Result, error)
}

type HealthStatus struct {
	Version       string
	SchemaVersion int64
}

type Probe interface {
	Check(context.Context, string) (HealthStatus, error)
	CurrentSchema(context.Context) (updatehelper.Schema, error)
	MarkedDays(context.Context) (updatehelper.MarkedDays, error)
}

type Config struct {
	Descriptor     updatehelper.DeploymentDescriptor
	Client         ReleaseClient
	Keyring        release.Keyring
	Runner         updatehelper.Runner
	Filesystem     FileSystem
	Backup         BackupCreator
	Probe          Probe
	CurrentVersion string
	CurrentSchema  updatehelper.Schema
	Environment    []string
	GOOS           string
	GOARCH         string
	StagingDir     string
	PollInterval   time.Duration
	HealthTimeout  time.Duration
	Now            func() time.Time
	Sleep          func(context.Context, time.Duration) error
	// FreeBytes reports available space for a path; when nil the disk-space check is skipped.
	FreeBytes func(string) (uint64, error)
}

type Backend struct {
	descriptor     updatehelper.DeploymentDescriptor
	client         ReleaseClient
	keyring        release.Keyring
	runner         updatehelper.Runner
	fs             FileSystem
	backup         BackupCreator
	probe          Probe
	currentVersion string
	currentSchema  updatehelper.Schema
	environment    []string
	goos           string
	goarch         string
	stagingDir     string
	pollInterval   time.Duration
	healthTimeout  time.Duration
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
	freeBytes      func(string) (uint64, error)
}

func New(config Config) (*Backend, error) {
	if err := config.Descriptor.Validate(); err != nil {
		return nil, fmt.Errorf("deployment descriptor: %w", err)
	}
	if config.Descriptor.Mode != updatehelper.DeploymentBinary {
		return nil, errors.New("binary updater requires a binary deployment descriptor")
	}
	if config.Client == nil || config.Runner == nil || config.Filesystem == nil || config.Backup == nil || config.Probe == nil {
		return nil, errors.New("binary updater dependencies are incomplete")
	}
	// An interrupted job has its version in the saved state.
	if config.CurrentVersion != "" && !stableVersion(config.CurrentVersion) {
		return nil, errors.New("current version must be a canonical stable semantic version")
	}
	if config.CurrentSchema.Version < 0 {
		return nil, errors.New("current schema version cannot be negative")
	}
	if config.GOOS == "" {
		config.GOOS = runtime.GOOS
	}
	if config.GOARCH == "" {
		config.GOARCH = runtime.GOARCH
	}
	if config.GOOS != "linux" {
		return nil, errors.New("binary updater supports Linux only")
	}
	if config.StagingDir == "" {
		config.StagingDir = DefaultStagingDir
	}
	if !filepath.IsAbs(config.StagingDir) || filepath.Clean(config.StagingDir) != config.StagingDir {
		return nil, errors.New("staging directory must be an absolute clean path")
	}
	if config.PollInterval <= 0 {
		config.PollInterval = 250 * time.Millisecond
	}
	if config.HealthTimeout <= 0 {
		config.HealthTimeout = 30 * time.Second
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Sleep == nil {
		config.Sleep = sleepContext
	}
	return &Backend{
		descriptor: config.Descriptor, client: config.Client, keyring: config.Keyring,
		runner: config.Runner, fs: config.Filesystem, backup: config.Backup, probe: config.Probe,
		currentVersion: config.CurrentVersion, currentSchema: config.CurrentSchema,
		environment: append([]string(nil), config.Environment...), goos: config.GOOS, goarch: config.GOARCH,
		stagingDir: config.StagingDir, pollInterval: config.PollInterval, healthTimeout: config.HealthTimeout,
		now: config.Now, sleep: config.Sleep, freeBytes: config.FreeBytes,
	}, nil
}

func (b *Backend) RunStep(ctx context.Context, step updatehelper.State, job updatehelper.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := job.Validate(); err != nil {
		return fmt.Errorf("validate update job: %w", err)
	}
	switch step {
	case updatehelper.StatePreflight:
		return b.preflight(job)
	case updatehelper.StateDownload:
		return b.download(ctx, job)
	case updatehelper.StateArtifactVerified:
		return b.verifyAndExtract(ctx, job)
	case updatehelper.StateStopping:
		state, err := b.loadState(job)
		if err == nil {
			err = b.expectLink(state.OldTarget)
		}
		if err != nil {
			return errors.Join(updatehelper.ErrNothingStopped, err)
		}
		return b.service(ctx, "stop")
	case updatehelper.StateBackup:
		return b.createBackup(ctx, job)
	case updatehelper.StateActivating:
		return b.activate(ctx, job)
	case updatehelper.StateRestarting:
		link, err := b.currentTarget()
		if err == nil && link != b.activated(job) {
			err = errors.New("the version link was changed during the update")
		}
		if err == nil {
			err = b.service(ctx, "start")
		}
		if err != nil {
			return b.rollback(ctx, job, err)
		}
		return nil
	case updatehelper.StateHealthCheck:
		return b.waitForJobVersion(ctx, job)
	default:
		return fmt.Errorf("unsupported binary update step %q", step)
	}
}

// Recover starts the previous version again if nothing runs, and the version
// link and the schema are as the update left them.
func (b *Backend) Recover(ctx context.Context, action updatehelper.RecoveryAction, job updatehelper.Job) error {
	if action != updatehelper.RecoveryFailSafely {
		return fmt.Errorf("unsupported binary recovery action %q", action)
	}
	state, err := b.loadState(job)
	if err != nil {
		return errors.Join(ErrRecoveryRequired, err)
	}
	unsafe := func(err error) error { return errors.Join(ErrRecoveryRequired, err) }
	before, err := b.schemaBefore(job, state)
	if err != nil {
		return unsafe(err)
	}
	service, err := b.look(ctx, job, state)
	if err == nil && !service.running {
		var liveSchema updatehelper.Schema
		if liveSchema, err = b.probe.CurrentSchema(ctx); err != nil {
			return fmt.Errorf("read current database schema: %w", err)
		}
		if !before.Same(liveSchema) && (!state.Manifest.Schema.RollbackCompatible || liveSchema.Version > state.Manifest.Schema.Version) {
			return unsafe(errors.New(before.Change(liveSchema)))
		}
		if err := before.CheckMarks(ctx, liveSchema, "the previous version", b.probe.MarkedDays); err != nil {
			return err
		}
		service, err = b.look(ctx, job, state)
	}
	beforeActivation := job.State == updatehelper.StateStopping || job.State == updatehelper.StateBackup
	switch {
	case err != nil:
		return err
	case service.running && service.version == state.OldTarget:
		return b.keepPrevious(job, state)
	case service.running && service.version == "" && service.link == state.OldTarget && beforeActivation:
		return nil
	case service.running:
		return unsafe(errNotOurs)
	case service.link == b.activated(job) && job.State != updatehelper.StateStopping:
		if err := b.expectLink(service.link); err != nil {
			return err
		}
		if err := b.switchCurrent(job, state.OldTarget); err != nil {
			return fmt.Errorf("restore previous version: %w", err)
		}
	case service.link != state.OldTarget:
		return unsafe(errors.New("the version link points to another version"))
	}
	if err := b.expectLink(state.OldTarget); err != nil {
		return err
	}
	if err := b.service(ctx, "start"); err != nil {
		return err
	}
	if err := b.waitForVersion(ctx, job, state, state.OldTarget, state.CurrentVersion, nil); err != nil {
		return unsafe(fmt.Errorf("verify recovered version: %w", err))
	}
	return nil
}

// CheckResume lets an interrupted activation go on only if the host is as the
// updater left it. Then the start and the check of the new version, and a
// rollback, can be repeated.
func (b *Backend) CheckResume(ctx context.Context, job updatehelper.Job) error {
	unsafe := func(err error) error { return errors.Join(ErrRecoveryRequired, err) }
	state, err := b.loadVerifiedState(job)
	if err != nil {
		return unsafe(err)
	}
	before, err := b.schemaBefore(job, state)
	if err != nil {
		return unsafe(err)
	}
	var service runningService
	look := func() error {
		if service, err = b.look(ctx, job, state); err != nil {
			return err
		}
		if err := b.expectLink(state.OldTarget, b.activated(job)); err != nil {
			return err
		}
		switch {
		case !service.running:
			return nil
		case service.version == state.OldTarget:
			if err := b.keepPrevious(job, state); err != nil {
				return err
			}
			return errors.Join(updatehelper.ErrRolledBack, errPreviousRuns)
		case service.link != b.activated(job) || service.version != "" && service.version != b.activated(job):
			return unsafe(errNotOurs)
		}
		return nil
	}
	if err := look(); err != nil {
		return err
	}
	schema, err := b.probe.CurrentSchema(ctx)
	if err != nil {
		return fmt.Errorf("read current database schema: %w", err)
	}
	if err := look(); err != nil { // it may have taken a while
		return err
	}
	ours := before.KeptIn(schema) && schema.Version <= state.Manifest.Schema.Version
	if service.link == state.OldTarget && !state.Manifest.Schema.RollbackCompatible {
		ours = before.Same(schema)
	}
	if !ours {
		return unsafe(fmt.Errorf("schema %d belongs to another version: %s", schema.Version, before.Change(schema)))
	}
	return nil
}

func (b *Backend) activated(job updatehelper.Job) string {
	return filepath.Join(b.descriptor.VersionsDir, job.TargetVersion)
}

// expectLink returns ErrRecoveryRequired if the version link points elsewhere,
// because a person has changed it. It comes directly before every change: only a
// change within that moment, or while systemd carries out the command, is missed.
func (b *Backend) expectLink(targets ...string) error {
	link, err := b.currentTarget()
	if err == nil && !slices.Contains(targets, link) {
		err = errors.New("another version was installed during the update")
	}
	if err != nil {
		return errors.Join(ErrRecoveryRequired, err)
	}
	return nil
}

// runningService is what systemd runs, and where the version link points.
type runningService struct {
	running  bool   // or about to
	version  string // directory of the running version, empty if that is not clear
	link     string
	active   bool
	restarts string // how often systemd had to start it again
}

var (
	errPreviousRuns = errors.New("the previous version already runs again")
	errNotOurs      = errors.New("another version runs, or it is not clear which one; it was not stopped")
)

// look asks a few times until it is clear what runs, and longer if systemd does
// not answer. A process that has just been started, for example, is not
// Supermetry yet.
func (b *Backend) look(ctx context.Context, job updatehelper.Job, state persistedState) (runningService, error) {
	deadline := b.now().Add(maxLookTime)
	for unclear := 0; ; {
		found, err := b.lookOnce(ctx, job, state)
		if err == nil {
			if !found.running || found.version == state.OldTarget || found.version == b.activated(job) {
				return found, nil
			}
			unclear++
		}
		if unclear == maxUnclearLooks || errors.Is(err, ErrRecoveryRequired) || !b.now().Before(deadline) {
			return found, err
		}
		if err := b.sleep(ctx, b.pollInterval); err != nil {
			return runningService{}, err
		}
	}
}

func (b *Backend) lookOnce(ctx context.Context, job updatehelper.Job, state persistedState) (runningService, error) {
	link, err := b.currentTarget()
	if err != nil {
		return runningService{}, errors.Join(ErrRecoveryRequired, err)
	}
	result, err := b.runner.Run(ctx, systemctlPath, []string{"show", "--property=ActiveState,NRestarts,MainPID", b.descriptor.ServiceName}, updatehelper.RunOptions{})
	status := map[string]string{}
	for line := range strings.Lines(string(result.Stdout)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		status[name] = value
	}
	if err != nil || result.ExitCode != 0 || status["ActiveState"] == "" {
		return runningService{}, errors.Join(errors.New("read the state of the service"), err)
	}
	found := runningService{running: true, link: link, active: status["ActiveState"] == "active", restarts: status["NRestarts"]}
	pid, _ := strconv.Atoi(status["MainPID"])
	switch state := status["ActiveState"]; {
	case state == "deactivating":
		return found, errors.New("the service is still stopping")
	case state == "inactive" || state == "failed":
		found.running = false
		return found, nil
	case state == "activating" && pid == 0:
		found.version = link // systemd will start it
		return found, nil
	case pid == 0:
		return found, nil
	}
	found.version, err = b.versionOf(pid, state.OldTarget, b.activated(job))
	return found, err
}

// versionOf returns the version directory that the program of a process is from,
// or nothing, for example for a script that starts Supermetry.
func (b *Backend) versionOf(pid int, candidates ...string) (string, error) {
	program := fmt.Sprintf("/proc/%d/exe", pid)
	running, err := b.fs.Stat(program)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("the process of the service has ended")
	}
	if err != nil {
		return "", nil
	}
	for _, directory := range candidates {
		if installed, err := b.fs.Stat(filepath.Join(directory, "supermetry")); err == nil && os.SameFile(running, installed) {
			return directory, nil
		}
	}
	// The file may have been replaced since the start.
	name, err := b.fs.Readlink(program)
	name = strings.TrimSuffix(name, " (deleted)")
	if err != nil || filepath.Base(name) != "supermetry" || !within(b.descriptor.VersionsDir, filepath.Dir(name)) {
		return "", nil
	}
	return filepath.Dir(name), nil
}

// keepPrevious leaves the previous version alone, which a person has started
// again, and makes sure that the next start does not run the new one.
func (b *Backend) keepPrevious(job updatehelper.Job, state persistedState) error {
	link, err := b.currentTarget()
	switch {
	case err != nil:
		return errors.Join(ErrRecoveryRequired, err)
	case link == state.OldTarget:
		return nil
	case link != b.activated(job) || job.State == updatehelper.StateStopping:
		return errors.Join(ErrRecoveryRequired, errors.New("the version link points to another version"))
	}
	if err := b.switchCurrent(job, state.OldTarget); err != nil {
		return errors.Join(ErrRecoveryRequired, fmt.Errorf("restore the version link: %w", err))
	}
	return nil
}

func (b *Backend) currentTarget() (string, error) {
	target, err := b.fs.Readlink(b.descriptor.CurrentLink)
	if err != nil {
		return "", fmt.Errorf("read current version link: %w", err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(b.descriptor.CurrentLink), target)
	}
	return filepath.Clean(target), nil
}

type persistedState struct {
	CurrentVersion string           `json:"current_version"`
	CurrentSchema  int64            `json:"current_schema"`
	OldTarget      string           `json:"old_target"`
	Manifest       release.Manifest `json:"manifest"`
	Artifact       release.Artifact `json:"artifact"`
	BinarySHA256   string           `json:"binary_sha256"`
	BackupPath     string           `json:"backup_path"`
}

func (b *Backend) preflight(job updatehelper.Job) error {
	if b.currentVersion == "" {
		return errors.New("current version is unknown")
	}
	if err := b.fs.RemoveAll(b.jobDir(job)); err != nil {
		return fmt.Errorf("clear update staging: %w", err)
	}
	if err := b.fs.MkdirAll(b.jobDir(job), 0o700); err != nil {
		return fmt.Errorf("create update staging: %w", err)
	}
	if err := b.fs.Chown(b.jobDir(job), 0, 0); err != nil {
		return fmt.Errorf("own update staging: %w", err)
	}
	info, err := b.fs.Lstat(b.descriptor.CurrentLink)
	if err != nil {
		return fmt.Errorf("inspect current version link: %w", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return errors.New("current version path is not a symlink")
	}
	target, err := b.currentTarget()
	if err != nil {
		return err
	}
	if !within(b.descriptor.VersionsDir, target) {
		return errors.New("current version link escapes versions directory")
	}
	binary := filepath.Join(target, "supermetry")
	binaryInfo, err := b.fs.Stat(binary)
	if err != nil {
		return fmt.Errorf("inspect current binary: %w", err)
	}
	if !binaryInfo.Mode().IsRegular() || binaryInfo.Mode().Perm()&0o111 == 0 {
		return errors.New("current binary is not a regular executable file")
	}
	if err := b.requireFreeSpace(); err != nil {
		return err
	}
	migrations, err := b.currentSchema.EncodeMigrations()
	if err != nil {
		return err
	}
	if err := b.writeAtomic(b.migrationsPath(job), migrations, 0o600); err != nil {
		return fmt.Errorf("preserve the list of migrations: %w", err)
	}
	return b.saveState(job, persistedState{CurrentVersion: b.currentVersion, CurrentSchema: b.currentSchema.Version, OldTarget: target})
}

// minFreeBytes covers the downloaded archive, its extracted binary and the new version slot
// with generous headroom; the database backup is checked separately by the backup creator.
const minFreeBytes = 512 << 20

func (b *Backend) requireFreeSpace() error {
	if b.freeBytes == nil {
		return nil
	}
	for _, dir := range []string{b.descriptor.VersionsDir, b.stagingDir} {
		free, err := b.freeBytes(dir)
		if err != nil {
			return fmt.Errorf("check free disk space: %w", err)
		}
		if free < minFreeBytes {
			return fmt.Errorf("not enough free disk space in %s: %d MiB available, %d MiB required", dir, free>>20, uint64(minFreeBytes)>>20)
		}
	}
	return nil
}

func (b *Backend) download(ctx context.Context, job updatehelper.Job) error {
	state, err := b.loadState(job)
	if err != nil {
		return err
	}
	manifestBytes, signatureBytes, err := b.client.FetchManifest(ctx, job.TargetVersion)
	if err != nil {
		return err
	}
	manifest, err := b.keyring.Verify(manifestBytes, signatureBytes)
	if err != nil {
		return fmt.Errorf("verify release manifest: %w", err)
	}
	if manifest.Version != job.TargetVersion {
		return errors.New("release manifest version does not match requested target")
	}
	artifact, err := release.SelectArtifact(manifest, state.CurrentVersion, b.goos, b.goarch)
	if err != nil {
		return fmt.Errorf("select release artifact: %w", err)
	}
	if err := b.writeAtomic(b.manifestPath(job), manifestBytes, 0o600); err != nil {
		return err
	}
	if err := b.writeAtomic(b.signaturePath(job), signatureBytes, 0o600); err != nil {
		return err
	}
	partial := b.archivePath(job) + ".partial"
	_ = b.fs.Remove(partial)
	file, err := b.fs.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create staged artifact: %w", err)
	}
	bounded := &boundedWriter{writer: file, remaining: artifact.Size}
	fetchErr := b.client.FetchArtifact(ctx, job.TargetVersion, artifact, bounded)
	syncErr := file.Sync()
	closeErr := file.Close()
	if fetchErr != nil || bounded.remaining != 0 || syncErr != nil || closeErr != nil {
		_ = b.fs.Remove(partial)
		if fetchErr == nil && bounded.remaining != 0 {
			fetchErr = errors.New("release artifact size mismatch")
		}
		return fmt.Errorf("stage release artifact: %w", errors.Join(fetchErr, syncErr, closeErr))
	}
	if err := b.fs.Chown(partial, 0, 0); err != nil {
		_ = b.fs.Remove(partial)
		return fmt.Errorf("own staged artifact: %w", err)
	}
	if err := b.fs.Rename(partial, b.archivePath(job)); err != nil {
		_ = b.fs.Remove(partial)
		return fmt.Errorf("publish staged artifact: %w", err)
	}
	if err := b.fs.SyncDir(b.jobDir(job)); err != nil {
		return fmt.Errorf("sync staged artifact directory: %w", err)
	}
	state.Manifest, state.Artifact = manifest, artifact
	return b.saveState(job, state)
}

func (b *Backend) verifyAndExtract(ctx context.Context, job updatehelper.Job) error {
	state, err := b.loadVerifiedState(job)
	if err != nil {
		return err
	}
	archive, err := b.fs.Open(b.archivePath(job))
	if err != nil {
		return fmt.Errorf("open staged artifact: %w", err)
	}
	validateErr := release.ValidateArchive(ctx, archive, state.Artifact)
	closeErr := archive.Close()
	if validateErr != nil || closeErr != nil {
		return errors.Join(validateErr, closeErr)
	}
	archive, err = b.fs.Open(b.archivePath(job))
	if err != nil {
		return err
	}
	digest, extractErr := b.extractBinary(ctx, archive, b.binaryPath(job))
	closeErr = archive.Close()
	if extractErr != nil || closeErr != nil {
		return errors.Join(extractErr, closeErr)
	}
	state.BinarySHA256 = digest
	return b.saveState(job, state)
}

func (b *Backend) createBackup(ctx context.Context, job updatehelper.Job) error {
	state, err := b.loadVerifiedState(job)
	if err != nil {
		return err
	}
	if err := b.fs.MkdirAll(b.descriptor.BackupDir, 0o700); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}
	if err := b.fs.Chown(b.descriptor.BackupDir, 0, 0); err != nil {
		return fmt.Errorf("own backup directory: %w", err)
	}
	output := filepath.Join(b.descriptor.BackupDir, "supermetry-pre-update-"+job.ID+".tar.gz")
	result, err := b.backup.CreateAndVerify(ctx, BackupRequest{
		Executable: filepath.Join(state.OldTarget, "supermetry"), Environment: append([]string(nil), b.environment...),
		OutputPath: output, Version: state.CurrentVersion,
	})
	if err != nil {
		return fmt.Errorf("create mandatory database backup: %w", err)
	}
	if result.Path != output || int64(result.SchemaVersion) != state.CurrentSchema {
		return errors.New("verified backup does not match the current deployment schema")
	}
	state.BackupPath = result.Path
	return b.saveState(job, state)
}

func (b *Backend) activate(ctx context.Context, job updatehelper.Job) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	state, err := b.loadVerifiedState(job)
	if err != nil {
		return err
	}
	if state.BackupPath == "" {
		return errors.New("mandatory verified backup is missing")
	}
	target := b.activated(job)
	if info, statErr := b.fs.Stat(filepath.Join(target, "supermetry")); statErr == nil && info.Mode().IsRegular() {
		digest, hashErr := b.hashFile(ctx, filepath.Join(target, "supermetry"))
		if hashErr != nil {
			return hashErr
		}
		if digest != state.BinarySHA256 {
			return errors.New("existing target version slot contains a different binary")
		}
	} else if statErr == nil || !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("inspect target version slot: %w", statErr)
	} else {
		temporary := target + ".partial-" + job.ID
		if err := b.fs.RemoveAll(temporary); err != nil {
			return err
		}
		if err := b.fs.MkdirAll(temporary, 0o755); err != nil {
			return fmt.Errorf("create version slot: %w", err)
		}
		// The helper runs with a restrictive umask, which MkdirAll applies; the service user
		// must be able to enter the slot to run the new binary.
		if err := b.fs.Chmod(temporary, 0o755); err != nil {
			return fmt.Errorf("set version slot mode: %w", err)
		}
		if err := b.fs.Chown(temporary, 0, 0); err != nil {
			return fmt.Errorf("own version slot: %w", err)
		}
		if err := b.copyBinary(ctx, b.binaryPath(job), filepath.Join(temporary, "supermetry")); err != nil {
			_ = b.fs.RemoveAll(temporary)
			return err
		}
		if err := b.fs.Rename(temporary, target); err != nil {
			_ = b.fs.RemoveAll(temporary)
			return fmt.Errorf("publish version slot: %w", err)
		}
		if err := b.fs.SyncDir(b.descriptor.VersionsDir); err != nil {
			return fmt.Errorf("sync versions directory: %w", err)
		}
	}
	// A person may have started the service since the updater stopped it.
	service, err := b.look(ctx, job, state)
	switch {
	case err != nil:
		return err
	case service.running && service.version == state.OldTarget:
		if err := b.keepPrevious(job, state); err != nil {
			return err
		}
		return errors.Join(updatehelper.ErrRolledBack, errPreviousRuns)
	case service.running && service.link != target:
		return errors.Join(ErrRecoveryRequired, errNotOurs)
	}
	if err := b.expectLink(state.OldTarget, target); err != nil {
		return err
	}
	return b.switchCurrent(job, target)
}

func (b *Backend) service(ctx context.Context, operation string) error {
	result, err := b.runner.Run(ctx, systemctlPath, []string{operation, b.descriptor.ServiceName}, updatehelper.RunOptions{})
	if err != nil {
		return fmt.Errorf("systemctl %s: %w", operation, err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("systemctl %s exited with status %d", operation, result.ExitCode)
	}
	return nil
}

// waitForVersion waits until the version in the directory target runs and is ready.
func (b *Backend) waitForVersion(ctx context.Context, job updatehelper.Job, state persistedState, target, expected string, expectedSchema *int64) error {
	latest := b.now().Add(max(b.healthTimeout, updatehelper.MaxHealthTimeout))
	deadline := b.now().Add(b.healthTimeout)
	var lastErr error
	first, firstErr := b.lookOnce(ctx, job, state)
	for {
		status, err := b.probe.Check(ctx, b.descriptor.ReadinessURL)
		service, serviceErr := b.lookOnce(ctx, job, state)
		if serviceErr == nil && service.running && service.version != "" && service.version != target {
			return fmt.Errorf("%s runs instead of %s", filepath.Base(service.version), expected)
		}
		switch {
		case err != nil:
			lastErr = errors.Join(err, serviceErr)
		case status.Version != expected || expectedSchema != nil && status.SchemaVersion != *expectedSchema:
			lastErr = fmt.Errorf("reported version %q schema %d", status.Version, status.SchemaVersion)
		case serviceErr != nil || !service.running:
			lastErr = errors.Join(errors.New("the service does not run"), serviceErr)
		default:
			return nil
		}
		if errors.Is(err, updatehelper.ErrNoAnswer) && serviceErr == nil {
			// A version that runs without an answer may be converting the database.
			if firstErr != nil {
				first, firstErr = service, nil
			} else if service.active && service.restarts == first.restarts {
				deadline = b.now().Add(b.healthTimeout)
			}
		}
		if now := b.now(); !now.Before(deadline) || !now.Before(latest) {
			return fmt.Errorf("readiness did not report exact version %s: %w", expected, lastErr)
		}
		if err := b.sleep(ctx, b.pollInterval); err != nil {
			return err
		}
	}
}

func (b *Backend) waitForJobVersion(ctx context.Context, job updatehelper.Job) error {
	state, err := b.loadVerifiedState(job)
	if err != nil {
		return err
	}
	healthErr := b.waitForVersion(ctx, job, state, b.activated(job), job.TargetVersion, &state.Manifest.Schema.Version)
	if healthErr == nil {
		return nil
	}
	return b.rollback(ctx, job, healthErr)
}

// rollback starts the previous version again, unless the new one changed the schema.
func (b *Backend) rollback(ctx context.Context, job updatehelper.Job, cause error) error {
	if ctx.Err() != nil {
		return cause // the helper is stopping
	}
	state, err := b.loadState(job)
	if err != nil {
		return errors.Join(ErrRecoveryRequired, err, cause)
	}
	service, err := b.look(ctx, job, state)
	if err == nil {
		err = b.expectLink(state.OldTarget, b.activated(job))
	}
	switch {
	case err != nil:
		return errors.Join(err, cause)
	case service.running && service.version == state.OldTarget:
		// A person has put it back. Stopped, it could not start without the database.
		if err := b.keepPrevious(job, state); err != nil {
			return errors.Join(err, cause)
		}
		return errors.Join(updatehelper.ErrRolledBack, errPreviousRuns, cause)
	case service.running && service.version != b.activated(job):
		return errors.Join(ErrRecoveryRequired, errNotOurs, cause)
	case service.running:
		// Stopped first, the new version cannot change the schema after it was read.
		if err := b.service(ctx, "stop"); err != nil {
			return errors.Join(fmt.Errorf("stop failed release: %w", err), cause)
		}
	}
	if err := b.Recover(ctx, updatehelper.RecoveryFailSafely, job); err != nil {
		return errors.Join(err, cause)
	}
	return errors.Join(updatehelper.ErrRolledBack, cause)
}

func stableVersion(value string) bool {
	return semver.IsValid(value) && semver.Canonical(value) == value && semver.Prerelease(value) == ""
}

func within(parent, child string) bool {
	relative, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func (b *Backend) jobDir(job updatehelper.Job) string { return filepath.Join(b.stagingDir, job.ID) }
func (b *Backend) statePath(job updatehelper.Job) string {
	return filepath.Join(b.jobDir(job), "state.json")
}
func (b *Backend) migrationsPath(job updatehelper.Job) string {
	return filepath.Join(b.jobDir(job), "migrations.json")
}
func (b *Backend) manifestPath(job updatehelper.Job) string {
	return filepath.Join(b.jobDir(job), "release-manifest.json")
}
func (b *Backend) signaturePath(job updatehelper.Job) string {
	return filepath.Join(b.jobDir(job), "release-manifest.json.sig")
}
func (b *Backend) archivePath(job updatehelper.Job) string {
	return filepath.Join(b.jobDir(job), "artifact")
}
func (b *Backend) binaryPath(job updatehelper.Job) string {
	return filepath.Join(b.jobDir(job), "supermetry")
}

// schemaBefore is the schema that the previous version ran with.
func (b *Backend) schemaBefore(job updatehelper.Job, state persistedState) (updatehelper.Schema, error) {
	before := updatehelper.Schema{Version: state.CurrentSchema}
	data, err := b.fs.ReadFile(b.migrationsPath(job))
	if errors.Is(err, os.ErrNotExist) {
		return before, nil // an older helper began this job
	}
	if err != nil {
		return before, fmt.Errorf("read the preserved list of migrations: %w", err)
	}
	return before.WithMigrations(data)
}

func (b *Backend) saveState(job updatehelper.Job, state persistedState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return b.writeAtomic(b.statePath(job), data, 0o600)
}

func (b *Backend) loadState(job updatehelper.Job) (persistedState, error) {
	data, err := b.fs.ReadFile(b.statePath(job))
	if err != nil {
		return persistedState{}, fmt.Errorf("read update state: %w", err)
	}
	if len(data) > 1<<20 {
		return persistedState{}, errors.New("update state is too large")
	}
	var state persistedState
	decoder := json.NewDecoder(bytesReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return persistedState{}, fmt.Errorf("decode update state: %w", err)
	}
	return state, nil
}

func (b *Backend) loadVerifiedState(job updatehelper.Job) (persistedState, error) {
	state, err := b.loadState(job)
	if err != nil {
		return state, err
	}
	manifestBytes, err := b.fs.ReadFile(b.manifestPath(job))
	if err != nil {
		return state, fmt.Errorf("read staged manifest: %w", err)
	}
	signatureBytes, err := b.fs.ReadFile(b.signaturePath(job))
	if err != nil {
		return state, fmt.Errorf("read staged signature: %w", err)
	}
	manifest, err := b.keyring.Verify(manifestBytes, signatureBytes)
	if err != nil {
		return state, fmt.Errorf("reverify staged manifest: %w", err)
	}
	if manifest.Version != job.TargetVersion || manifest.Version != state.Manifest.Version {
		return state, errors.New("staged manifest does not match update job")
	}
	artifact, err := release.SelectArtifact(manifest, state.CurrentVersion, b.goos, b.goarch)
	if err != nil {
		return state, err
	}
	if artifact != state.Artifact {
		return state, errors.New("staged artifact metadata changed")
	}
	state.Manifest = manifest
	return state, nil
}

func (b *Backend) writeAtomic(name string, data []byte, mode os.FileMode) error {
	temporary := name + ".partial"
	_ = b.fs.Remove(temporary)
	if err := b.fs.WriteFile(temporary, data, mode); err != nil {
		return err
	}
	if err := b.fs.Chown(temporary, 0, 0); err != nil {
		_ = b.fs.Remove(temporary)
		return err
	}
	if err := b.fs.Rename(temporary, name); err != nil {
		_ = b.fs.Remove(temporary)
		return err
	}
	return b.fs.SyncDir(filepath.Dir(name))
}

func (b *Backend) extractBinary(ctx context.Context, input io.Reader, destination string) (string, error) {
	gz, err := gzip.NewReader(input)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tarReader := tar.NewReader(gz)
	partial := destination + ".partial"
	_ = b.fs.Remove(partial)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if header.Name != "supermetry" {
			continue
		}
		if header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeRegA {
			return "", errors.New("release binary is not a regular file")
		}
		if header.Size <= 0 || header.Size > maxBinaryBytes {
			return "", errors.New("release binary has invalid size")
		}
		file, err := b.fs.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
		if err != nil {
			return "", err
		}
		hasher := sha256.New()
		written, copyErr := io.CopyN(io.MultiWriter(file, hasher), &contextReader{ctx: ctx, reader: tarReader}, header.Size)
		syncErr := file.Sync()
		closeErr := file.Close()
		if copyErr != nil || written != header.Size || syncErr != nil || closeErr != nil {
			_ = b.fs.Remove(partial)
			return "", errors.Join(copyErr, syncErr, closeErr)
		}
		if err := b.fs.Chmod(partial, 0o755); err != nil {
			_ = b.fs.Remove(partial)
			return "", err
		}
		if err := b.fs.Chown(partial, 0, 0); err != nil {
			_ = b.fs.Remove(partial)
			return "", err
		}
		if err := b.fs.Rename(partial, destination); err != nil {
			_ = b.fs.Remove(partial)
			return "", err
		}
		return hex.EncodeToString(hasher.Sum(nil)), nil
	}
	return "", errors.New("release archive is missing supermetry binary")
}

func (b *Backend) copyBinary(ctx context.Context, source, destination string) error {
	input, err := b.fs.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := b.fs.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, &contextReader{ctx: ctx, reader: input})
	syncErr := output.Sync()
	closeErr := output.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := b.fs.Chmod(destination, 0o755); err != nil {
		return err
	}
	return b.fs.Chown(destination, 0, 0)
}

func (b *Backend) hashFile(ctx context.Context, name string) (string, error) {
	file, err := b.fs.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, &contextReader{ctx: ctx, reader: file}); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func (b *Backend) switchCurrent(job updatehelper.Job, target string) error {
	if !within(b.descriptor.VersionsDir, target) {
		return errors.New("recovery target escapes versions directory")
	}
	temporary := b.descriptor.CurrentLink + ".next-" + job.ID
	_ = b.fs.Remove(temporary)
	if err := b.fs.Symlink(target, temporary); err != nil {
		return err
	}
	if err := b.fs.Lchown(temporary, 0, 0); err != nil {
		_ = b.fs.Remove(temporary)
		return err
	}
	if err := b.fs.Rename(temporary, b.descriptor.CurrentLink); err != nil {
		_ = b.fs.Remove(temporary)
		return err
	}
	return b.fs.SyncDir(filepath.Dir(b.descriptor.CurrentLink))
}

type boundedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *boundedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		return 0, errors.New("release artifact exceeds signed size")
	}
	n, err := w.writer.Write(data)
	w.remaining -= int64(n)
	return n, err
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func bytesReader(data []byte) io.Reader { return bytes.NewReader(data) }

var (
	_ updatehelper.Backend           = (*Backend)(nil)
	_ updatehelper.ActivationResumer = (*Backend)(nil)
)
