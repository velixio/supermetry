package installer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// installPlan is everything the apply step needs. It holds answers, not file
// contents: only the step that may read the installed settings can merge them.
type installPlan struct {
	Options       Options `json:"options"`
	BaseURLGiven  bool    `json:"base_url_given"`
	ListenGiven   bool    `json:"listen_given"`
	AdminExists   bool    `json:"admin_exists"`
	AdoptedSecret string  `json:"adopted_secret,omitempty"`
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
	installed, err := loadSettings(settingsPath(opts, sys.GOOS), sys.ReadFile)
	if err != nil {
		return err
	}
	settings, err := planSettings(plan, installed, plan.AdminExists)
	if err != nil {
		return err
	}
	opts.BaseURL = settings.value(keyBaseURL)
	if opts.Listen = usableListen(settings.value(keyListen)); opts.Listen == "" {
		return fmt.Errorf("%s in %s is not HOST:PORT. Nothing was changed. Fix it or pass --listen", keyListen, settings.path)
	}
	var proxyFile *plannedFile
	paths := []string{settings.path}
	if linux {
		if _, err := renderDeploymentDescriptor("binary", opts.Listen); err != nil {
			return fmt.Errorf("listen address %s cannot be used: the service must be reachable on this machine at 127.0.0.1, so use 127.0.0.1:PORT or 0.0.0.0:PORT with --listen. Nothing was changed: %w", opts.Listen, err)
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

	if plan.AdminExists && !installed.exists && plan.AdoptedSecret == "" {
		fmt.Fprintf(p.out, "Warning: this database is already in use, but there is no settings file at %s, so a new %s was generated. If you still have the previous key, put it in that file and restart Supermetry; without it, stored two-factor and notification secrets cannot be read.\n", settings.path, keySecretKey)
	}
	noteKeptAnswers(p.out, plan, settings)
	mode := os.FileMode(0o600)
	if linux {
		mode = 0o640
	}
	if err := saveSettings(p.out, installed, settings, mode, sys); err != nil {
		return err
	}
	if linux {
		fmt.Fprintf(p.out, "Installing Supermetry %s and restarting the service\n", opts.Version)
		if err := installService(ctx, sys.Runner, sys.WriteFile, opts.Version, opts.Listen, !installed.exists); err != nil {
			return err
		}
		fmt.Fprintln(p.out, "Waiting for Supermetry to become ready")
		if err := sys.Ready(ctx, localBaseURL(opts.Listen), 60*time.Second); err != nil {
			logs, _ := sys.Runner.Run(ctx, "journalctl", "-u", "supermetry", "-n", "50", "--no-pager")
			printLogs(p.out, logs)
			return err
		}
		if err := finishProxy(ctx, opts, proxyFile, interactive, p, sys); err != nil {
			return err
		}
		status, _ := sys.Runner.Run(ctx, "systemctl", "status", "supermetry", "--no-pager", "--lines=0")
		printLogs(p.out, status)
	}

	if linux {
		printFinish(p.out, opts.BaseURL, plan.AdminExists, "sudo journalctl -u supermetry -o cat --no-pager")
		fmt.Fprintln(p.out, "Manage the service:")
		for _, action := range []string{"start", "stop", "restart", "enable", "disable"} {
			fmt.Fprintf(p.out, "  sudo systemctl %s supermetry\n", action)
		}
		fmt.Fprintln(p.out, "  sudo journalctl -u supermetry -f")
		return nil
	}
	printFinish(p.out, opts.BaseURL, plan.AdminExists, "")
	fmt.Fprintf(p.out, "Start Supermetry with: supermetry (configuration: %s)\n", settings.path)
	return nil
}

func applyDocker(ctx context.Context, plan installPlan, interactive bool, p *Prompter, sys System) error {
	opts := plan.Options
	installed, err := loadSettings(settingsPath(opts, sys.GOOS), sys.ReadFile)
	if err != nil {
		return err
	}
	composePath := filepath.Join(opts.Dir, "docker-compose.yml")
	installedCompose, err := sys.ReadFile(composePath)
	composeExists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot read the installed Compose file. Nothing was changed: %w", err)
	}
	if listen := composeListen(installedCompose); listen != "" && !plan.ListenGiven {
		if listen != opts.Listen {
			fmt.Fprintf(p.out, "Keeping the published address %s (pass --listen to change it)\n", listen)
		}
		opts.Listen = listen
	}
	settings, err := planSettings(plan, installed, composeExists)
	if err != nil {
		return err
	}
	opts.BaseURL = settings.value(keyBaseURL)
	host, port, err := net.SplitHostPort(opts.Listen)
	if err != nil {
		return errors.New("--listen must be HOST:PORT")
	}
	managed := managedDocker(opts, sys.GOOS)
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
	if interactive {
		if err := confirmFiles(p, paths, settings.path, sys.Stat); err != nil {
			return err
		}
	}

	noteKeptAnswers(p.out, plan, settings)
	gid := ""
	if managed {
		fmt.Fprintln(p.out, "Installing the update helper")
		if gid, err = installDockerUpdater(ctx, sys.Runner, sys.WriteFile, opts.Listen); err != nil {
			return err
		}
	}
	if err := saveSettings(p.out, installed, settings, 0o600, sys); err != nil {
		return err
	}
	compose := RenderCompose(ComposeValues{Version: opts.Version, Image: opts.Image, ListenHost: host, Port: port, Updater: managed, UpdaterGID: gid})
	if !composeExists {
		err = sys.WriteFile(composePath, compose, 0o644)
	} else if !bytes.Equal(installedCompose, compose) {
		fmt.Fprintf(p.out, "Replacing %s (previous version: %s)\n", composePath, backupPath(composePath))
		err = sys.ReplaceFile(composePath, installedCompose, compose)
	}
	if err != nil {
		return err
	}

	composeArgs := []string{"compose", "--project-directory", opts.Dir}
	fetch := "pull"
	if opts.Image == "build" {
		fetch = "build"
		if err := sys.PrepareSource(ctx, opts); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{fetch}, {"up", "-d"}} {
		if err := runAttached(ctx, sys.Runner, p.out, "docker", append(composeArgs[:3:3], args...)...); err != nil {
			return fmt.Errorf("docker compose %s failed; the reason is printed above: %w", strings.Join(args, " "), err)
		}
	}
	fmt.Fprintln(p.out, "Waiting for Supermetry to become ready")
	if err := sys.Ready(ctx, localBaseURL(opts.Listen), 60*time.Second); err != nil {
		logs, _ := sys.Runner.Run(ctx, "docker", append(composeArgs, "logs", "--tail", "50", "supermetry")...)
		printLogs(p.out, logs)
		return err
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
	command := "docker compose --project-directory " + shellQuote(opts.Dir)
	if sys.GOOS == "linux" && sys.IsRoot {
		// Compose reads .env, which only root can open.
		command = "sudo " + command
	}
	printFinish(p.out, opts.BaseURL, adminExists, command+" logs --no-log-prefix supermetry")
	fmt.Fprintf(p.out, "Manage the service with: %s start|stop|restart\n", command)
	return nil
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

// planSettings merges the answers into the installed settings. usedBefore means
// that a server already ran with these settings, so a missing secret key is a
// damaged file and not a first installation.
func planSettings(plan installPlan, installed settingsFile, usedBefore bool) (settingsFile, error) {
	opts := plan.Options
	docker := opts.Mode == "docker"
	secrets := []setting{{key: keySecretKey, value: plan.AdoptedSecret}}
	if docker {
		secrets = append(secrets, setting{key: keyPostgresPassword})
	}
	for i := range secrets {
		key := secrets[i].key
		if installed.exists && usedBefore && installed.value(key) == "" && !installed.ambiguous(key) {
			return settingsFile{}, fmt.Errorf("%s has no %s, but this installation is already in use. A new value would make its stored data unreadable. Nothing was changed. Restore the original value from a backup, then run the installer again", installed.path, key)
		}
		if secrets[i].value == "" {
			value, err := NewSecretKey()
			if err != nil {
				return settingsFile{}, err
			}
			secrets[i].value = value
		}
	}
	if !installed.exists {
		values := EnvValues{BaseURL: opts.BaseURL, Listen: ":8787", TrustedProxies: trustedProxies(opts.Proxy), SecretKey: secrets[0].value, Docker: docker}
		if docker {
			values.PostgresPassword = secrets[1].value
		} else {
			values.DatabaseURL, values.Listen = opts.DB.ConnString(), opts.Listen
		}
		fresh := settingsFile{path: installed.path, exists: true, data: RenderEnv(values)}
		return fresh, fresh.parse()
	}
	settings := append(secrets,
		setting{key: keyBaseURL, value: opts.BaseURL, given: plan.BaseURLGiven},
		setting{key: keyTrustedProxies, value: addTrustedProxy(installed.value(keyTrustedProxies), trustedProxies(opts.Proxy)), given: true},
	)
	if docker {
		// The container always listens on 8787; the published address is in the Compose file.
		settings = append(settings, setting{key: keyListen, value: ":8787"})
	} else {
		settings = append(settings,
			setting{key: keyDatabaseURL, value: opts.DB.ConnString(), given: true},
			setting{key: keyListen, value: opts.Listen, given: plan.ListenGiven},
		)
	}
	return installed.merge(settings)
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

func saveSettings(out io.Writer, installed, settings settingsFile, mode os.FileMode, sys System) error {
	if !installed.exists {
		fmt.Fprintf(out, "Writing %s\n", settings.path)
		return sys.WriteFile(settings.path, settings.data, mode)
	}
	if bytes.Equal(installed.data, settings.data) {
		fmt.Fprintf(out, "Settings in %s are unchanged\n", settings.path)
		return nil
	}
	fmt.Fprintf(out, "Updating %s; your other settings and the secret key are kept (previous version: %s)\n", settings.path, backupPath(settings.path))
	return sys.ReplaceFile(settings.path, installed.data, settings.data)
}

var composePort = regexp.MustCompile(`(?m)^\s+- "([^"\s]+:\d+):8787"\s*$`)

// composeListen returns the published address of an installed Compose file.
func composeListen(compose []byte) string {
	if match := composePort.FindSubmatch(compose); match != nil {
		return usableListen(string(match[1]))
	}
	return ""
}

// usableListen completes a listen address the server accepts, such as :8787, to
// HOST:PORT. It returns an empty string for an invalid address.
func usableListen(value string) string {
	host, port, err := net.SplitHostPort(value)
	if err != nil || port == "" {
		return ""
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, port)
}

func finishProxy(ctx context.Context, opts Options, file *plannedFile, interactive bool, p *Prompter, sys System) error {
	if err := applyProxyFile(ctx, opts.Proxy, file, sys); err != nil {
		return err
	}
	return configureProxy(ctx, opts.Proxy, proxyDomain(opts.BaseURL), !interactive, p, sys.LookPath, sys.Runner)
}

// handOffPrivileged applies the plan in a root child process, which prints its
// own progress, errors and finish message to this terminal.
func handOffPrivileged(ctx context.Context, plan installPlan, p *Prompter, sys System) error {
	opts := plan.Options
	settings := settingsPath(opts, sys.GOOS)
	fmt.Fprintln(p.out, "Supermetry needs sudo to apply this plan:")
	fmt.Fprintf(p.out, "  write %s (an existing file keeps its secret key and other settings, and is saved as %s)\n", settings, backupPath(settings))
	if opts.Mode == "binary" {
		fmt.Fprintf(p.out, "  install /opt/supermetry/versions/%s/supermetry\n", opts.Version)
		fmt.Fprintln(p.out, "  write /etc/systemd/system/supermetry.service")
	} else {
		fmt.Fprintf(p.out, "  write %s\n", filepath.Join(opts.Dir, "docker-compose.yml"))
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
	payload, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	// The plan holds the database password: private, and removed in every case.
	path := filepath.Join(os.TempDir(), fmt.Sprintf("supermetry-install-%d.json", os.Getpid()))
	defer os.Remove(path)
	if err := sys.WriteFile(path, payload, 0o600); err != nil {
		return err
	}
	if err := runAttached(ctx, sys.Runner, p.out, "sudo", executable, "install", "--apply", path); err != nil {
		return fmt.Errorf("the installation did not finish; the reason is printed above (sudo: %w)", err)
	}
	return nil
}

func applySavedPlan(ctx context.Context, path string, p *Prompter, sys System) error {
	if !sys.IsRoot {
		return errors.New("--apply requires root")
	}
	payload, err := sys.ReadFile(path)
	if err != nil {
		return err
	}
	var plan installPlan
	if err := json.Unmarshal(payload, &plan); err != nil {
		return fmt.Errorf("read the installation plan: %w", err)
	}
	return applyPlan(ctx, plan, false, p, sys)
}
