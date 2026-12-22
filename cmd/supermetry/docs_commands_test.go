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
