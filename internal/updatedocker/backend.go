// Package updatedocker applies a signed Supermetry container release to the
// fixed Docker Compose deployment produced by the official installer.
package updatedocker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"supermetry/internal/updatehelper"
	"supermetry/internal/updater/release"
)

const (
	ComposeDir      = "/opt/supermetry"
	ComposeFilePath = "/opt/supermetry/docker-compose.yml"
	ComposeService  = "supermetry"
	jobStateDir     = "/var/lib/supermetry-updater/jobs"
	officialImage   = "ghcr.io/velixio/supermetry"

	// The new version gets defaultHealthTimeout to become ready, from its start
	// or from the last moment it was still starting. It does not answer while it
	// migrates the database, which may take long. updatehelper.MaxHealthTimeout ends the wait.
	defaultHealthTimeout = 30 * time.Second

	maxStopTime = 2 * time.Minute

	// rollbackLooks is how often a rollback asks Docker for the container.
	rollbackLooks = 10
)

// ErrSeveralContainers means that the updater cannot tell which container of the
// service is the installed one.
var ErrSeveralContainers = updatehelper.WithCode("several_containers", errors.New("the supermetry service has several containers; keep only the installed one (\"docker compose ps --all supermetry\" lists them, together with those left by \"docker compose run\", which do not count)"))

// Docker Compose reads these files next to docker-compose.yml or instead of it.
// The updater reads only docker-compose.yml, so their settings would be lost.
var otherComposeFiles = []string{
	"compose.yaml", "compose.yml", "docker-compose.yaml",
	"compose.override.yaml", "compose.override.yml", "docker-compose.override.yaml", "docker-compose.override.yml",
}

// composeFileSet finds COMPOSE_FILE in a .env file, which makes Docker Compose
// read other files.
var composeFileSet = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?COMPOSE_FILE[ \t]*[=:](.*)$`)

type FileSystem interface {
	// ReadLinked reads a file also through a symlink; ReadFile refuses one.
	ReadLinked(path string) ([]byte, error)
	ReadFile(path string) ([]byte, error)
	AtomicWrite(path string, data []byte, mode uint32) error
}

type Backup interface {
	Create(context.Context, BackupRequest) (BackupResult, error)
}

type BackupRequest struct {
	JobID          string
	OldImage       string
	ComposeFile    string
	ComposeService string
	DestinationDir string
}

type BackupResult struct {
	Path          string
	SHA256        string
	Size          int64
	SchemaVersion int64
}

type ImageInfo struct {
	Digest string
	OS     string
	Arch   string
}

type Container struct {
	Image   string // as in the Compose file it was made from
	Running bool
	Started time.Time
	// Restarts counts how often Docker started it again: the version ended by itself.
	Restarts int
}

type Probe interface {
	InspectImage(ctx context.Context, exactRef string) (ImageInfo, error)
	ReadyVersion(ctx context.Context, readinessURL string) (string, error)
	Schema(ctx context.Context) (updatehelper.Schema, error)
	MarkedDays(ctx context.Context) (updatehelper.MarkedDays, error)
	// Container returns the zero value when Supermetry has no container.
	Container(ctx context.Context) (Container, error)
}

type Config struct {
	Runner         updatehelper.Runner
	Files          FileSystem
	Backup         Backup
	Probe          Probe
	Descriptor     updatehelper.DeploymentDescriptor
	Manifest       release.Manifest
	CurrentVersion string
	OS             string
	Arch           string
	PollInterval   time.Duration
	HealthTimeout  time.Duration
	Now            func() time.Time
	Sleep          func(context.Context, time.Duration) error
}

type Backend struct {
	runner         updatehelper.Runner
	files          FileSystem
	backup         Backup
	probe          Probe
	descriptor     updatehelper.DeploymentDescriptor
	manifest       release.Manifest
	currentVersion string
	platformOS     string
	platformArch   string
	targetRef      string
	targetDigest   string
	pollInterval   time.Duration
	healthTimeout  time.Duration
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
}

type backupMetadata struct {
	Path          string `json:"path"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	SchemaVersion int64  `json:"schema_version"`
}

func New(config Config) (*Backend, error) {
	if config.Runner == nil || config.Files == nil || config.Backup == nil || config.Probe == nil {
		return nil, errors.New("Docker update backend is not configured")
	}
	if err := config.Descriptor.Validate(); err != nil {
		return nil, fmt.Errorf("validate deployment descriptor: %w", err)
	}
	if config.Descriptor.Mode != updatehelper.DeploymentDocker {
		return nil, errors.New("deployment descriptor is not Docker Compose")
	}
	if config.Descriptor.ComposeDir != ComposeDir || config.Descriptor.ComposeService != ComposeService {
		return nil, errors.New("deployment descriptor does not name the managed Compose deployment")
	}
	if _, err := release.MarshalCanonical(config.Manifest); err != nil {
		return nil, fmt.Errorf("validate verified release manifest: %w", err)
	}
	platformOS, platformArch := config.OS, config.Arch
	if platformOS == "" {
		platformOS = runtime.GOOS
	}
	if platformArch == "" {
		platformArch = runtime.GOARCH
	}
	selection, err := release.SelectContainer(config.Manifest, config.CurrentVersion, platformOS, platformArch)
	if err != nil {
		return nil, fmt.Errorf("select signed container: %w", err)
	}
	if config.PollInterval <= 0 {
		config.PollInterval = time.Second
	}
	if config.HealthTimeout <= 0 {
		config.HealthTimeout = defaultHealthTimeout
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Sleep == nil {
		config.Sleep = sleepContext
	}
	return &Backend{
		runner: config.Runner, files: config.Files, backup: config.Backup, probe: config.Probe,
		descriptor: config.Descriptor, manifest: config.Manifest, currentVersion: config.CurrentVersion,
		platformOS: platformOS, platformArch: platformArch,
		targetRef: selection.Image + "@" + selection.Digest, targetDigest: selection.Digest,
		pollInterval: config.PollInterval, healthTimeout: config.HealthTimeout, now: config.Now, sleep: config.Sleep,
	}, nil
}

func (b *Backend) RunStep(ctx context.Context, step updatehelper.State, job updatehelper.Job) error {
	if err := job.Validate(); err != nil {
		return fmt.Errorf("validate update job: %w", err)
	}
	if job.TargetVersion != b.manifest.Version {
		return fmt.Errorf("job target %q does not match verified manifest %q", job.TargetVersion, b.manifest.Version)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	switch step {
	case updatehelper.StatePreflight:
		return b.preflight(ctx, job.ID)
	case updatehelper.StateDownload:
		return b.runDocker(ctx, "pull", b.targetRef)
	case updatehelper.StateArtifactVerified:
		return b.verifyPulledImage(ctx)
	case updatehelper.StateStopping:
		if _, err := b.unchangedCompose(job.ID); err != nil {
			return errors.Join(updatehelper.ErrNothingStopped, err)
		}
		return b.stop(ctx)
	case updatehelper.StateBackup:
		return b.createBackup(ctx, job.ID)
	case updatehelper.StateActivating:
		return b.activate(ctx, job.ID)
	case updatehelper.StateRestarting:
		if err := b.start(ctx); err != nil {
			return b.rollback(ctx, job, err)
		}
		return nil
	case updatehelper.StateHealthCheck:
		return b.verifyOrRollback(ctx, job)
	case updatehelper.StateRequested, updatehelper.StateComplete:
		return nil
	default:
		return fmt.Errorf("unsupported Docker update step %q", step)
	}
}

// Recover starts the preserved version again if nothing runs, and the Compose
// file, the container and the schema are as the update left them.
func (b *Backend) Recover(ctx context.Context, action updatehelper.RecoveryAction, job updatehelper.Job) error {
	if err := job.Validate(); err != nil {
		return fmt.Errorf("validate update job: %w", err)
	}
	if action != updatehelper.RecoveryFailSafely {
		return errors.Join(updatehelper.ErrRecoveryRequired, fmt.Errorf("unsupported Docker recovery action %q", action))
	}
	unsafe := func(err error) error { return errors.Join(updatehelper.ErrRecoveryRequired, err) }
	snapshot, err := b.verifiedSnapshot(job.ID)
	if err != nil {
		return unsafe(err)
	}
	oldImage, err := managedImage(snapshot)
	if err != nil {
		return unsafe(err)
	}
	before, err := b.schemaBefore(job.ID)
	if err != nil {
		return unsafe(err)
	}
	look := func() (container Container, compose []byte, image string, err error) {
		if compose, err = b.files.ReadFile(ComposeFilePath); err != nil {
			return container, nil, "", unsafe(err)
		}
		result, err := b.runner.Run(ctx, "docker", composeArgs("config", "--quiet"), updatehelper.RunOptions{Dir: ComposeDir})
		if err != nil {
			return container, nil, "", fmt.Errorf("check the Compose file: %w", err)
		}
		if result.ExitCode != 0 {
			return container, nil, "", unsafe(errors.New("Docker Compose does not accept the Compose file"))
		}
		if container, err = b.probe.Container(ctx); errors.Is(err, ErrSeveralContainers) {
			return container, nil, "", unsafe(err)
		}
		if err != nil || container.Running {
			return container, compose, "", err
		}
		image, err = managedImage(compose)
		if err != nil || image != oldImage && (image != b.targetRef || job.State == updatehelper.StateStopping) {
			return container, nil, "", unsafe(errComposeChanged)
		}
		return container, compose, image, nil
	}
	container, _, _, err := look()
	// Docker may still be carrying out the stop of a helper that has ended.
	for deadline := b.now().Add(maxStopTime); err == nil && job.State == updatehelper.StateStopping && container.Running && container.Image == oldImage && !container.Started.After(job.UpdatedAt) && b.now().Before(deadline); {
		if err := b.sleep(ctx, b.pollInterval); err != nil {
			return err
		}
		container, _, _, err = look()
	}
	if err == nil && !container.Running {
		var schema updatehelper.Schema
		if schema, err = b.waitForSchema(ctx); err != nil {
			return err
		}
		if !before.Same(schema) && (!b.manifest.Schema.RollbackCompatible || schema.Version > b.manifest.Schema.Version) {
			return unsafe(fmt.Errorf("%s and the release is not rollback compatible", before.Change(schema)))
		}
		if err := before.CheckMarks(ctx, schema, "the previous version", b.probe.MarkedDays); err != nil {
			return err
		}
	}
	var compose []byte
	var image string
	if err == nil {
		container, compose, image, err = look() // it may have taken a while
	}
	switch {
	case err != nil:
		return err
	case container.Running && container.Image == oldImage:
		return nil
	case container.Running:
		return unsafe(errors.New("another version runs"))
	case container.Image == oldImage && image == oldImage && !bytes.Equal(compose, snapshot):
		// Changes that someone made to the file stay in it, but are not applied.
		return b.runDocker(ctx, "compose", "--project-directory", ComposeDir, "-f", SnapshotPath(job.ID), "start", ComposeService)
	case container.Image != oldImage && (container.Image != b.targetRef || job.State == updatehelper.StateStopping):
		return unsafe(errors.New("the container was replaced"))
	}
	if image == b.targetRef {
		restored, err := replaceManagedImage(compose, oldImage)
		if err != nil {
			return unsafe(err)
		}
		if current, err := b.files.ReadFile(ComposeFilePath); err != nil || !bytes.Equal(current, compose) {
			return unsafe(errComposeChanged)
		}
		if err := b.files.AtomicWrite(ComposeFilePath, restored, 0o600); err != nil {
			return fmt.Errorf("put the previous image back: %w", err)
		}
	}
	return b.start(ctx)
}

// CheckResume lets an interrupted activation go on only if the host is as the
// updater left it. Then the start and the check of the new version, and a
// rollback, can be repeated.
func (b *Backend) CheckResume(ctx context.Context, job updatehelper.Job) error {
	snapshot, err := b.verifiedSnapshot(job.ID)
	if err != nil {
		return errors.Join(updatehelper.ErrRecoveryRequired, err)
	}
	oldImage, err := managedImage(snapshot)
	if err != nil {
		return errors.Join(updatehelper.ErrRecoveryRequired, err)
	}
	before, err := b.schemaBefore(job.ID)
	if err != nil {
		return errors.Join(updatehelper.ErrRecoveryRequired, err)
	}
	var image string
	look := func() error {
		container, err := b.ownContainer(ctx, oldImage)
		if err != nil {
			return err
		}
		if container.Running && container.Image == oldImage {
			return errors.Join(updatehelper.ErrRolledBack, errors.New("the previous version already runs again"))
		}
		compose, err := b.files.ReadFile(ComposeFilePath)
		if err != nil {
			return errors.Join(updatehelper.ErrRecoveryRequired, err)
		}
		if image, err = managedImage(compose); err != nil || image != oldImage && image != b.targetRef {
			return errors.Join(updatehelper.ErrRecoveryRequired, errComposeChanged)
		}
		return nil
	}
	if err := look(); err != nil {
		return err
	}
	schema, err := b.waitForSchema(ctx)
	if err != nil {
		return err
	}
	if err := look(); err != nil { // it may have taken a while
		return err
	}
	ours := before.KeptIn(schema) && schema.Version <= b.manifest.Schema.Version
	if image == oldImage && !b.manifest.Schema.RollbackCompatible {
		ours = before.Same(schema)
	}
	if !ours {
		return errors.Join(updatehelper.ErrRecoveryRequired, fmt.Errorf("schema %d belongs to another version: %s", schema.Version, before.Change(schema)))
	}
	return nil
}

// ownContainer returns the container of the service, unless a person has replaced
// it. Every command that stops or replaces it comes directly after this look: only
// a change within that moment, or while Docker carries out the command, is missed.
func (b *Backend) ownContainer(ctx context.Context, oldImage string) (Container, error) {
	container, err := b.probe.Container(ctx)
	if errors.Is(err, ErrSeveralContainers) {
		return container, errors.Join(updatehelper.ErrRecoveryRequired, err)
	}
	if err == nil && container.Image != "" && container.Image != oldImage && container.Image != b.targetRef {
		return container, errors.Join(updatehelper.ErrRecoveryRequired, errors.New("another version was installed during the update"))
	}
	return container, err
}

// waitForSchema gives the database time to start with the host.
func (b *Backend) waitForSchema(ctx context.Context) (updatehelper.Schema, error) {
	deadline := b.now().Add(b.healthTimeout)
	for {
		schema, err := b.probe.Schema(ctx)
		if err == nil || !b.now().Before(deadline) {
			return schema, err
		}
		if err := b.sleep(ctx, b.pollInterval); err != nil {
			return updatehelper.Schema{}, err
		}
	}
}

// preflight refuses what a later step could not handle, while the old version
// still runs. Its version was read before.
func (b *Backend) preflight(ctx context.Context, jobID string) error {
	for _, name := range otherComposeFiles {
		if _, err := b.files.ReadFile(filepath.Join(ComposeDir, name)); !errors.Is(err, fs.ErrNotExist) {
			return updatehelper.WithCode("compose_override", fmt.Errorf("%s exists in %s, but updates use only %s", name, ComposeDir, filepath.Base(ComposeFilePath)))
		}
	}
	env, err := b.files.ReadLinked(filepath.Join(ComposeDir, ".env"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the Compose environment: %w", err)
	}
	for _, match := range composeFileSet.FindAllSubmatch(env, -1) {
		if value := strings.Trim(string(match[1]), "\"' \t\r"); value != "" && value != filepath.Base(ComposeFilePath) {
			return updatehelper.WithCode("compose_override", fmt.Errorf("COMPOSE_FILE is set in %s/.env, but updates use only %s", ComposeDir, filepath.Base(ComposeFilePath)))
		}
	}
	if err := b.preserveCompose(jobID); err != nil {
		return err
	}
	schema, err := b.probe.Schema(ctx)
	if err != nil {
		return updatehelper.WithCode("database_unavailable", err)
	}
	migrations, err := schema.EncodeMigrations()
	if err != nil {
		return err
	}
	if err := b.files.AtomicWrite(MigrationsPath(jobID), migrations, 0o600); err != nil {
		return fmt.Errorf("preserve the list of migrations: %w", err)
	}
	_, err = b.probe.Container(ctx)
	return err
}

func (b *Backend) preserveCompose(jobID string) error {
	compose, err := b.files.ReadFile(ComposeFilePath)
	if err != nil {
		return fmt.Errorf("read managed Compose file: %w", err)
	}
	oldImage, err := managedImage(compose)
	if err != nil {
		return err
	}
	if _, err := replaceManagedImage(compose, oldImage); err != nil {
		return fmt.Errorf("validate installer-managed Compose layout: %w", err)
	}
	if err := b.files.AtomicWrite(SnapshotPath(jobID), compose, 0o600); err != nil {
		return fmt.Errorf("preserve Compose file: %w", err)
	}
	digest := []byte(DigestBytes(compose) + "\n")
	if err := b.files.AtomicWrite(SnapshotDigestPath(jobID), digest, 0o600); err != nil {
		return fmt.Errorf("preserve Compose digest: %w", err)
	}
	return nil
}

func (b *Backend) verifyPulledImage(ctx context.Context) error {
	info, err := b.probe.InspectImage(ctx, b.targetRef)
	if err != nil {
		return fmt.Errorf("inspect pulled image: %w", err)
	}
	if info.Digest != b.targetDigest || info.OS != b.platformOS || info.Arch != b.platformArch {
		return fmt.Errorf("pulled image identity mismatch: got %s %s/%s", info.Digest, info.OS, info.Arch)
	}
	return nil
}

func (b *Backend) createBackup(ctx context.Context, jobID string) error {
	compose, err := b.unchangedCompose(jobID)
	if err != nil {
		return err
	}
	oldImage, err := managedImage(compose)
	if err != nil {
		return err
	}
	result, err := b.backup.Create(ctx, BackupRequest{
		JobID: jobID, OldImage: oldImage, ComposeFile: ComposeFilePath,
		ComposeService: ComposeService, DestinationDir: b.descriptor.BackupDir,
	})
	if err != nil {
		return fmt.Errorf("create mandatory database backup: %w", err)
	}
	if err := validateBackupResult(result, b.descriptor.BackupDir); err != nil {
		return fmt.Errorf("validate mandatory database backup: %w", err)
	}
	metadata, err := json.Marshal(backupMetadata(result))
	if err != nil {
		return fmt.Errorf("encode backup metadata: %w", err)
	}
	metadata = append(metadata, '\n')
	if err := b.files.AtomicWrite(backupMetadataPath(jobID), metadata, 0o600); err != nil {
		return fmt.Errorf("preserve backup metadata: %w", err)
	}
	return nil
}

func (b *Backend) activate(ctx context.Context, jobID string) error {
	compose, err := b.verifiedSnapshot(jobID)
	if err != nil {
		return err
	}
	updated, err := replaceManagedImage(compose, b.targetRef)
	if err != nil {
		return err
	}
	current, err := b.files.ReadFile(ComposeFilePath)
	if image, imageErr := managedImage(current); err == nil && imageErr == nil && image == b.targetRef {
		return nil // written before an interruption
	}
	if err != nil || !bytes.Equal(current, compose) {
		return errComposeChanged
	}
	if err := b.files.AtomicWrite(ComposeFilePath, updated, 0o600); err != nil {
		return fmt.Errorf("activate signed Compose image: %w", err)
	}
	return nil
}

func (b *Backend) verifyOrRollback(ctx context.Context, job updatehelper.Job) error {
	targetSchema := b.manifest.Schema.Version
	healthErr := b.waitForVersion(ctx, b.manifest.Version, &targetSchema)
	if healthErr == nil || errors.Is(healthErr, updatehelper.ErrRecoveryRequired) {
		return healthErr
	}
	return b.rollback(ctx, job, healthErr)
}

// rollback starts the old version again, unless the new one changed the schema.
func (b *Backend) rollback(ctx context.Context, job updatehelper.Job, healthErr error) error {
	if ctx.Err() != nil {
		return healthErr // the helper is stopping; its next start goes on
	}
	snapshot, err := b.verifiedSnapshot(job.ID)
	if err != nil {
		return errors.Join(updatehelper.ErrRecoveryRequired, err, healthErr)
	}
	oldImage, err := managedImage(snapshot)
	if err != nil {
		return errors.Join(updatehelper.ErrRecoveryRequired, err, healthErr)
	}
	container, err := b.ownContainer(ctx, oldImage)
	// Giving up here would leave a version running that does not work.
	for tries := 1; err != nil && !errors.Is(err, updatehelper.ErrRecoveryRequired) && tries < rollbackLooks; tries++ {
		if err := b.sleep(ctx, b.pollInterval); err != nil {
			return errors.Join(err, healthErr)
		}
		container, err = b.ownContainer(ctx, oldImage)
	}
	if err != nil {
		return errors.Join(err, healthErr)
	}
	if !container.Running || container.Image != oldImage {
		// Stopped first, the new version cannot change the schema after it was read.
		if err := b.stop(ctx); err != nil {
			return errors.Join(fmt.Errorf("stop new version: %w", err), healthErr)
		}
	}
	if err := b.Recover(ctx, updatehelper.RecoveryFailSafely, job); err != nil {
		return errors.Join(err, healthErr)
	}
	if err := b.waitForVersion(ctx, b.currentVersion, nil); err != nil {
		return errors.Join(updatehelper.ErrRecoveryRequired, fmt.Errorf("previous image verification failed: %w", err), healthErr)
	}
	return errors.Join(updatehelper.ErrRolledBack, healthErr)
}

func (b *Backend) waitForVersion(ctx context.Context, expected string, expectedSchema *int64) error {
	latest := b.now().Add(max(b.healthTimeout, updatehelper.MaxHealthTimeout))
	deadline := b.now().Add(b.healthTimeout)
	var lastErr error
	// With the host, a version may start before the database and end a few times.
	// Only a restart during this wait says something about the version.
	first, firstErr := b.probe.Container(ctx)
	for {
		version, err := b.probe.ReadyVersion(ctx, b.descriptor.ReadinessURL)
		if err == nil && version == expected {
			schema, schemaErr := b.probe.Schema(ctx)
			if schemaErr == nil && (expectedSchema == nil || schema.Version == *expectedSchema) {
				return nil
			}
			if schemaErr != nil {
				lastErr = schemaErr
			} else {
				lastErr = fmt.Errorf("running schema %d does not match expected %d", schema.Version, *expectedSchema)
			}
		} else if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("running version %q does not match expected %q", version, expected)
		}
		if errors.Is(err, updatehelper.ErrNoAnswer) {
			container, err := b.probe.Container(ctx)
			switch {
			case errors.Is(err, ErrSeveralContainers):
				return errors.Join(updatehelper.ErrRecoveryRequired, err, lastErr)
			case err != nil:
				lastErr = errors.Join(lastErr, err)
			case firstErr != nil:
				first, firstErr = container, nil
			case container.Running && container.Restarts == first.Restarts:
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

var errComposeChanged = updatehelper.WithCode("compose_changed", errors.New("the Compose file was changed during the update"))

// unchangedCompose returns the Compose file if it is still the preserved one.
func (b *Backend) unchangedCompose(jobID string) ([]byte, error) {
	snapshot, err := b.verifiedSnapshot(jobID)
	if err != nil {
		return nil, err
	}
	if compose, err := b.files.ReadFile(ComposeFilePath); err != nil || !bytes.Equal(compose, snapshot) {
		return nil, errComposeChanged
	}
	return snapshot, nil
}

func (b *Backend) verifiedSnapshot(jobID string) ([]byte, error) {
	compose, err := b.files.ReadFile(SnapshotPath(jobID))
	if err != nil {
		return nil, fmt.Errorf("read preserved Compose file: %w", err)
	}
	digest, err := b.files.ReadFile(SnapshotDigestPath(jobID))
	if err != nil {
		return nil, fmt.Errorf("read preserved Compose digest: %w", err)
	}
	if string(digest) != DigestBytes(compose)+"\n" {
		return nil, errors.New("preserved Compose file digest mismatch")
	}
	if _, err := managedImage(compose); err != nil {
		return nil, err
	}
	return compose, nil
}

func (b *Backend) readBackupMetadata(jobID string) (backupMetadata, error) {
	data, err := b.files.ReadFile(backupMetadataPath(jobID))
	if err != nil {
		return backupMetadata{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var metadata backupMetadata
	if err := decoder.Decode(&metadata); err != nil {
		return backupMetadata{}, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return backupMetadata{}, errors.New("backup metadata contains trailing data")
	}
	if err := validateBackupResult(BackupResult(metadata), b.descriptor.BackupDir); err != nil {
		return backupMetadata{}, err
	}
	return metadata, nil
}

// schemaBefore is the schema that the previous version ran with.
func (b *Backend) schemaBefore(jobID string) (updatehelper.Schema, error) {
	metadata, err := b.readBackupMetadata(jobID)
	if err != nil {
		return updatehelper.Schema{}, fmt.Errorf("read backup metadata: %w", err)
	}
	before := updatehelper.Schema{Version: metadata.SchemaVersion}
	data, err := b.files.ReadFile(MigrationsPath(jobID))
	if errors.Is(err, fs.ErrNotExist) {
		return before, nil // an older helper began this job
	}
	if err != nil {
		return before, fmt.Errorf("read the preserved list of migrations: %w", err)
	}
	return before.WithMigrations(data)
}

func (b *Backend) stop(ctx context.Context) error {
	return b.runDocker(ctx, composeArgs("stop", ComposeService)...)
}

func (b *Backend) start(ctx context.Context) error {
	return b.runDocker(ctx, composeArgs("up", "-d", "--no-deps", ComposeService)...)
}

func (b *Backend) runDocker(ctx context.Context, args ...string) error {
	result, err := b.runner.Run(ctx, "docker", args, updatehelper.RunOptions{Dir: ComposeDir})
	if err != nil {
		return fmt.Errorf("run Docker command: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("Docker command exited with status %d", result.ExitCode)
	}
	return nil
}

func composeArgs(args ...string) []string {
	base := []string{"compose", "--project-directory", ComposeDir, "-f", ComposeFilePath}
	return append(base, args...)
}

func SnapshotPath(jobID string) string       { return filepath.Join(jobStateDir, jobID+".compose.previous") }
func SnapshotDigestPath(jobID string) string { return SnapshotPath(jobID) + ".sha256" }
func backupMetadataPath(jobID string) string { return filepath.Join(jobStateDir, jobID+".backup.json") }

// MigrationsPath has no .json at its end: an older helper takes such files for jobs.
func MigrationsPath(jobID string) string { return filepath.Join(jobStateDir, jobID+".migrations") }

func DigestBytes(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func validateBackupResult(result BackupResult, backupDir string) error {
	if result.Size <= 0 || result.SchemaVersion < 0 || len(result.SHA256) != 64 {
		return errors.New("backup result is incomplete")
	}
	if _, err := hex.DecodeString(result.SHA256); err != nil || strings.ToLower(result.SHA256) != result.SHA256 {
		return errors.New("backup digest is invalid")
	}
	clean := filepath.Clean(result.Path)
	if clean == backupDir || filepath.Dir(clean) != backupDir {
		return errors.New("backup path is outside the managed backup directory")
	}
	return nil
}

func managedImage(compose []byte) (string, error) {
	line, image, err := managedImageLine(compose)
	_ = line
	return image, err
}

func replaceManagedImage(compose []byte, targetRef string) ([]byte, error) {
	line, oldImage, err := managedImageLine(compose)
	if err != nil {
		return nil, err
	}
	lines := bytes.SplitAfter(compose, []byte("\n"))
	if line < 1 || line > len(lines) {
		return nil, errors.New("managed image line is outside Compose file")
	}
	want := []byte("    image: " + oldImage)
	current := bytes.TrimSuffix(lines[line-1], []byte("\n"))
	current = bytes.TrimSuffix(current, []byte("\r"))
	if !bytes.Equal(current, want) {
		return nil, errors.New("managed image must use the installer-generated plain image line")
	}
	ending := []byte{}
	if bytes.HasSuffix(lines[line-1], []byte("\r\n")) {
		ending = []byte("\r\n")
	} else if bytes.HasSuffix(lines[line-1], []byte("\n")) {
		ending = []byte("\n")
	}
	lines[line-1] = append([]byte("    image: "+targetRef), ending...)
	return bytes.Join(lines, nil), nil
}

func managedImageLine(compose []byte) (int, string, error) {
	var document yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(compose))
	if err := decoder.Decode(&document); err != nil {
		return 0, "", fmt.Errorf("parse managed Compose file: %w", err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return 0, "", errors.New("managed Compose file contains multiple documents")
	} else if !errors.Is(err, io.EOF) {
		return 0, "", fmt.Errorf("parse trailing managed Compose data: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return 0, "", errors.New("managed Compose file must be a mapping")
	}
	if err := validateUniqueMapping(document.Content[0]); err != nil {
		return 0, "", err
	}
	services := mappingValue(document.Content[0], "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return 0, "", errors.New("managed Compose file has no services mapping")
	}
	if err := validateUniqueMapping(services); err != nil {
		return 0, "", err
	}
	service := mappingValue(services, ComposeService)
	if service == nil || service.Kind != yaml.MappingNode {
		return 0, "", errors.New("managed Compose file has no supermetry service")
	}
	if err := validateUniqueMapping(service); err != nil {
		return 0, "", err
	}
	if mappingValue(service, "build") != nil {
		return 0, "", errors.New("local-build Docker deployments cannot be updated")
	}
	image := mappingValue(service, "image")
	if image == nil || image.Kind != yaml.ScalarNode || image.Tag != "!!str" || image.Style != 0 {
		return 0, "", errors.New("managed supermetry image must be a plain scalar")
	}
	if !strings.HasPrefix(image.Value, officialImage+"@sha256:") || len(strings.TrimPrefix(image.Value, officialImage+"@sha256:")) != 64 {
		return 0, "", updatehelper.WithCode("image_not_pinned", errors.New("managed supermetry image is not pinned to the official digest"))
	}
	digest := strings.TrimPrefix(image.Value, officialImage+"@sha256:")
	if _, err := hex.DecodeString(digest); err != nil || strings.ToLower(digest) != digest {
		return 0, "", errors.New("managed supermetry image digest is invalid")
	}
	return image.Line, image.Value, nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			return mapping.Content[index+1]
		}
	}
	return nil
}

func validateUniqueMapping(mapping *yaml.Node) error {
	seen := make(map[string]struct{}, len(mapping.Content)/2)
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		key := mapping.Content[index]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return errors.New("managed Compose mappings must use string keys")
		}
		if _, duplicate := seen[key.Value]; duplicate {
			return fmt.Errorf("managed Compose file contains duplicate key %q", key.Value)
		}
		seen[key.Value] = struct{}{}
	}
	return nil
}

var _ updatehelper.Backend = (*Backend)(nil)
