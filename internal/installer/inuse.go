package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"supermetry/internal/updatehelper"
)

const (
	currentLink = "/opt/supermetry/current"
	serviceFile = "/etc/systemd/system/supermetry.service"
	versionsDir = "/opt/supermetry/versions"

	binaryLogCommand = "sudo journalctl -u supermetry -f"
)

// checkSecrets stops when the settings file, or a secret in it, is missing
// although the installation was used before. New values would replace the
// originals for good: restarting the service or recreating the container ends
// the process that may hold the last copy.
//
// askSystem also looks for services, containers and volumes without any file,
// which can need the same rights as applying the plan. When the files already
// show an installation, they are always looked up, to name the last copies.
func checkSecrets(ctx context.Context, plan installPlan, installed settingsFile, askSystem bool, sys System) error {
	opts := plan.Options
	docker := opts.Mode == "docker"
	keys := []string{keySecretKey}
	if docker {
		keys = append(keys, keyPostgresPassword)
	}
	var missing []string
	for _, key := range keys {
		if installed.value(key) == "" && !installed.ambiguous(key) {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	// A settings file without secrets is not a sign: it may have been prepared for
	// a first installation.
	var found usage
	copies, _ := siblings(installed.path)
	for _, name := range copies {
		if name != installed.path {
			found.places = append(found.places, name)
		}
	}
	switch {
	case docker:
		compose := filepath.Join(opts.Dir, "docker-compose.yml")
		if _, err := sys.Stat(compose); !errors.Is(err, fs.ErrNotExist) {
			found.files = append(found.files, compose)
		}
		if askSystem || len(found.files) > 0 {
			if err := found.askDocker(ctx, opts.Dir, sys); err != nil && askSystem {
				return err
			} else if err != nil {
				// The step that applies the plan may use Docker, and asks again.
				return nil
			}
		}
	case sys.GOOS == "linux":
		found.askSystemd(ctx, askSystem, sys)
	}
	signs := slices.Concat(found.files, found.running)
	for _, name := range found.volumes {
		signs = append(signs, "volume "+name)
	}
	usedHere := len(signs) > 0
	if plan.AdminExists {
		signs = append(signs, "accounts in the database")
	}
	if len(signs) == 0 || (!usedHere && !installed.exists && plan.AdoptedSecret != "") {
		return nil
	}

	var b strings.Builder
	problem := installed.path + " is missing"
	if installed.exists {
		problem = installed.path + " has no " + strings.Join(missing, " and no ")
	}
	fmt.Fprintf(&b, "%s, but Supermetry was already used here (found: %s). Nothing was changed.\n", problem, strings.Join(signs, ", "))
	fmt.Fprintf(&b, "The installer will not make up a new %s: stored data could no longer be read.\n", strings.Join(missing, " or "))
	if usedHere {
		b.WriteString("Do not stop, restart or remove a running service or container before you have the value; it may hold the last copy.\n")
	}
	b.WriteString("Look for the original in:\n")
	for _, place := range found.places {
		fmt.Fprintf(&b, "  - %s\n", place)
	}
	b.WriteString("  - a backup of this server or your password manager\n")
	fmt.Fprintf(&b, "Put it back in %s (readable by root only) as %s=..., then run the installer again.\n", installed.path, strings.Join(missing, "=... and "))
	fmt.Fprintf(&b, "Only if %s is lost for good, set a new one there yourself (openssl rand -base64 32); stored two-factor and notification secrets must then be set up again.", keySecretKey)
	if usedHere && len(found.running) == 0 {
		found.explainLeftovers(&b, opts.Dir)
	}
	return errors.New(b.String())
}

// usage is what an earlier installation left on this machine.
type usage struct {
	files   []string
	running []string // the service process, or containers in any state
	volumes []string // Docker volumes
	places  []string // where the last copy of a lost secret may be
}

// explainLeftovers says how to go on when nothing but files or volumes is left.
func (u usage) explainLeftovers(b *strings.Builder, dir string) {
	database := composeProject(dir) + "_postgres-data"
	if slices.Contains(u.volumes, database) {
		fmt.Fprintf(b, `

If only %[1]s is lost, the data is still there. Set a new password in the database, then put the same one in the settings file. Wait a few seconds after the first command:
  sudo docker run --rm --detach --name supermetry-password --volume %[2]s:/var/lib/postgresql postgres:%[3]d-alpine
  sudo docker exec --interactive --tty supermetry-password psql -U supermetry -d supermetry -c '\password supermetry'
  sudo docker stop supermetry-password`, keyPostgresPassword, database, bundledPostgresMajor)
	}
	var commands []string
	if len(u.files) > 0 {
		commands = append(commands, "sudo rm "+shellWords(u.files))
	}
	if len(u.volumes) == 0 {
		fmt.Fprintf(b, "\n\nIf you uninstalled Supermetry on purpose, remove what is left and run the installer again: %s", commands[0])
		return
	}
	commands = append(commands, "sudo docker volume rm "+shellWords(u.volumes))
	fmt.Fprintf(b, `

To start fresh instead, remove what is left and run the installer again.
WARNING: this permanently deletes all Supermetry data in these volumes: analytics, accounts and settings. Make a backup first if you may need any of it.
  %s`, strings.Join(commands, "\n  "))
}

func shellWords(words []string) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = shellQuote(word)
	}
	return strings.Join(quoted, " ")
}

// askSystemd looks for an installed systemd service.
func (u *usage) askSystemd(ctx context.Context, always bool, sys System) {
	if _, err := sys.Stat(serviceFile); !errors.Is(err, fs.ErrNotExist) {
		u.files = append(u.files, serviceFile)
	}
	if _, err := sys.Stat(currentLink); !errors.Is(err, fs.ErrNotExist) || sys.currentVersion() != "" {
		u.files = append(u.files, currentLink)
	}
	if !always && len(u.files) == 0 {
		return
	}
	// This fails without the unit, which is then no sign of an installation.
	output, _ := sys.Runner.Run(ctx, "systemctl", "show", "supermetry", "--property=MainPID", "--value")
	if pid := strings.TrimSpace(string(output)); processID.MatchString(pid) {
		u.running = append(u.running, "running service, process "+pid)
		u.places = append(u.places, "the running service; this shows the value: sudo cat /proc/"+pid+"/environ | tr '\\0' '\\n' | grep '^"+keySecretKey+"='")
	}
}

var processID = regexp.MustCompile(`^[1-9][0-9]*$`)

// askDocker looks for containers and volumes of the Compose project in dir.
func (u *usage) askDocker(ctx context.Context, dir string, sys System) (err error) {
	filter := "label=com.docker.compose.project=" + composeProject(dir)
	list := func(args ...string) []string {
		output, runErr := sys.Runner.Run(ctx, "docker", args...)
		if runErr != nil && err == nil {
			err = fmt.Errorf("cannot ask Docker whether Supermetry already runs here. Nothing was changed. Start Docker, or run the installer as a user who may use it: %s: %w", redact(strings.TrimSpace(string(output))), runErr)
		}
		return strings.Fields(string(output))
	}
	for _, name := range list("ps", "--all", "--filter", filter, "--format", "{{.Names}}") {
		u.running = append(u.running, "container "+name)
		u.places = append(u.places, "container "+name+"; this shows the values: sudo docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "+name+" | grep -E '^("+keySecretKey+"|"+keyPostgresPassword+")='")
	}
	u.volumes = list("volume", "ls", "--filter", filter, "--format", "{{.Name}}")
	return err
}

var notProjectName = regexp.MustCompile(`[^a-z0-9_-]`)

// composeProject is the project name Compose derives from the directory.
func composeProject(dir string) string {
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	return strings.TrimLeft(notProjectName.ReplaceAllString(strings.ToLower(filepath.Base(dir)), ""), "_-")
}

// currentVersion is the version the binary installation runs now.
func (sys System) currentVersion() string {
	target, err := sys.Readlink(currentLink)
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

// activeUpdate returns the target version of a dashboard update that has not
// finished, or an empty string.
func activeUpdate(jobsDir string) (string, error) {
	names, err := filepath.Glob(filepath.Join(jobsDir, "*.json"))
	if err != nil {
		return "", fmt.Errorf("read dashboard updates: %w", err)
	}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			return "", fmt.Errorf("read dashboard updates: %w", err)
		}
		var job updatehelper.Job
		// Other files in this directory have no state.
		if json.Unmarshal(data, &job) == nil && job.State.Valid() && !job.State.Terminal() {
			return job.TargetVersion, nil
		}
	}
	return "", nil
}

func stopDuringUpdate(sys System) error {
	if sys.ActiveUpdate == nil {
		return nil
	}
	target, err := sys.ActiveUpdate()
	if err != nil {
		return fmt.Errorf("%w. Nothing was changed", err)
	}
	if target != "" {
		return fmt.Errorf("a dashboard update to %s has not finished. Nothing was changed. Wait for it, then run the installer again. If it is stuck, resume it with: sudo systemctl start supermetry-updater.service", target)
	}
	return nil
}
