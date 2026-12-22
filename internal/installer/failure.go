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
		fmt.Fprintf(out, "Previous version: %s\n", a.previous)
		fmt.Fprintln(out, "Before going back to it, restore a database backup made before this upgrade: an older version must not run on a database that a newer one has changed.")
	}
}

// previousBinary is the version that ran before version. When current already
// points to version, as on a retry, it is the other one installed last.
func (sys System) previousBinary(version string) string {
	if current := sys.currentVersion(); current != version {
		return current
	}
	entries, err := sys.ReadDir(versionsDir)
	if err != nil {
		return ""
	}
	previous, newest := "", time.Time{}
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
	return previous
}

// previousImage is the image that ran before version. When the Compose file
// already names version, as on a retry, it is the newest other downloaded one.
func previousImage(ctx context.Context, compose []byte, version string, sys System) string {
	wanted := dockerImage(version)
	if installed := composeImage(compose); installed != "" && installed != wanted {
		return installed
	}
	repository := strings.TrimSuffix(dockerImage(""), ":")
	output, err := sys.Runner.Run(ctx, "docker", "image", "ls", "--digests", "--format", "{{.Tag}} {{.Digest}}", repository)
	if err != nil {
		return ""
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
		case tag == version || (digest == current && digest != "<none>"):
		case tag != "<none>":
			return repository + ":" + tag
		case digest != "<none>":
			return repository + "@" + digest
		}
	}
	return ""
}
