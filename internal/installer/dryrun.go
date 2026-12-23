package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func printDryRun(ctx context.Context, opts Options, p *Prompter, sys System) error {
	fmt.Fprintln(p.out, "DRY RUN: no files, commands, users, services, proxies, sockets, or database connections will be changed.")
	printRequirements(ctx, p.out, opts, sys)
	if opts.Mode == "docker" {
		return printDockerDryRun(opts, p, sys)
	}

	envPath := settingsPath(opts, sys.GOOS)
	fmt.Fprintln(p.out, "Check: PostgreSQL connection and version (skipped in dry-run)")
	fmt.Fprintf(p.out, "File: %s (mode %04o)\n", envPath, envMode(sys.GOOS))
	fmt.Fprintln(p.out, "  contents: SUPERMETRY_DATABASE_URL=<redacted>, SUPERMETRY_SECRET_KEY=<generated>, SUPERMETRY_BASE_URL, SUPERMETRY_LISTEN, optional trusted proxy, commented SMTP settings")
	printExistingSettings(p, envPath, sys)
	if sys.GOOS == "linux" {
		fmt.Fprintln(p.out, "User: create system user supermetry when absent")
		fmt.Fprintf(p.out, "File: /opt/supermetry/versions/%s/supermetry (installed executable, mode 0755)\n", opts.Version)
		fmt.Fprintln(p.out, "Symlink: /opt/supermetry/current -> installed version (atomic replacement)")
		fmt.Fprintln(p.out, "File: /etc/systemd/system/supermetry.service (bundled systemd unit, mode 0644)")
		fmt.Fprintln(p.out, "File: /etc/supermetry/deployment.json (fixed managed-deployment descriptor, mode 0644)")
		fmt.Fprintln(p.out, "Files: /etc/systemd/system/supermetry-updater.{socket,service} (root-owned updater units, mode 0644)")
		fmt.Fprintln(p.out, "Command: id -u supermetry")
		fmt.Fprintln(p.out, "Command: useradd --system --home /var/lib/supermetry --shell /usr/sbin/nologin supermetry (when absent)")
		fmt.Fprintln(p.out, "Command: chown root:supermetry /etc/supermetry/supermetry.env (new file only; an existing one keeps its owner and mode)")
		fmt.Fprintln(p.out, "Service: systemctl daemon-reload")
		fmt.Fprintln(p.out, "Service: systemctl enable supermetry")
		fmt.Fprintln(p.out, "Service: systemctl restart supermetry (starts it, or moves a running service to the new version)")
		fmt.Fprintf(p.out, "Check: GET %s/readyz (up to 60s)\n", localBaseURL(opts.Listen))
		printProxyDryRun(opts, p)
		fmt.Fprintln(p.out, "Command: systemctl status supermetry --no-pager --lines=0")
	}
	return nil
}

func printDockerDryRun(opts Options, p *Prompter, sys System) error {
	fmt.Fprintf(p.out, "File: %s (mode 0600)\n", filepath.Join(opts.Dir, ".env"))
	fmt.Fprintln(p.out, "  contents: generated application and PostgreSQL secrets, base URL, listen address, optional trusted proxy, commented SMTP settings")
	printExistingSettings(p, settingsPath(opts, sys.GOOS), sys)
	fmt.Fprintf(p.out, "File: %s (mode 0644)\n", filepath.Join(opts.Dir, "docker-compose.yml"))
	if installed, err := sys.ReadFile(filepath.Join(opts.Dir, "docker-compose.yml")); err == nil && composeEdited(installed) {
		if opts.ReplaceCompose {
			fmt.Fprintln(p.out, "  existing file: changes made to it by hand are not carried over; the current file is saved next to it")
		} else {
			fmt.Fprintln(p.out, "  existing file: it was edited by hand, so the installer stops here without changing anything, unless you pass --replace-compose")
		}
	}
	fmt.Fprintf(p.out, "  contents: Supermetry %s image source, postgres:18-alpine, named volumes, health check, port %s\n", opts.Image, opts.Listen)
	if sys.GOOS == "linux" && opts.Image == "download" && filepath.Clean(opts.Dir) == "/opt/supermetry" {
		fmt.Fprintln(p.out, "Updater: install root-owned helper and systemd socket; mount only /run/supermetry-updater and the read-only deployment descriptor; add the numeric socket group")
	}
	if opts.Image == "download" {
		image := dockerImage(opts.Version)
		if sys.SignedImage != nil && managedDocker(opts, sys.GOOS) {
			fmt.Fprintf(p.out, "Download: signed manifest of Supermetry %s\n", opts.Version)
			image = "ghcr.io/velixio/supermetry@DIGEST (the real run reads the digest from the signed manifest)"
		}
		fmt.Fprintf(p.out, "Command: docker pull %s\n", image)
		fmt.Fprintf(p.out, "Command: docker compose --project-directory %s pull\n", opts.Dir)
	} else {
		_, sourceURL, sourceDir := dockerSource(opts)
		fmt.Fprintf(p.out, "Directory: %s (downloaded source archive contents)\n", sourceDir)
		fmt.Fprintf(p.out, "Download: source archive %s and extract it with the built-in cross-platform extractor\n", sourceURL)
		fmt.Fprintf(p.out, "Command: docker compose --project-directory %s build\n", opts.Dir)
	}
	fmt.Fprintf(p.out, "Command: docker compose --project-directory %s up -d\n", opts.Dir)
	fmt.Fprintf(p.out, "Check: GET %s/readyz (up to 60s)\n", localBaseURL(opts.Listen))
	fmt.Fprintf(p.out, "Check: GET %s/api/private/setup/status\n", localBaseURL(opts.Listen))
	printProxyDryRun(opts, p)
	return nil
}

func printExistingSettings(p *Prompter, path string, sys System) {
	if _, err := sys.Stat(path); errors.Is(err, os.ErrNotExist) {
		return
	}
	fmt.Fprintf(p.out, "  existing file: the secret key, comments and settings not given in this run are kept; the previous version is saved as %s.bak-DATE\n", path)
}

func printProxyDryRun(opts Options, p *Prompter) {
	switch opts.Proxy {
	case "nginx":
		fmt.Fprintln(p.out, "Proxy file: /etc/nginx/conf.d/supermetry.conf (generated site config, mode 0644)")
		fmt.Fprintln(p.out, "Command: nginx -t")
		fmt.Fprintln(p.out, "Service: systemctl reload nginx")
		fmt.Fprintf(p.out, "Optional command: certbot --nginx -d %s\n", proxyDomain(opts.BaseURL))
	case "caddy":
		fmt.Fprintln(p.out, "Proxy backup: /etc/caddy/Caddyfile.bak-DATE (when the file changes)")
		fmt.Fprintln(p.out, "Proxy file: /etc/caddy/Caddyfile (append generated site block, mode 0644)")
		fmt.Fprintln(p.out, "Command: caddy validate --config /etc/caddy/Caddyfile")
		fmt.Fprintln(p.out, "Service: systemctl reload caddy")
	default:
		fmt.Fprintf(p.out, "Proxy: none; forward traffic to %s\n", opts.Listen)
	}
}

func envMode(goos string) uint32 {
	if strings.EqualFold(goos, "linux") {
		return 0o640
	}
	return 0o600
}
