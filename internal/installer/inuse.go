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
		found.explainLeftovers(&b, opts.Dir, sys.GOOS)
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
func (u usage) explainLeftovers(b *strings.Builder, dir, goos string) {
	if database := databaseVolume(dir); slices.Contains(u.volumes, database) {
		fmt.Fprintf(b, `

If only %s is lost, the data is still there. This sets a new random password in the database and prints the line for %s. It refuses if the database is in use or was not shut down cleanly:
  %s`, keyPostgresPassword, filepath.Join(dir, ".env"), passwordReset(database, goos))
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

// passwordReset is one command that ends by itself, so no second PostgreSQL can
// stay behind on the volume. Single-user mode opens no port. The lock file is
// checked first, because PostgreSQL takes one from another container for its own
// leftover. The password is made in the container: it is in no argument, and has
// only characters that every reader of the settings file takes literally.
//
// On Linux, setsid keeps Ctrl+C away from the Docker client. Between creating and
// starting the container it would leave one behind, in spite of --rm.
func passwordReset(volume, goos string) string {
	docker := "sudo docker"
	if goos == "linux" {
		docker = "sudo setsid --wait docker"
	}
	const script = `cd "$PGDATA" || exit 1; ` +
		`if [ -e postmaster.pid ] || ! pg_controldata . | grep -q "state: *shut down$"; then ` +
		`echo "Nothing was changed: the database is in use or was not shut down cleanly. Restore the settings file from a backup instead."; exit 1; fi; ` +
		`p=$(od -An -N24 -tx1 /dev/urandom | tr -d " \n"); ` +
		`o=$(echo "ALTER ROLE supermetry PASSWORD \$\$$p\$\$" | postgres --single -D . supermetry 2>&1); s=$?; ` +
		`case "$s$o" in 0*ERROR*|0*FATAL*|0*PANIC*|[1-9]*) echo "The password was not changed: $o"; exit 1;; esac; ` +
		`echo "` + keyPostgresPassword + `=$p"`
	return fmt.Sprintf(docker+" run --rm --network none --user postgres --env LC_ALL=C --volume %s:/var/lib/postgresql --entrypoint sh postgres:%d-alpine -c '%s'", volume, bundledPostgresMajor, script)
}

func databaseVolume(dir string) string { return composeProject(dir) + "_postgres-data" }

// checkDatabaseVolume stops while a container from outside this Compose project
// uses the database volume: a second PostgreSQL on it would lose data. Without
// required, a Docker that does not answer is left to the step that applies the plan.
func checkDatabaseVolume(ctx context.Context, opts Options, required bool, sys System) error {
	if opts.Mode != "docker" {
		return nil
	}
	volume := databaseVolume(opts.Dir)
	output, err := sys.Runner.Run(ctx, "docker", "ps", "--filter", "volume="+volume, "--format", `{{.Names}} {{.Label "com.docker.compose.project"}}`)
	if err != nil {
		if !required {
			return nil
		}
		return errAskDocker(output, err)
	}
	var names []string
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && (len(fields) == 1 || fields[1] != composeProject(opts.Dir)) {
			names = append(names, fields[0])
		}
	}
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("the database volume %s is in use by another container: %s. Nothing was changed. Two PostgreSQL servers on one volume lose data. Stop it first, then run the installer again: sudo docker stop %s", volume, strings.Join(names, ", "), shellWords(names))
}

func errAskDocker(output []byte, err error) error {
	return fmt.Errorf("cannot ask Docker whether Supermetry already runs here. Nothing was changed. Start Docker, or run the installer as a user who may use it: %s: %w", redact(strings.TrimSpace(string(output))), err)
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
			err = errAskDocker(output, runErr)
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
		return fmt.Errorf("a dashboard update to %s has not finished. Nothing was changed. Wait for it, then run the installer again. It may be waiting for Docker or the database, for up to 30 minutes, and then ends by itself. The reason is in: sudo journalctl -u supermetry-updater. To end it sooner, remove the reason or start Supermetry yourself", target)
	}
	return nil
}
