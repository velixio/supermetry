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
	"strings"

	"supermetry/internal/updatehelper"
)

const (
	currentLink = "/opt/supermetry/current"
	serviceFile = "/etc/systemd/system/supermetry.service"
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

	var signs, places []string
	if installed.exists && (docker || sys.GOOS == "linux") {
		// Elsewhere ./.env may be a file prepared for a first installation.
		signs = append(signs, installed.path)
	}
	copies, _ := siblings(installed.path)
	for _, name := range copies {
		if name != installed.path {
			places = append(places, name)
		}
	}
	add := func(moreSigns, morePlaces []string) {
		signs, places = append(signs, moreSigns...), append(places, morePlaces...)
	}
	switch {
	case docker:
		compose := filepath.Join(opts.Dir, "docker-compose.yml")
		if _, err := sys.Stat(compose); !errors.Is(err, fs.ErrNotExist) {
			signs = append(signs, compose)
		}
		if askSystem || len(signs) > 0 {
			moreSigns, morePlaces, err := dockerSigns(ctx, opts.Dir, sys)
			if err != nil && len(signs) == 0 {
				return err
			}
			add(moreSigns, morePlaces)
		}
	case sys.GOOS == "linux":
		add(serviceSigns(ctx, askSystem, sys))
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
	for _, place := range places {
		fmt.Fprintf(&b, "  - %s\n", place)
	}
	b.WriteString("  - a backup of this server or your password manager\n")
	fmt.Fprintf(&b, "Put it back in %s (readable by root only) as %s=..., then run the installer again.\n", installed.path, strings.Join(missing, "=... and "))
	fmt.Fprintf(&b, "Only if %s is lost for good, set a new one there yourself (openssl rand -base64 32); stored two-factor and notification secrets must then be set up again.", keySecretKey)
	return errors.New(b.String())
}

// serviceSigns looks for an installed systemd service.
func serviceSigns(ctx context.Context, askSystem bool, sys System) (signs, places []string) {
	if _, err := sys.Stat(serviceFile); !errors.Is(err, fs.ErrNotExist) {
		signs = append(signs, serviceFile)
	}
	if _, err := sys.Stat(currentLink); !errors.Is(err, fs.ErrNotExist) || sys.previousVersion() != "" {
		signs = append(signs, currentLink)
	}
	if !askSystem && len(signs) == 0 {
		return signs, places
	}
	// This fails without the unit, which is then no sign of an installation.
	output, _ := sys.Runner.Run(ctx, "systemctl", "show", "supermetry", "--property=MainPID", "--value")
	if pid := strings.TrimSpace(string(output)); processID.MatchString(pid) {
		signs = append(signs, "running service, process "+pid)
		places = append(places, "the running service; this shows the value: sudo cat /proc/"+pid+"/environ | tr '\\0' '\\n' | grep '^"+keySecretKey+"='")
	}
	return signs, places
}

var processID = regexp.MustCompile(`^[1-9][0-9]*$`)

// dockerSigns looks for containers and volumes of the Compose project in dir.
func dockerSigns(ctx context.Context, dir string, sys System) (signs, places []string, err error) {
	filter := "label=com.docker.compose.project=" + composeProject(dir)
	list := func(args ...string) []string {
		output, runErr := sys.Runner.Run(ctx, "docker", args...)
		if runErr != nil && err == nil {
			err = fmt.Errorf("cannot ask Docker whether Supermetry already runs here. Nothing was changed: %s: %w", redact(strings.TrimSpace(string(output))), runErr)
		}
		return strings.Fields(string(output))
	}
	for _, name := range list("ps", "--all", "--filter", filter, "--format", "{{.Names}}") {
		signs = append(signs, "container "+name)
		places = append(places, "container "+name+"; this shows the values: sudo docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "+name+" | grep -E '^("+keySecretKey+"|"+keyPostgresPassword+")='")
	}
	for _, name := range list("volume", "ls", "--filter", filter, "--format", "{{.Name}}") {
		signs = append(signs, "volume "+name)
	}
	return signs, places, err
}

var notProjectName = regexp.MustCompile(`[^a-z0-9_-]`)

// composeProject is the project name Compose derives from the directory.
func composeProject(dir string) string {
	if absolute, err := filepath.Abs(dir); err == nil {
		dir = absolute
	}
	return strings.TrimLeft(notProjectName.ReplaceAllString(strings.ToLower(filepath.Base(dir)), ""), "_-")
}

// previousVersion is the version the binary installation runs now.
func (sys System) previousVersion() string {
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
