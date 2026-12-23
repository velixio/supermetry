package installer

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"supermetry/internal/updatehelper"
)

//go:embed templates/supermetry.service
var serviceUnit []byte

//go:embed templates/supermetry-updater.socket
var updaterSocketUnit []byte

//go:embed templates/supermetry-updater.service
var updaterServiceUnit []byte

var safeReleaseVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// Runner executes external commands.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

func installService(ctx context.Context, runner Runner, writeFile func(string, []byte, os.FileMode) error, version, listen string, newSettings bool) error {
	if runner == nil {
		return errors.New("service installation needs a command runner")
	}
	if !safeReleaseVersion.MatchString(version) {
		return fmt.Errorf("invalid installed version %q", version)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		return err
	}
	descriptor, err := renderDeploymentDescriptor(updatehelper.DeploymentBinary, listen)
	if err != nil {
		return err
	}
	if err := ensureApplicationUser(ctx, runner); err != nil {
		return err
	}
	if _, err := ensureUpdaterGroup(ctx, runner, true); err != nil {
		return err
	}
	versionDir := filepath.Join(versionsDir, version)
	if err := runCommand(ctx, runner, "install", "-d", "-o", "root", "-g", "root", "-m", "0755", versionDir, "/opt/supermetry/updater"); err != nil {
		return err
	}
	if err := runCommand(ctx, runner, "install", "-d", "-o", "root", "-g", updaterGroup, "-m", "0750", "/var/lib/supermetry-updater", "/var/lib/supermetry-updater/backups", "/var/lib/supermetry-updater/jobs"); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(versionDir, "supermetry"), binary, 0o755); err != nil {
		return err
	}
	if err := writeUpdaterFiles(writeFile, binary, descriptor); err != nil {
		return err
	}
	if err := writeFile(serviceFile, serviceUnit, 0o644); err != nil {
		return err
	}
	if err := runCommand(ctx, runner, "ln", "-sfn", versionDir, "/opt/supermetry/current.next"); err != nil {
		return err
	}
	if err := runCommand(ctx, runner, "mv", "-Tf", "/opt/supermetry/current.next", "/opt/supermetry/current"); err != nil {
		return err
	}
	// An existing settings file keeps the owner the operator gave it.
	if newSettings {
		if err := runCommand(ctx, runner, "chown", "root:supermetry", linuxEnvFile); err != nil {
			return err
		}
	}
	if err := runCommand(ctx, runner, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := startUpdater(ctx, runner); err != nil {
		return err
	}
	if err := runCommand(ctx, runner, "systemctl", "enable", "supermetry"); err != nil {
		return err
	}
	// "enable --now" leaves a running service on the old version. Restart also
	// starts a stopped service.
	return runCommand(ctx, runner, "systemctl", "restart", "supermetry")
}

func startUpdater(ctx context.Context, runner Runner) error {
	// Supermetry starts the helper through the socket. At the start of the host
	// the helper starts by itself, to go on with an interrupted update.
	if err := runCommand(ctx, runner, "systemctl", "enable", "supermetry-updater.service"); err != nil {
		return err
	}
	return runCommand(ctx, runner, "systemctl", "enable", "--now", "supermetry-updater.socket")
}

// restartUpdater moves a running update helper to the new version. It leaves the
// helper alone when a dashboard update began after the first check.
func restartUpdater(ctx context.Context, out io.Writer, sys System) error {
	if err := stopDuringUpdate(sys); err != nil {
		fmt.Fprintln(out, "The update helper was not restarted, because a dashboard update has started. When it is finished, run: sudo systemctl try-restart supermetry-updater.service")
		return nil
	}
	return runCommand(ctx, sys.Runner, "systemctl", "try-restart", "supermetry-updater.service")
}

func ensureApplicationUser(ctx context.Context, runner Runner) error {
	if _, err := runner.Run(ctx, "id", "-u", "supermetry"); err == nil {
		return nil
	}
	return runCommand(ctx, runner, "useradd", "--system", "--home", "/var/lib/supermetry", "--shell", "/usr/sbin/nologin", "supermetry")
}

func ensureUpdaterGroup(ctx context.Context, runner Runner, addApplicationUser bool) (string, error) {
	output, err := runner.Run(ctx, "getent", "group", updaterGroup)
	if err != nil || len(strings.TrimSpace(string(output))) == 0 {
		if createErr := runCommand(ctx, runner, "groupadd", "--system", updaterGroup); createErr != nil {
			return "", createErr
		}
		output, err = runner.Run(ctx, "getent", "group", updaterGroup)
	}
	if err != nil {
		return "", fmt.Errorf("read updater group: %w", err)
	}
	parts := strings.Split(strings.TrimSpace(string(output)), ":")
	if len(parts) < 3 || parts[2] == "" || parts[2] == "0" || strings.IndexFunc(parts[2], func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", errors.New("read updater group: getent returned an invalid record")
	}
	if addApplicationUser {
		if err := runCommand(ctx, runner, "usermod", "--append", "--groups", updaterGroup, "supermetry"); err != nil {
			return "", err
		}
	}
	return parts[2], nil
}

func installDockerUpdater(ctx context.Context, runner Runner, writeFile func(string, []byte, os.FileMode) error, listen string) (string, error) {
	if runner == nil {
		return "", errors.New("updater installation needs a command runner")
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		return "", err
	}
	descriptor, err := renderDeploymentDescriptor(updatehelper.DeploymentDocker, listen)
	if err != nil {
		return "", err
	}
	gid, err := ensureUpdaterGroup(ctx, runner, false)
	if err != nil {
		return "", err
	}
	if err := runCommand(ctx, runner, "install", "-d", "-o", "root", "-g", "root", "-m", "0755", "/opt/supermetry/updater"); err != nil {
		return "", err
	}
	if err := runCommand(ctx, runner, "install", "-d", "-o", "root", "-g", updaterGroup, "-m", "0750", "/var/lib/supermetry-updater", "/var/lib/supermetry-updater/backups", "/var/lib/supermetry-updater/jobs"); err != nil {
		return "", err
	}
	if err := writeUpdaterFiles(writeFile, binary, descriptor); err != nil {
		return "", err
	}
	if err := runCommand(ctx, runner, "systemctl", "daemon-reload"); err != nil {
		return "", err
	}
	if err := startUpdater(ctx, runner); err != nil {
		return "", err
	}
	return gid, nil
}

func writeUpdaterFiles(writeFile func(string, []byte, os.FileMode) error, binary, descriptor []byte) error {
	service := updaterServiceUnit
	if bytes.Contains(descriptor, []byte(`"mode": "docker"`)) {
		service = bytes.Replace(service, []byte("\nAfter="), []byte("\nWants=docker.service\nAfter="), 1)
	}
	files := []plannedFile{
		{Path: "/opt/supermetry/updater/supermetry", Data: binary, Mode: 0o755},
		{Path: deploymentDescriptorPath, Data: descriptor, Mode: 0o644},
		{Path: "/etc/systemd/system/supermetry-updater.socket", Data: updaterSocketUnit, Mode: 0o644},
		{Path: "/etc/systemd/system/supermetry-updater.service", Data: service, Mode: 0o644},
	}
	return writePlannedFiles(files, writeFile)
}
