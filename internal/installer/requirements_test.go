package installer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func missingCommands(names ...string) func(string) (string, error) {
	return func(file string) (string, error) {
		for _, name := range names {
			if file == name {
				return "", errors.New("missing")
			}
		}
		return "/usr/bin/" + file, nil
	}
}

func TestRunReportsAllMissingRequirementsBeforeAsking(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts Options
		want []string
	}{
		{"binary", Options{Mode: "binary"}, []string{"systemd is required", "pg_dump is required", "pg_restore is required", "sudo is required"}},
		{"managed docker", Options{Mode: "docker"}, []string{"Docker with the Compose plugin", "systemd is required", "pg_restore is required", "sudo is required"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			sys := System{
				GOOS: "linux", Runner: &fakeRunner{},
				LookPath:  missingCommands("docker", "systemctl", "pg_dump", "pg_restore", "sudo"),
				WriteFile: func(string, []byte, os.FileMode) error { t.Fatal("wrote a file"); return nil },
				Check:     func(context.Context, string) (int, error) { t.Fatal("checked the database"); return 0, nil },
			}
			err := Run(context.Background(), tt.opts, NewPrompter(strings.NewReader(""), &output), sys)
			if err == nil {
				t.Fatal("missing requirements were accepted")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error missing %q: %v", want, err)
				}
			}
			if output.Len() != 0 {
				t.Errorf("asked before checking requirements: %q", output.String())
			}
		})
	}
}
