package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/updatehelper"
)

// installPlan is everything the apply step needs. It holds answers, not file
// contents: only the step that may read the installed settings can merge them.
type installPlan struct {
	Options       Options `json:"options"`
	BaseURLGiven  bool    `json:"base_url_given"`
	ListenGiven   bool    `json:"listen_given"`
	AdminExists   bool    `json:"admin_exists"`
	AdoptedSecret string  `json:"adopted_secret,omitempty"`
	// Download has the downloadSettings of the user, which sudo drops.
	Download map[string]string `json:"download,omitempty"`
}

// downloadSettings are the only environment variables that the root step gets
// from the user.
var downloadSettings = []string{
	"https_proxy", "http_proxy", "no_proxy", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "SUPERMETRY_RELEASE_URL",
}

func applyPlan(ctx context.Context, plan installPlan, interactive bool, p *Prompter, sys System) error {
	if plan.Options.Mode == "docker" {
		return applyDocker(ctx, plan, interactive, p, sys)
	}
	return applyBinary(ctx, plan, interactive, p, sys)
}

func applyBinary(ctx context.Context, plan installPlan, interactive bool, p *Prompter, sys System) error {
	opts := plan.Options
	linux := sys.GOOS == "linux"
	installed, err := loadInstalled(opts, sys)
	if err != nil {
		return err
	}
	if err := checkSecrets(ctx, plan, installed, true, sys); err != nil {
		return err
	}
	settings, err := planSettings(plan, installed)
	if err != nil {
		return err
	}
	if opts.BaseURL, err = settings.checkedBaseURL(); err != nil {
		return err
	}
	if opts.Listen = usableListen(settings.value(keyListen)); opts.Listen == "" {
		return fmt.Errorf("%s in %s is not HOST:PORT. Nothing was changed. Fix it or pass --listen", keyListen, settings.path)
	}
	var proxyFile *plannedFile
	paths := []string{settings.path}
	if linux {
		if err := checkLoopback(opts.Listen, false); err != nil {
			return err
		}
		if _, err := renderDeploymentDescriptor(updatehelper.DeploymentBinary, opts.Listen); err != nil {
			return fmt.Errorf("%w. Nothing was changed", err)
		}
		if !safeReleaseVersion.MatchString(opts.Version) {
			return fmt.Errorf("invalid version %q. Nothing was changed", opts.Version)
		}
		if err := stopDuringUpdate(sys); err != nil {
			return err
		}
		if proxyFile, err = plannedProxy(opts, sys); err != nil {
			return err
		}
		if proxyFile != nil {
			paths = append(paths, proxyFile.Path)
		}
	}
	if interactive {
		if err := confirmFiles(p, paths, settings.path, sys.Stat); err != nil {
			return err
		}
	}

	attempt := startAttempt{version: opts.Version}
	if linux {
		attempt.previous, attempt.guessed = sys.previousBinary(opts.Version)
		if opts.Listen != plan.Options.Listen {
			warnOpenListen(p.out, opts)
		}
	}
	noteKeptAnswers(p.out, plan, settings)
	mode := os.FileMode(0o600)
	if linux {
		mode = 0o640
	}
	if attempt.settingsBackup, err = saveSettings(p.out, installed, settings, mode, sys); err != nil {
		return err
	}
	if linux {
		// "systemctl edit" keeps changes apart, but the unit may have been edited directly.
		if unit, err := sys.ReadFile(serviceFile); err == nil && !bytes.Equal(unit, serviceUnit) {
			backup, err := sys.ReplaceFile(serviceFile, unit, serviceUnit, true)
			if err != nil {
				return err
			}
			fmt.Fprintf(p.out, "Replaced %s; changes made to it by hand are not carried over (previous version: %s). Put them in a drop-in with: sudo systemctl edit supermetry\n", serviceFile, backup)
		}
		fmt.Fprintf(p.out, "Installing Supermetry %s and restarting the service\n", opts.Version)
		if err := installService(ctx, sys.Runner, sys.WriteFile, opts.Version, opts.Listen, !installed.exists); err != nil {
			if sys.currentVersion() == opts.Version {
				attempt.explain(p.out, opts.Listen, binaryLogCommand)
			}
			return err
		}
		fmt.Fprintln(p.out, "Waiting for Supermetry to become ready")
		if err := sys.Ready(ctx, localBaseURL(opts.Listen), 60*time.Second); err != nil {
			logs, _ := sys.Runner.Run(ctx, "journalctl", "-u", "supermetry", "-n", "50", "--no-pager")
			printLogs(p.out, logs)
			attempt.explain(p.out, opts.Listen, binaryLogCommand)
			return err
		}
		if err := restartUpdater(ctx, p.out, sys); err != nil {
			return err
		}
		if err := finishProxy(ctx, opts, proxyFile, interactive, p, sys); err != nil {
			return err
		}
		status, _ := sys.Runner.Run(ctx, "systemctl", "status", "supermetry", "--no-pager", "--lines=0")
		printLogs(p.out, status)
	}

	if linux {
		printFinish(p.out, sys.GOOS, opts.BaseURL, plan.AdminExists, "sudo journalctl -u supermetry -o cat --no-pager")
		fmt.Fprintln(p.out, "Manage the service:")
		for _, action := range []string{"start", "stop", "restart", "enable", "disable"} {
			fmt.Fprintf(p.out, "  sudo systemctl %s supermetry\n", action)
		}
		fmt.Fprintln(p.out, "  "+binaryLogCommand)
		return nil
	}
	printFinish(p.out, sys.GOOS, opts.BaseURL, plan.AdminExists, "")
	fmt.Fprintf(p.out, "Start Supermetry with: supermetry (configuration: %s)\n", settings.path)
	return nil
}

func applyDocker(ctx context.Context, plan installPlan, interactive bool, p *Prompter, sys System) error {
	opts := plan.Options
	installed, err := loadInstalled(opts, sys)
	if err != nil {
		return err
	}
	composePath := filepath.Join(opts.Dir, "docker-compose.yml")
	installedCompose, composeExists, err := readCompose(composePath, sys)
	if err != nil {
		return err
	}
	if err := checkDatabaseVolume(ctx, opts, true, sys); err != nil {
		return err
	}
	if err := checkSecrets(ctx, plan, installed, true, sys); err != nil {
		return err
	}
	image := ""
	if opts.Image == "download" {
		if sys.SignedImage == nil && managedDocker(opts, sys.GOOS) {
			fmt.Fprintf(p.out, "This build has no release keys, so it installs %s without a signed digest. Dashboard updates do not work for it.\n", dockerImage(opts.Version))
		}
		if image, err = downloadImage(ctx, opts, sys); err != nil {
			return err
		}
	}
	edited := composeExists && composeEdited(installedCompose)
	if edited && !opts.ReplaceCompose {
		return errComposeEdited(composePath, installedCompose, image, opts)
	}
	if composeExists && !plan.ListenGiven {
		listen := composeListen(installedCompose)
		if listen == "" {
			return fmt.Errorf("cannot tell which address %s publishes. Nothing was changed. Pass it with --listen HOST:PORT", composePath)
		}
		if listen != opts.Listen {
			fmt.Fprintf(p.out, "Keeping the published address %s (pass --listen to change it)\n", listen)
		}
		opts.Listen = listen
	}
	settingsPlan := plan
	settingsPlan.Options.Listen = opts.Listen
	if sys.GOOS != "linux" {
		settingsPlan.Options.Proxy = "none"
	}
	settings, err := planSettings(settingsPlan, installed)
	if err != nil {
		return err
	}
	if opts.BaseURL, err = settings.checkedBaseURL(); err != nil {
		return err
	}
	if err := checkLoopback(opts.Listen, true); err != nil {
		return err
	}
	composeArgs := []string{"compose", "--project-directory", opts.Dir}
	host, port := composeAddress(opts.Listen)
	managed := managedDocker(opts, sys.GOOS)
	if managed {
		if _, err := renderDeploymentDescriptor(updatehelper.DeploymentDocker, opts.Listen); err != nil {
			return fmt.Errorf("%w. Nothing was changed", err)
		}
		if err := stopDuringUpdate(sys); err != nil {
			return err
		}
	}
	paths := []string{settings.path, composePath}
	var proxyFile *plannedFile
	if sys.GOOS == "linux" {
		if proxyFile, err = plannedProxy(opts, sys); err != nil {
			return err
		}
		if proxyFile != nil {
			paths = append(paths, proxyFile.Path)
		}
	}
	if edited {
		fmt.Fprintf(p.out, "Warning: %s is replaced, and changes made to it by hand are not carried over. The current file is saved next to it. If it stored the database in another volume, Supermetry starts with an empty database until you put that back.\n", composePath)
	}
	if interactive {
		if err := confirmFiles(p, paths, settings.path, sys.Stat); err != nil {
			return err
		}
	}

	noteKeptAnswers(p.out, plan, settings)
	if opts.Listen != plan.Options.Listen {
		warnOpenListen(p.out, opts)
	}
	// The download is the step most likely to fail, so it comes before any change.
	if opts.Image == "build" {
		tree := ""
		if sys.SourceTree != "" && strings.TrimPrefix(opts.Version, "v") == strings.TrimPrefix(sys.Release, "v") {
			tree = sys.SourceTree
		}
		if err := sys.PrepareSource(ctx, opts, tree); err != nil {
			return err
		}
		if tree != "" {
			fmt.Fprintf(p.out, "The downloaded source is the one of Supermetry %s\n", opts.Version)
		} else {
			fmt.Fprintln(p.out, "Warning: the downloaded source was not checked. Only the installer of a release can check it, and only for its own version.")
		}
		if left := leftoverSources(opts.Dir); len(left) > 0 {
			fmt.Fprintf(p.out, "An installer that was stopped earlier left these folders behind. You can delete them if you do not need your own changes to the source in them:\n  %s\n", strings.Join(left, "\n  "))
		}
	} else if err := runAttached(ctx, sys.Runner, nil, p.out, "docker", "pull", image); err != nil {
		return fmt.Errorf("could not download %s; the reason is printed above. Nothing was changed: %w", image, err)
	}
	attempt := startAttempt{version: opts.Version}
	if composeExists {
		attempt.previous, attempt.guessed = previousImage(ctx, installedCompose, opts.Version, image, sys)
	}
	if err := checkUnchanged(installed, sys); err != nil {
		return err
	}
	if current, exists, err := readCompose(composePath, sys); err != nil || exists != composeExists || !bytes.Equal(current, installedCompose) {
		return errChanged(composePath)
	}
	// The download may have taken long enough to start something else.
	if err := checkDatabaseVolume(ctx, opts, true, sys); err != nil {
		return err
	}
	gid := ""
	if managed {
		fmt.Fprintln(p.out, "Installing the update helper")
		if gid, err = installDockerUpdater(ctx, sys.Runner, sys.WriteFile, opts.Listen); err != nil {
			return err
		}
	}
	if attempt.settingsBackup, err = saveSettings(p.out, installed, settings, 0o600, sys); err != nil {
		return err
	}
	compose := RenderCompose(ComposeValues{Version: opts.Version, Image: opts.Image, Ref: image, ListenHost: host, Port: port, Updater: managed, UpdaterGID: gid})
	switch {
	case !composeExists:
		err = sys.WriteFile(composePath, compose, 0o644)
	case !bytes.Equal(installedCompose, compose):
		attempt.composeBackup, err = sys.ReplaceFile(composePath, installedCompose, compose, edited)
		if err == nil && edited {
			fmt.Fprintf(p.out, "Replaced %s (previous version: %s)\n", composePath, attempt.composeBackup)
		}
	}
	if err != nil {
		return err
	}

	dir := shellQuote(opts.Dir)
	if sys.GOOS == "windows" {
		dir = "'" + strings.ReplaceAll(opts.Dir, "'", "''") + "'"
	}
	command := "docker compose --project-directory " + dir
	if sys.GOOS == "linux" && sys.IsRoot {
		// Compose reads .env, which only root can open.
		command = "sudo " + command
	}
	fetch := "pull"
	if opts.Image == "build" {
		fetch = "build"
	}
	for _, args := range [][]string{{fetch}, {"up", "-d"}} {
		if err := runAttached(ctx, sys.Runner, nil, p.out, "docker", append(composeArgs[:3:3], args...)...); err != nil {
			if args[0] == "up" {
				attempt.explain(p.out, opts.Listen, command+" logs --follow supermetry")
			} else {
				fmt.Fprintf(p.out, "The running containers were not touched, but the files in %s are already the new ones. Run the installer again when the cause is fixed.\n", opts.Dir)
			}
			return fmt.Errorf("docker compose %s failed; the reason is printed above: %w", strings.Join(args, " "), err)
		}
	}
	fmt.Fprintln(p.out, "Waiting for Supermetry to become ready")
	if err := sys.Ready(ctx, localBaseURL(opts.Listen), 60*time.Second); err != nil {
		logs, _ := sys.Runner.Run(ctx, "docker", append(composeArgs, "logs", "--tail", "50", "supermetry")...)
		printLogs(p.out, logs)
		attempt.explain(p.out, opts.Listen, command+" logs --follow supermetry")
		return err
	}
	if managed {
		if err := restartUpdater(ctx, p.out, sys); err != nil {
			return err
		}
	}
	adminExists := false
	if sys.SetupRequired != nil {
		setupRequired, err := sys.SetupRequired(ctx, localBaseURL(opts.Listen))
		if err != nil {
			return fmt.Errorf("check setup status: %w", err)
		}
		adminExists = !setupRequired
	}
	if err := finishProxy(ctx, opts, proxyFile, interactive, p, sys); err != nil {
		return err
	}
	printFinish(p.out, sys.GOOS, opts.BaseURL, adminExists, command+" logs --no-log-prefix supermetry")
	// "up" waits for PostgreSQL and reads changed settings; "restart" without a
	// service name would stop PostgreSQL under the application.
	fmt.Fprintln(p.out, "Manage the service (the first command starts it or applies a changed .env):")
	fmt.Fprintf(p.out, "  %s up -d\n", command)
	fmt.Fprintf(p.out, "  %s stop\n", command)
	fmt.Fprintf(p.out, "  %s restart supermetry\n", command)
	return nil
}

// readCompose reads the installed Compose file. A broken link is an error, not a
// missing file: replacing it would lose where the operator keeps the real one.
func readCompose(path string, sys System) (data []byte, exists bool, err error) {
	data, err = sys.ReadFile(path)
	if err == nil {
		return data, true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, false, fmt.Errorf("cannot read the installed Compose file. Nothing was changed. Run the installer as a user who can read it, for example with sudo: %w", err)
	}
	if target, linkErr := os.Readlink(path); linkErr == nil {
		return nil, false, fmt.Errorf("%s is a link to %s, which does not exist. Nothing was changed. Put that file back, or remove the link if you no longer need it, then run the installer again", path, target)
	}
	return nil, false, nil
}

// settingsPath is the settings file of the chosen installation mode.
func settingsPath(opts Options, goos string) string {
	switch {
	case opts.Mode == "docker":
		return filepath.Join(opts.Dir, ".env")
	case goos == "linux":
		return linuxEnvFile
	default:
		return ".env"
	}
}

// managedDocker reports whether the root-owned update helper manages this
// Compose installation. It needs root, also to read the settings afterwards.
func managedDocker(opts Options, goos string) bool {
	return goos == "linux" && opts.Mode == "docker" && opts.Image == "download" && filepath.Clean(opts.Dir) == "/opt/supermetry"
}

// loadInstalled reads the settings file of the chosen installation mode.
func loadInstalled(opts Options, sys System) (settingsFile, error) {
	reader := dotenvDialect
	if opts.Mode == "docker" {
		reader = composeDialect
	} else if sys.GOOS == "linux" {
		reader = systemdDialect
	}
	return loadSettings(settingsPath(opts, sys.GOOS), reader, sys.ReadFile)
}

// planSettings merges the answers into the installed settings. checkSecrets has
// already ruled out that a generated secret replaces a lost one.
func planSettings(plan installPlan, installed settingsFile) (settingsFile, error) {
	opts := plan.Options
	docker := opts.Mode == "docker"
	secrets := []setting{{key: keySecretKey, value: plan.AdoptedSecret}}
	if docker {
		secrets = append(secrets, setting{key: keyPostgresPassword})
	}
	for i := range secrets {
		if secrets[i].value == "" {
			value, err := NewSecretKey()
			if err != nil {
				return settingsFile{}, err
			}
			secrets[i].value = value
		}
	}
	if !installed.exists {
		values := EnvValues{BaseURL: opts.BaseURL, Listen: ":8787", TrustedProxies: trustedProxies(opts), SecretKey: secrets[0].value, Docker: docker}
		if docker {
			values.PostgresPassword = secrets[1].value
		} else {
			values.DatabaseURL, values.Listen = opts.DB.ConnString(), opts.Listen
		}
		fresh := settingsFile{path: installed.path, reader: installed.reader, exists: true, data: RenderEnv(values)}
		return fresh, fresh.parse()
	}
	settings := append(secrets, setting{key: keyBaseURL, value: opts.BaseURL, given: plan.BaseURLGiven})
	if docker {
		if strings.TrimSpace(installed.value(keyTrustedProxies)) == config.DockerGateway && !dockerLoopback(opts.Listen) {
			return settingsFile{}, fmt.Errorf("cannot publish the port beyond loopback with %s=%s. Nothing was changed. Keep --listen 127.0.0.1:8787 or set %s=none in %s first", keyTrustedProxies, config.DockerGateway, keyTrustedProxies, installed.path)
		}
		// The container always listens on 8787; the published address is in the Compose file.
		settings = append(settings, setting{key: keyListen, value: ":8787"})
	} else {
		settings = append(settings,
			setting{key: keyTrustedProxies, value: addTrustedProxy(installed.value(keyTrustedProxies), trustedProxies(opts)), given: true},
			setting{key: keyDatabaseURL, value: opts.DB.ConnString(), given: true},
			setting{key: keyListen, value: opts.Listen, given: plan.ListenGiven},
		)
	}
	merged, err := installed.merge(settings)
	if err != nil {
		return merged, err
	}
	for _, s := range settings {
		if merged.commented(s.key) {
			return merged, fmt.Errorf("%s in %s has a comment after its value, and Supermetry reads that as part of the value. Nothing was changed. Move the comment to its own line, then run the installer again", s.key, merged.path)
		}
	}
	return merged, nil
}

// checkedBaseURL returns the public URL that will be in use. An installed value
// may be invalid, and that has to be known before anything changes.
func (f settingsFile) checkedBaseURL() (string, error) {
	value := f.value(keyBaseURL)
	if validateHTTPURL(value) != nil {
		return "", fmt.Errorf("%s in %s is not an http:// or https:// URL. Nothing was changed. Fix it or pass --base-url", keyBaseURL, f.path)
	}
	return value, nil
}

// checkUnchanged stops when the settings file is no longer the one that was
// read, so that an edit made during the questions or the download survives.
func checkUnchanged(installed settingsFile, sys System) error {
	current, err := sys.ReadFile(installed.path)
	if errors.Is(err, fs.ErrNotExist) && !installed.exists {
		return nil
	}
	if err != nil || !installed.exists || !bytes.Equal(current, installed.data) {
		return errChanged(installed.path)
	}
	return nil
}

// addTrustedProxy adds proxy to an installed list. An empty result means that
// there is nothing to change.
func addTrustedProxy(installed, proxy string) string {
	if proxy == "" || installed == "" || strings.EqualFold(installed, "none") {
		return proxy
	}
	for _, item := range strings.Split(installed, ",") {
		if strings.TrimSpace(item) == proxy {
			return ""
		}
	}
	return installed + "," + proxy
}

func noteKeptAnswers(out io.Writer, plan installPlan, settings settingsFile) {
	if value := settings.value(keyBaseURL); !plan.BaseURLGiven && value != plan.Options.BaseURL {
		fmt.Fprintf(out, "Keeping %s=%s (pass --base-url to change it)\n", keyBaseURL, value)
	}
	if value := settings.value(keyListen); plan.Options.Mode == "binary" && !plan.ListenGiven && value != plan.Options.Listen {
		fmt.Fprintf(out, "Keeping %s=%s (pass --listen to change it)\n", keyListen, value)
	}
}

// saveSettings writes the merged settings and returns the name of the backup, if
// there was something to replace.
func saveSettings(out io.Writer, installed, settings settingsFile, mode os.FileMode, sys System) (string, error) {
	if err := checkUnchanged(installed, sys); err != nil {
		return "", err
	}
	if !installed.exists {
		fmt.Fprintf(out, "Writing %s\n", settings.path)
		return "", sys.WriteFile(settings.path, settings.data, mode)
	}
	if bytes.Equal(installed.data, settings.data) {
		fmt.Fprintf(out, "Settings in %s are unchanged\n", settings.path)
		return "", nil
	}
	backup, err := sys.ReplaceFile(settings.path, installed.data, settings.data, true)
	if err == nil {
		fmt.Fprintf(out, "Updated %s; your other settings and the secret key are kept (previous version: %s)\n", settings.path, backup)
	}
	return backup, err
}

func finishProxy(ctx context.Context, opts Options, file *plannedFile, interactive bool, p *Prompter, sys System) error {
	backup, err := applyProxyFile(opts.Proxy, file, sys)
	if err != nil {
		return err
	}
	if backup != "" {
		fmt.Fprintf(p.out, "Updated %s (previous version: %s)\n", file.Path, backup)
	}
	return configureProxy(ctx, opts.Proxy, proxyDomain(opts.BaseURL), !interactive, p, sys.LookPath, sys.Runner)
}

// handOffPrivileged applies the plan in a root child process, which prints its
// own progress, errors and finish message to this terminal.
func handOffPrivileged(ctx context.Context, plan installPlan, p *Prompter, sys System) error {
	opts := plan.Options
	settings := settingsPath(opts, sys.GOOS)
	fmt.Fprintln(p.out, "Supermetry needs sudo to apply this plan:")
	fmt.Fprintf(p.out, "  write %s (an existing file keeps its secret key and other settings; the previous version is saved next to it)\n", settings)
	if opts.Mode == "binary" {
		fmt.Fprintf(p.out, "  install /opt/supermetry/versions/%s/supermetry\n", opts.Version)
		fmt.Fprintln(p.out, "  write /etc/systemd/system/supermetry.service")
	} else {
		compose := filepath.Join(opts.Dir, "docker-compose.yml")
		note := ""
		// Without read access here, the root step finds out before it changes anything.
		if installed, err := sys.ReadFile(compose); err == nil && composeEdited(installed) {
			if !opts.ReplaceCompose {
				image, err := downloadImage(ctx, opts, sys)
				if err != nil {
					return err
				}
				return errComposeEdited(compose, installed, image, opts)
			}
			note = " (changes made to it by hand are not carried over; the current file is saved next to it)"
		}
		fmt.Fprintf(p.out, "  write %s%s\n", compose, note)
	}
	fmt.Fprintln(p.out, "  install /opt/supermetry/updater/supermetry")
	fmt.Fprintf(p.out, "  write %s\n", deploymentDescriptorPath)
	fmt.Fprintln(p.out, "  write /etc/systemd/system/supermetry-updater.socket")
	fmt.Fprintln(p.out, "  write /etc/systemd/system/supermetry-updater.service")
	if path := proxyPath(opts.Proxy); path != "" {
		fmt.Fprintf(p.out, "  write %s and reload %s\n", path, opts.Proxy)
	}
	if opts.Mode == "binary" {
		fmt.Fprintln(p.out, "  start or restart the supermetry service")
	} else {
		fmt.Fprintln(p.out, "  start or replace the containers with docker compose")
	}
	if !opts.Yes {
		confirmed, err := p.Confirm("Apply this plan with sudo", false)
		if err != nil {
			return err
		}
		if !confirmed {
			return errInstallDeclined
		}
	}
	plan.Download = map[string]string{}
	for _, name := range downloadSettings {
		if value := os.Getenv(name); value != "" {
			plan.Download[name] = value
		}
	}
	payload, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	// The plan holds the database password. It goes through a pipe, so nothing is
	// left on disk when the user presses Ctrl+C. sudo still asks for its own
	// password, because it reads that from /dev/tty and not from standard input.
	if err := runAttached(ctx, sys.Runner, bytes.NewReader(payload), p.out, "sudo", executable, "install", "--apply", "-"); err != nil {
		return fmt.Errorf("the installation did not finish; the reason is printed above (sudo: %w)", err)
	}
	return nil
}

// applySavedPlan reads the plan from standard input. A plan that was cut off is
// not valid JSON and changes nothing.
func applySavedPlan(ctx context.Context, path string, p *Prompter, sys System) error {
	if !sys.IsRoot {
		return errors.New("--apply requires root")
	}
	if path != "-" {
		return errors.New("--apply is internal and only reads the plan from standard input (-)")
	}
	payload, err := io.ReadAll(io.LimitReader(p.in, 1<<20))
	if err != nil {
		return err
	}
	var plan installPlan
	if err := json.Unmarshal(payload, &plan); err != nil {
		return fmt.Errorf("read the installation plan. Nothing was changed: %w", err)
	}
	for _, name := range downloadSettings {
		if value := plan.Download[name]; value != "" {
			if err := os.Setenv(name, value); err != nil {
				return err
			}
		}
	}
	return applyPlan(ctx, plan, false, p, sys)
}
