package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// bundledPostgresMajor is the PostgreSQL version of the Compose template.
const bundledPostgresMajor = 18

type requirement struct {
	command string
	need    string
}

// requirements lists the commands the chosen installation runs on this host.
func requirements(opts Options, sys System) []requirement {
	var list []requirement
	if opts.Mode == "docker" {
		list = append(list, requirement{"docker", "Docker with the Compose plugin is required for --mode docker"})
	}
	if sys.GOOS != "linux" {
		return list
	}
	managed := managedDocker(opts, sys.GOOS)
	switch {
	case opts.Mode == "binary":
		list = append(list,
			requirement{"systemctl", "systemd is required for a Linux binary install; use --mode docker or install on a systemd host"},
			requirement{"pg_dump", "pg_dump is required for verified pre-update backups; install postgresql-client"},
			requirement{"pg_restore", "pg_restore is required for verified pre-update backups; install postgresql-client"},
		)
	case managed:
		list = append(list,
			requirement{"systemctl", "systemd is required on the host for updates from the dashboard; without it, use another --dir"},
			requirement{"pg_restore", "pg_restore is required on the host for verified pre-update backups; install postgresql-client"},
		)
	}
	if needsSudo(opts, sys) {
		list = append(list, requirement{"sudo", "sudo is required when the installer does not run as root; install it or run the installer as root"})
	}
	return list
}

func needsSudo(opts Options, sys System) bool {
	return sys.GOOS == "linux" && !sys.IsRoot && (opts.Mode == "binary" || managedDocker(opts, sys.GOOS))
}

// checkRequirements reports every missing command at once.
func checkRequirements(ctx context.Context, opts Options, sys System) error {
	var missing []string
	dockerFound := opts.Mode == "docker"
	for _, r := range requirements(opts, sys) {
		if _, err := sys.LookPath(r.command); err != nil {
			missing = append(missing, "  - "+r.need)
			dockerFound = dockerFound && r.command != "docker"
		}
	}
	if dockerFound {
		if output, err := sys.Runner.Run(ctx, "docker", "compose", "version"); err != nil {
			missing = append(missing, "  - the Docker Compose plugin is required for --mode docker (https://docs.docker.com/compose/install/linux/): "+redact(strings.TrimSpace(string(output))))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return errors.New("This machine is missing something Supermetry needs. Nothing was changed.\n" + strings.Join(missing, "\n") + "\nThen run the installer again")
}

func printRequirements(ctx context.Context, out io.Writer, opts Options, sys System) {
	for _, r := range requirements(opts, sys) {
		if _, err := sys.LookPath(r.command); err != nil {
			fmt.Fprintf(out, "Requirement: %s: MISSING. %s\n", r.command, r.need)
			continue
		}
		detail := "found"
		if strings.HasPrefix(r.command, "pg_") {
			detail += ", must be the PostgreSQL server's major version or newer"
			if sys.ClientMajor != nil {
				if major, err := sys.ClientMajor(ctx, r.command); err == nil {
					detail = fmt.Sprintf("found version %d, must be the PostgreSQL server's major version or newer", major)
				}
			}
		}
		fmt.Fprintf(out, "Requirement: %s: %s\n", r.command, detail)
	}
}

// warnOldClients explains why backups would fail when the PostgreSQL client
// tools are older than the server.
func warnOldClients(ctx context.Context, out io.Writer, opts Options, server int, sys System) {
	if sys.ClientMajor == nil {
		return
	}
	var old []string
	for _, r := range requirements(opts, sys) {
		if !strings.HasPrefix(r.command, "pg_") {
			continue
		}
		if major, err := sys.ClientMajor(ctx, r.command); err != nil {
			fmt.Fprintf(out, "Warning: could not read the version of %s: %v\n", r.command, err)
		} else if major < server {
			old = append(old, fmt.Sprintf("%s %d", r.command, major))
		}
	}
	if len(old) == 0 {
		return
	}
	fmt.Fprintf(out, `Warning: older than the PostgreSQL %[2]d server: %[1]s. Backups, and updates from the dashboard, would fail.
Install postgresql-client-%[2]d from the PostgreSQL apt repository (https://www.postgresql.org/download/linux/). On Debian or Ubuntu:
  sudo apt install -y postgresql-common ca-certificates
  sudo /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh -y
  sudo apt install -y postgresql-client-%[2]d
`, strings.Join(old, ", "), server)
}

var clientVersion = regexp.MustCompile(`\(PostgreSQL\) (\d+)`)

func clientMajor(ctx context.Context, tool string) (int, error) {
	output, err := commandRunner{}.Run(ctx, tool, "--version")
	if err != nil {
		return 0, err
	}
	match := clientVersion.FindSubmatch(output)
	if match == nil {
		return 0, errors.New("unexpected --version output")
	}
	return strconv.Atoi(string(match[1]))
}
