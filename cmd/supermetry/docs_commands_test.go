package main

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every installer command in the install docs must be accepted as written. Each
// one runs with --dry-run, which changes nothing.
func TestDocumentedInstallerCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	command := regexp.MustCompile(`(?m)install\.sh \| (?:sudo )?sh -s -- ([^\n` + "`" + `]+)`)
	for _, file := range []string{"../../README.md", "../../deploy/README.md"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := command.FindAllStringSubmatch(string(text), -1)
		if len(found) == 0 {
			t.Errorf("%s has no installer command with flags", file)
		}
		for _, match := range found {
			args := append(strings.Fields(match[1]), "--dry-run")
			var out bytes.Buffer
			if err := installCommand(context.Background(), args, strings.NewReader(""), &out); err != nil {
				t.Errorf("%s: install %s: %v", file, match[1], err)
			} else if !strings.Contains(out.String(), "DRY RUN") {
				t.Errorf("%s: install %s did not print a plan", file, match[1])
			}
		}
	}
}

// The install docs and the sign-in page must show the same setup link commands.
func TestDocumentedSetupLinkCommands(t *testing.T) {
	read := func(file string) string {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	commands := regexp.MustCompile(`command: "([^"]+)"`).FindAllStringSubmatch(read("../../web/src/features/auth/SetupHelp.tsx"), -1)
	if len(commands) != 4 {
		t.Fatalf("found %d commands on the sign-in page, want systemd and Docker Compose on Linux, macOS and Windows", len(commands))
	}
	readme, deploy := read("../../README.md"), read("../../deploy/README.md")
	for _, match := range commands {
		if !strings.Contains(deploy, "\n"+match[1]+"\n") {
			t.Errorf("deploy/README.md does not show: %s", match[1])
		}
		// The README has the Linux form and links to deploy/README.md for the others.
		if strings.HasPrefix(match[1], "sudo docker compose") && !strings.Contains(readme, "\n"+match[1]+"\n") {
			t.Errorf("README.md does not show: %s", match[1])
		}
	}
}
