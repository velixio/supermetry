package installer

import (
	"errors"
	"strings"
)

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
func checkRequirements(opts Options, sys System) error {
	var missing []string
	for _, r := range requirements(opts, sys) {
		if _, err := sys.LookPath(r.command); err != nil {
			missing = append(missing, "  - "+r.need)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return errors.New("This machine is missing something Supermetry needs. Nothing was changed.\n" + strings.Join(missing, "\n") + "\nThen run the installer again")
}
