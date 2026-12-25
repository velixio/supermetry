package installer

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

// startAttempt remembers what an upgrade replaced, to name it when the new
// version does not start.
type startAttempt struct {
	version        string
	previous       string // version, or image reference for Docker; empty when unknown
	guessed        bool   // previous is on this machine, but may not have run before
	settingsBackup string
	composeBackup  string
}

// explain names what was replaced. The new version may still be changing the
// database, so whether going back is safe cannot be known here.
func (a startAttempt) explain(out io.Writer, listen, logCommand string) {
	fmt.Fprintf(out, `
Supermetry %s is not ready. It may still be migrating the database, which can take minutes on a large one. Do not stop it before you have checked:
  curl %s/readyz
  %s
The first command answers when the migration is finished; until then the connection is refused.
If the log shows an error instead, fix the cause and run the installer again.
`, a.version, localBaseURL(listen), logCommand)
	if a.settingsBackup != "" {
		fmt.Fprintf(out, "Previous settings: %s\n", a.settingsBackup)
	}
	if a.composeBackup != "" {
		fmt.Fprintf(out, "Previous Compose file: %s\n", a.composeBackup)
	}
	if a.previous != "" {
		if a.guessed {
			fmt.Fprintf(out, "Another version on this machine: %s (the installer cannot tell which version ran before)\n", a.previous)
		} else {
			fmt.Fprintf(out, "Previous version: %s\n", a.previous)
		}
		fmt.Fprintln(out, "An older version must not run on a database that a newer one has changed. To go back, restore a database backup made before this upgrade into a new, empty database. Do not restore it over the upgraded database: older versions can delete its data and then fail. The steps: https://github.com/velixio/supermetry/blob/main/deploy/README.md#go-back-to-the-previous-version")
	}
}

// previousBinary is the version that ran before version. When current already
// points to version, as on a retry, it is a guess: the other one installed last.
func (sys System) previousBinary(version string) (previous string, guessed bool) {
	if current := sys.currentVersion(); current != version {
		return current, false
	}
	entries, err := sys.ReadDir(versionsDir)
	if err != nil {
		return "", true
	}
	newest := time.Time{}
	for _, entry := range entries {
		if entry.Name() == version || !entry.IsDir() {
			continue
		}
		// The binary is written on every installation of its version.
		info, err := sys.Stat(filepath.Join(versionsDir, entry.Name(), "supermetry"))
		if err == nil && (previous == "" || info.ModTime().After(newest)) {
			previous, newest = entry.Name(), info.ModTime()
		}
	}
	return previous, true
}

// previousImage is the image that ran before version. When the Compose file
// already names version, as on a retry, it is a guess: another downloaded one.
// wanted is the image of version.
func previousImage(ctx context.Context, compose []byte, version, wanted string, sys System) (previous string, guessed bool) {
	if installed := composeImage(compose); installed != "" && installed != wanted && installed != dockerImage(version) {
		return installed, false
	}
	repository := strings.TrimSuffix(dockerImage(""), ":")
	output, err := sys.Runner.Run(ctx, "docker", "image", "ls", "--digests", "--format", "{{.Tag}} {{.Digest}}", repository)
	if err != nil {
		return "", true
	}
	var images [][]string
	current := ""
	for _, line := range strings.Split(string(output), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 {
			images = append(images, fields)
			if fields[0] == version {
				current = fields[1]
			}
		}
	}
	for _, image := range images {
		tag, digest := image[0], image[1]
		switch {
		case tag == version || (digest == current && digest != "<none>") || repository+"@"+digest == wanted:
		case tag != "<none>":
			return repository + ":" + tag, true
		case digest != "<none>":
			return repository + "@" + digest, true
		}
	}
	return "", true
}
