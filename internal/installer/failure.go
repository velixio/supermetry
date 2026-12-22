package installer

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// startAttempt remembers what an upgrade replaced, to explain what to do when
// the new version does not start.
type startAttempt struct {
	version        string
	previous       string // version, or image reference for Docker; empty when unknown
	settingsPath   string
	settingsBackup string
	composeBackup  string
	schemaBefore   int // 0 when unknown
	schemaAfter    int
}

// schemaVersion reads the newest applied migration; 0 when it cannot be read.
func schemaVersion(ctx context.Context, settings settingsFile, sys System) int {
	if sys.SchemaVersion == nil {
		return 0
	}
	version, err := sys.SchemaVersion(ctx, settings.value(keyDatabaseURL))
	if err != nil {
		return 0
	}
	return version
}

func dockerSchemaVersion(ctx context.Context, dir string, sys System) int {
	output, err := sys.Runner.Run(ctx, "docker", "compose", "--project-directory", dir, "exec", "-T", "postgres",
		"psql", "-U", "supermetry", "-d", "supermetry", "-Atc", "select max(version) from schema_migrations")
	if err != nil {
		return 0
	}
	version, _ := strconv.Atoi(strings.TrimSpace(string(output)))
	return version
}

func (a startAttempt) explainBinary(out io.Writer) {
	a.explain(out, "sudo systemctl restart supermetry", func() {
		fmt.Fprintf(out, "  sudo ln -sfn %s %s\n", filepath.Join("/opt/supermetry/versions", a.previous), currentLink)
		if a.settingsBackup != "" {
			fmt.Fprintf(out, "  sudo cp %s %s\n", a.settingsBackup, a.settingsPath)
		}
		fmt.Fprintln(out, "  sudo systemctl restart supermetry")
	})
}

func (a startAttempt) explainDocker(out io.Writer, dir string) {
	up := "sudo docker compose --project-directory " + shellQuote(dir) + " up -d"
	a.explain(out, up, func() {
		compose := shellQuote(filepath.Join(dir, "docker-compose.yml"))
		if a.composeBackup != "" {
			fmt.Fprintf(out, "  sudo cp %s %s\n", shellQuote(a.composeBackup), compose)
		} else {
			fmt.Fprintf(out, "  sudo sed -i 's|image: %s|image: %s|' %s\n", dockerImage(a.version), a.previous, compose)
		}
		if a.settingsBackup != "" {
			fmt.Fprintf(out, "  sudo cp %s %s\n", shellQuote(a.settingsBackup), shellQuote(a.settingsPath))
		}
		fmt.Fprintln(out, "  "+up)
	})
}

// explain says what was replaced and whether going back is safe. Migrations only
// go forward, so an older version must not run on a database a newer one changed.
func (a startAttempt) explain(out io.Writer, retry string, goBack func()) {
	fmt.Fprintf(out, "\nSupermetry %s did not start. The reason is usually in the log lines above.\n", a.version)
	if a.settingsBackup != "" {
		fmt.Fprintf(out, "Previous settings: %s\n", a.settingsBackup)
	}
	if a.composeBackup != "" {
		fmt.Fprintf(out, "Previous Compose file: %s\n", a.composeBackup)
	}
	if a.previous == "" || a.previous == a.version || a.previous == dockerImage(a.version) {
		fmt.Fprintf(out, "There is no other installed version to go back to. Fix the cause, then run: %s\n", retry)
		return
	}
	fmt.Fprintf(out, "Previous version: %s\n", a.previous)
	unchanged := a.schemaBefore != 0 && a.schemaBefore == a.schemaAfter
	switch {
	case unchanged:
		fmt.Fprintf(out, "The new version did not change the database, so going back is safe:\n")
		goBack()
		return
	case a.schemaBefore != 0 && a.schemaAfter != 0:
		fmt.Fprintf(out, "Going back is NOT safe as it is: the new version already changed the database (migration %d to %d).\n", a.schemaBefore, a.schemaAfter)
	default:
		fmt.Fprintln(out, "Going back may NOT be safe: the installer could not tell whether the new version changed the database.")
	}
	fmt.Fprintf(out, "Best fix the cause, then run: %s\n", retry)
	fmt.Fprintln(out, "To go back, first restore a database backup made before this upgrade. Then run:")
	goBack()
}
