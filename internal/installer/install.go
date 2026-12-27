package installer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/updatehelper"
)

// Options mirrors the interactive installer questions.
type Options struct {
	Mode    string
	DotEnv  string // dotenv file offered as answers; empty disables
	BaseURL string
	DB      DBConfig
	Listen  string
	Proxy   string
	Image   string
	Dir     string
	Yes     bool
	Version string
	Apply   string
	DryRun  bool
	// ReplaceCompose replaces a docker-compose.yml that was edited by hand.
	ReplaceCompose bool

	adoptedSecret string // key of an adopted dotenv file, for a new settings file
}

// System contains installer side effects so flow tests can remain isolated.
type System struct {
	Runner    Runner
	WriteFile func(path string, data []byte, mode os.FileMode) error
	// ReplaceFile replaces an existing file that still has the content previous,
	// keeping its owner and mode. With backup it returns the name of a new copy.
	ReplaceFile func(path string, previous, data []byte, backup bool) (string, error)
	Readlink    func(path string) (string, error)
	ReadDir     func(path string) ([]os.DirEntry, error)
	// ActiveUpdate returns the target of an unfinished dashboard update.
	ActiveUpdate func() (string, error)
	// ClientMajor returns the major version of a PostgreSQL client command.
	ClientMajor   func(ctx context.Context, tool string) (int, error)
	GOOS          string
	IsRoot        bool
	LookPath      func(file string) (string, error)
	Check         func(ctx context.Context, conn string) (int, error)
	AdminExists   func(ctx context.Context, conn string) (bool, error)
	CheckPort     func(listen string) error
	Ready         func(ctx context.Context, baseURL string, timeout time.Duration) error
	ReadFile      func(path string) ([]byte, error)
	SetupRequired func(ctx context.Context, baseURL string) (bool, error)
	Stat          func(path string) (os.FileInfo, error)
	// PrepareSource downloads the source for a local build. tree is the Git hash
	// that its files must have, or empty if this program does not know it.
	PrepareSource func(ctx context.Context, opts Options, tree string) error
	// Release is the version of this program, and SourceTree the Git hash of the
	// files of that release. SourceTree is empty in a build of one's own.
	Release    string
	SourceTree string
	// SignedImage returns the image of a release by the digest in its signed
	// manifest. It is nil in a build without release keys.
	SignedImage func(ctx context.Context, version string) (string, error)
	LocalIP     func() (string, error)
}

type commandRunner struct{}

func (commandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

type plannedFile struct {
	Path     string
	Data     []byte
	Mode     os.FileMode
	Previous []byte // content that Data was merged into, if the file existed
}

var errInstallDeclined = errors.New("installation declined")

// DefaultSystem returns the real operating-system integrations used by the
// command-line installer.
func DefaultSystem() System {
	sys := withSystemDefaults(System{})
	sys.AdminExists = CheckAdminExists
	sys.CheckPort = checkPortAvailable
	sys.SetupRequired = CheckSetupRequired
	sys.ClientMajor = clientMajor
	sys.ActiveUpdate = func() (string, error) { return activeUpdate(updatehelper.DefaultJobStoreDir) }
	sys.PrepareSource = prepareDockerBuildSource
	if runtime.GOOS == "linux" {
		current, err := user.Current()
		sys.IsRoot = err == nil && current.Uid == "0"
	}
	return sys
}

// Release artifacts and image tags omit v. dockerSource adds it for Git tags.
func releaseNumber(version string) string {
	if len(version) > 1 && version[0] == 'v' && version[1] >= '0' && version[1] <= '9' {
		return version[1:]
	}
	return version
}

// Run performs an interactive or unattended installation.
func Run(ctx context.Context, opts Options, p *Prompter, sys System) error {
	sys = withSystemDefaults(sys)
	if opts.DryRun && opts.Apply != "" {
		return errors.New("--dry-run cannot be combined with --apply")
	}
	if opts.Apply != "" {
		return applySavedPlan(ctx, opts.Apply, p, sys)
	}
	if opts.Yes || opts.DryRun {
		if err := validateUnattended(opts); err != nil {
			return err
		}
	}

	var err error
	interactive := !opts.Yes && !opts.DryRun
	if opts.Mode == "" {
		opts.Mode = "binary"
		if _, dockerErr := sys.Runner.Run(ctx, "docker", "compose", "version"); dockerErr == nil {
			opts.Mode, err = p.Choose("Install mode", []string{"binary", "docker"}, "binary")
			if err != nil {
				return err
			}
		}
	}
	opts.Version = releaseNumber(opts.Version)
	if opts.Mode != "binary" && opts.Mode != "docker" {
		return fmt.Errorf("--mode must be binary or docker")
	}
	if opts.Mode == "docker" {
		if opts.Dir == "" {
			opts.Dir = "./supermetry"
			if sys.GOOS == "linux" {
				opts.Dir = "/opt/supermetry"
			}
		}
		if opts.Image == "" {
			opts.Image = "download"
		}
		if opts.Image != "download" && opts.Image != "build" {
			return errors.New("--image must be download or build")
		}
		if opts.Image == "build" && opts.Version != "" && !safeReleaseVersion.MatchString(opts.Version) {
			return fmt.Errorf("invalid version %q. Nothing was changed", opts.Version)
		}
	}
	if !opts.DryRun {
		if err := checkRequirements(ctx, opts, sys); err != nil {
			return err
		}
	}
	// An installed settings file already has the answers. A file that happens to be
	// in the current folder must not point an upgrade at another database.
	settings := settingsPath(opts, sys.GOOS)
	_, statErr := sys.Stat(settings)
	upgrade := !errors.Is(statErr, fs.ErrNotExist) && filepath.Clean(settings) != filepath.Clean(opts.DotEnv)
	if interactive && !upgrade {
		if opts, err = adoptDotEnv(opts, p); err != nil {
			return err
		}
	}

	// The installed settings are the suggested answers when this user can read
	// them. Otherwise the step that runs as root merges them.
	installed, err := loadInstalled(opts, sys)
	if err != nil && !opts.DryRun && !(needsSudo(opts, sys) && errors.Is(err, fs.ErrPermission)) {
		return err
	}
	if err == nil && !opts.DryRun {
		// Say so before the questions when the files alone show it.
		if err := checkDatabaseVolume(ctx, opts, false, sys); err != nil {
			return err
		}
		early := installPlan{Options: opts, AdoptedSecret: opts.adoptedSecret}
		if err := checkSecrets(ctx, early, installed, false, sys); err != nil {
			return err
		}
	}
	installedListen := usableListen(installed.value(keyListen))
	if opts.Mode == "docker" {
		compose, _, err := readCompose(filepath.Join(opts.Dir, "docker-compose.yml"), sys)
		if err != nil && !opts.DryRun && !errors.Is(err, fs.ErrPermission) {
			return err
		}
		installedListen = composeListen(compose)
	}
	plan := installPlan{ListenGiven: opts.Listen != "", BaseURLGiven: opts.BaseURL != "", AdoptedSecret: opts.adoptedSecret}
	// The listen address comes first so the public URL can default to it.
	if opts.Listen == "" {
		opts.Listen = defaultString(installedListen, "127.0.0.1:8787")
		if interactive {
			answer, err := p.Ask("Listen address (0.0.0.0:8787 to accept other devices)", opts.Listen, validateListen)
			if err != nil {
				return err
			}
			plan.ListenGiven = answer != opts.Listen
			opts.Listen = answer
		}
	} else if err := validateListen(opts.Listen); err != nil {
		return err
	}
	if sys.GOOS == "linux" || opts.Mode == "docker" {
		// An installed address that this user cannot read is checked by the root step.
		if err := checkLoopback(opts.Listen, opts.Mode == "docker"); err != nil {
			return err
		}
	}
	if !opts.DryRun {
		warnOpenListen(p.out, opts)
	}
	if opts.BaseURL == "" {
		suggested := defaultString(installed.value(keyBaseURL), suggestBaseURL(opts.Listen, sys.LocalIP))
		opts.BaseURL, err = p.Ask("Public URL", suggested, validateHTTPURL)
		if err != nil {
			return err
		}
		plan.BaseURLGiven = opts.BaseURL != suggested
	} else if err := validateHTTPURL(opts.BaseURL); err != nil {
		return err
	}
	if opts.Proxy == "" {
		if !interactive || sys.GOOS != "linux" {
			opts.Proxy = "none"
		} else {
			opts.Proxy, err = p.Choose("Reverse proxy", []string{"nginx", "caddy", "none"}, "none")
			if err != nil {
				return err
			}
		}
	}
	if opts.Proxy != "none" && opts.Proxy != "nginx" && opts.Proxy != "caddy" {
		return errors.New("--proxy must be nginx, caddy or none")
	}
	if opts.Version == "" {
		opts.Version = "latest"
	}
	if opts.DryRun {
		return printDryRun(ctx, opts, p, sys)
	}
	if sys.GOOS == "linux" && opts.Proxy != "none" {
		if _, err := sys.LookPath(opts.Proxy); err != nil {
			fmt.Fprintf(p.out, "%s is not installed. Install it, then rerun this installer (for example: sudo apt install %s).\n", opts.Proxy, opts.Proxy)
			opts.Proxy = "none"
		}
	}

	portMarker := settingsPath(opts, sys.GOOS)
	if opts.Mode == "docker" {
		portMarker = filepath.Join(opts.Dir, "docker-compose.yml")
		if managedDocker(opts, sys.GOOS) {
			warnOldClients(ctx, p.out, opts, bundledPostgresMajor, sys)
		}
	} else {
		if opts.DB.URL == "" && opts.DB.Host == "" {
			current := opts.DB
			current.URL = installed.value(keyDatabaseURL)
			if opts.DB, err = askDB(p, current); err != nil {
				return err
			}
		}
		if opts.DB, plan.AdminExists, err = checkDatabase(ctx, opts, p, sys); err != nil {
			return err
		}
	}
	if err := checkInstallPort(opts.Listen, portMarker, sys); err != nil {
		return err
	}
	plan.Options = opts
	if needsSudo(opts, sys) {
		err = handOffPrivileged(ctx, plan, p, sys)
	} else {
		err = applyPlan(ctx, plan, interactive, p, sys)
	}
	if errors.Is(err, errInstallDeclined) {
		fmt.Fprintln(p.out, "Stopped. Nothing was changed.")
		return nil
	}
	return err
}

// checkDatabase tests the connection, asking again in an interactive run, and
// reports whether the database already has an admin account.
func checkDatabase(ctx context.Context, opts Options, p *Prompter, sys System) (DBConfig, bool, error) {
	for {
		version, err := sys.Check(ctx, opts.DB.ConnString())
		if err == nil {
			if version < 140000 {
				return opts.DB, false, fmt.Errorf("PostgreSQL 14 or newer is required; server reports %s", postgresMajor(version))
			}
			if version < 180000 {
				fmt.Fprintln(p.out, "Warning: PostgreSQL 18 is the tested baseline and is recommended because it is the bundled version and the only version exercised by CI; older supported versions are not regularly tested.")
			}
			warnOldClients(ctx, p.out, opts, version/10000, sys)
			if sys.AdminExists == nil {
				return opts.DB, false, nil
			}
			adminExists, err := sys.AdminExists(ctx, opts.DB.ConnString())
			if err != nil {
				return opts.DB, false, fmt.Errorf("check for an existing admin account: %w", err)
			}
			return opts.DB, adminExists, nil
		}
		if opts.Yes {
			return opts.DB, false, err
		}
		var checkErr *CheckError
		if errors.As(err, &checkErr) {
			fmt.Fprintln(p.out, checkErr.Reason)
		} else {
			fmt.Fprintln(p.out, err)
		}
		opts.DB, err = askDB(p, opts.DB)
		if err != nil {
			return opts.DB, false, err
		}
	}
}

func askDB(p *Prompter, current DBConfig) (DBConfig, error) {
	var err error
	label := "Database URL (leave blank for separate settings, which hide the password)"
	if current.URL != "" {
		label = "Database URL (- for separate settings)"
	}
	current.URL, err = p.askShowing(label, current.URL, maskDatabaseURL(current.URL), nil)
	if err != nil {
		return current, err
	}
	if current.URL == "-" {
		current.URL = ""
	}
	if current.URL != "" {
		return current, nil
	}
	current.Host, err = p.Ask("Database host", defaultString(current.Host, "localhost"), required("database host"))
	if err != nil {
		return current, err
	}
	current.Port, err = p.Ask("Database port", defaultString(current.Port, "5432"), required("database port"))
	if err != nil {
		return current, err
	}
	current.User, err = p.Ask("Database user", defaultString(current.User, "supermetry"), required("database user"))
	if err != nil {
		return current, err
	}
	current.Password, err = p.AskSecret("Database password", current.Password)
	if err != nil {
		return current, err
	}
	current.Name, err = p.Ask("Database name", defaultString(current.Name, "supermetry"), required("database name"))
	if err != nil {
		return current, err
	}
	sslDefault := current.SSLMode
	if sslDefault == "" {
		sslDefault = "require"
		if current.Host == "localhost" || current.Host == "127.0.0.1" || current.Host == "::1" {
			sslDefault = "disable"
		}
	}
	current.SSLMode, err = p.Choose("Database SSL mode", []string{"disable", "require", "verify-ca", "verify-full"}, sslDefault)
	return current, err
}

func validateUnattended(opts Options) error {
	if opts.Mode == "" {
		return errors.New("--mode is required with --yes or --dry-run")
	}
	if opts.BaseURL == "" {
		return errors.New("--base-url is required with --yes or --dry-run")
	}
	if opts.Mode == "binary" && opts.DB.URL == "" && opts.DB.Host == "" {
		return errors.New("--database-url or --db-host settings are required with --yes or --dry-run")
	}
	if opts.Mode == "binary" && opts.DB.URL == "" && (opts.DB.Port == "" || opts.DB.User == "" || opts.DB.Password == "" || opts.DB.Name == "") {
		return errors.New("--db-port, --db-user, --db-password and --db-name are required with --yes or --dry-run")
	}
	return nil
}

func validateHTTPURL(value string) error {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("public URL must be an http:// or https:// URL")
	}
	return nil
}

func localBaseURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	switch host {
	case "", "0.0.0.0", "::", "localhost":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func required(label string) func(string) error {
	return func(value string) error {
		if value == "" {
			return fmt.Errorf("%s is required", label)
		}
		return nil
	}
}

func defaultString(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func dockerLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	return err == nil && (host == "localhost" || net.ParseIP(host).IsLoopback())
}

func trustedProxies(opts Options) string {
	managed := opts.Proxy == "nginx" || opts.Proxy == "caddy"
	switch {
	case !managed:
		return "" // The default covers a proxy that the owner runs, also in another container.
	case opts.Mode != "docker":
		return "127.0.0.1"
	case dockerLoopback(opts.Listen):
		return config.DockerGateway
	default:
		return "none" // Outside clients can reach the port past the proxy.
	}
}

// proxyPath is the configuration file the installer manages for proxy.
func proxyPath(proxy string) string {
	switch proxy {
	case "nginx":
		return "/etc/nginx/conf.d/supermetry.conf"
	case "caddy":
		return "/etc/caddy/Caddyfile"
	}
	return ""
}

// plannedProxy renders the proxy configuration, or returns nil without a proxy.
func plannedProxy(opts Options, sys System) (*plannedFile, error) {
	if opts.Proxy == "none" || opts.Proxy == "" {
		return nil, nil
	}
	domain, path := proxyDomain(opts.BaseURL), proxyPath(opts.Proxy)
	switch opts.Proxy {
	case "nginx":
		return &plannedFile{Path: path, Data: RenderNginx(domain, opts.Listen), Mode: 0o644}, nil
	case "caddy":
		existing, err := sys.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		merged, err := mergeCaddyfile(existing, RenderCaddy(domain, opts.Listen), domain)
		if err != nil {
			return nil, err
		}
		return &plannedFile{Path: path, Data: merged, Mode: 0o644, Previous: existing}, nil
	default:
		return nil, errors.New("--proxy must be nginx, caddy or none")
	}
}

func mergeCaddyfile(existing, block []byte, domain string) ([]byte, error) {
	if len(existing) == 0 {
		return block, nil
	}
	const begin = "# BEGIN SUPERMETRY"
	const end = "# END SUPERMETRY"
	text := string(existing)
	if start := strings.Index(text, begin); start >= 0 {
		finish := strings.Index(text[start:], end)
		if finish < 0 {
			return nil, errors.New("Caddyfile has an incomplete Supermetry block; restore the backup or fix the markers before rerunning")
		}
		finish = start + finish + len(end)
		return []byte(text[:start] + strings.TrimSpace(string(block)) + text[finish:]), nil
	}
	legacy := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(domain) + ` \{\n[ \t]+reverse_proxy [^\n]+\n\}\n?`)
	if legacy.Match(existing) {
		return legacy.ReplaceAll(existing, bytes.TrimSpace(block)), nil
	}
	if strings.Contains(text, domain) {
		return nil, fmt.Errorf("Caddyfile already contains %s in an unmanaged block; edit it manually before rerunning", domain)
	}
	data := append(bytes.TrimRight(existing, "\n"), '\n', '\n')
	return append(data, block...), nil
}

func confirmFiles(p *Prompter, paths []string, settings string, stat func(string) (os.FileInfo, error)) error {
	for _, path := range paths {
		if _, err := stat(path); err != nil {
			continue
		}
		question := "Replace " + path
		if path == settings {
			question = "Update " + path + " (keeps your other settings and the secret key)"
		}
		confirmed, err := p.Confirm(question, false)
		if err != nil {
			return err
		}
		if !confirmed {
			return errInstallDeclined
		}
	}
	return nil
}

func writePlannedFiles(files []plannedFile, writeFile func(string, []byte, os.FileMode) error) error {
	for _, file := range files {
		if err := writeFile(file.Path, file.Data, file.Mode); err != nil {
			return err
		}
	}
	return nil
}

// applyProxyFile writes the proxy configuration. A Caddyfile is shared with other
// sites, so it is backed up; the name of the copy is returned.
func applyProxyFile(proxy string, file *plannedFile, sys System) (string, error) {
	if file == nil {
		return "", nil
	}
	if proxy == "caddy" && file.Previous != nil {
		if bytes.Equal(file.Previous, file.Data) {
			return "", nil
		}
		return sys.ReplaceFile(file.Path, file.Previous, file.Data, true)
	}
	return "", sys.WriteFile(file.Path, file.Data, file.Mode)
}

func configureProxy(ctx context.Context, proxy, domain string, unattended bool, p *Prompter, lookPath func(string) (string, error), runner Runner) error {
	if proxy == "none" || proxy == "" {
		return nil
	}
	if runner == nil {
		return errors.New("proxy setup needs a command runner")
	}
	switch proxy {
	case "nginx":
		if output, err := runner.Run(ctx, "nginx", "-t"); err != nil {
			return fmt.Errorf("nginx configuration test failed; fix /etc/nginx/conf.d/supermetry.conf and rerun: %s: %w", strings.TrimSpace(string(output)), err)
		}
		if _, err := runner.Run(ctx, "systemctl", "reload", "nginx"); err != nil {
			return fmt.Errorf("reload nginx: %w", err)
		}
		if _, err := lookPath("certbot"); err != nil {
			fmt.Fprintf(p.out, "To enable HTTPS later, run: sudo certbot --nginx -d %s\n", domain)
			return nil
		}
		if unattended {
			fmt.Fprintf(p.out, "To enable HTTPS, run: sudo certbot --nginx -d %s\n", domain)
			return nil
		}
		confirmed, err := p.Confirm("Configure HTTPS with certbot", false)
		if err != nil || !confirmed {
			return err
		}
		if output, err := runner.Run(ctx, "certbot", "--nginx", "-d", domain); err != nil {
			return fmt.Errorf("certbot failed: %s: %w", strings.TrimSpace(string(output)), err)
		}
		return nil
	case "caddy":
		if output, err := runner.Run(ctx, "caddy", "validate", "--config", "/etc/caddy/Caddyfile"); err != nil {
			return fmt.Errorf("Caddy configuration validation failed; fix /etc/caddy/Caddyfile or restore its backup and rerun: %s: %w", strings.TrimSpace(string(output)), err)
		}
		if _, err := runner.Run(ctx, "systemctl", "reload", "caddy"); err != nil {
			return fmt.Errorf("reload Caddy: %w", err)
		}
		return nil
	default:
		return errors.New("--proxy must be nginx, caddy or none")
	}
}

func withSystemDefaults(sys System) System {
	if sys.Runner == nil {
		sys.Runner = commandRunner{}
	}
	if sys.ReplaceFile == nil {
		sys.ReplaceFile = replaceFile
	}
	if sys.WriteFile == nil {
		sys.WriteFile = writeFile
	}
	if sys.GOOS == "" {
		sys.GOOS = runtime.GOOS
	}
	if sys.LookPath == nil {
		sys.LookPath = exec.LookPath
	}
	if sys.Check == nil {
		sys.Check = CheckPostgres
	}
	if sys.Ready == nil {
		sys.Ready = WaitReady
	}
	if sys.ReadFile == nil {
		sys.ReadFile = os.ReadFile
	}
	if sys.Readlink == nil {
		sys.Readlink = os.Readlink
	}
	if sys.ReadDir == nil {
		sys.ReadDir = os.ReadDir
	}
	if sys.Stat == nil {
		sys.Stat = os.Stat
	}
	if sys.LocalIP == nil {
		sys.LocalIP = detectLocalIP
	}
	if sys.PrepareSource == nil {
		sys.PrepareSource = prepareDockerBuildSource
	}
	return sys
}

func checkPortAvailable(listen string) error {
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	return listener.Close()
}

func checkInstallPort(listen, markerPath string, sys System) error {
	if sys.CheckPort == nil {
		return nil
	}
	if _, err := sys.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := sys.CheckPort(listen); err != nil {
		_, port, _ := net.SplitHostPort(listen)
		return fmt.Errorf("port %s is already in use; choose another value with --listen: %w", port, err)
	}
	return nil
}

func postgresMajor(version int) string { return fmt.Sprintf("%d", version/10000) }

func proxyDomain(baseURL string) string {
	u, _ := url.Parse(baseURL)
	return u.Hostname()
}
