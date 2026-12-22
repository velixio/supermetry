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
				LookPath:    missingCommands("docker", "systemctl", "pg_dump", "pg_restore", "sudo"),
				ReplaceFile: noReplace,
				WriteFile:   func(string, []byte, os.FileMode) error { t.Fatal("wrote a file"); return nil },
				Check:       func(context.Context, string) (int, error) { t.Fatal("checked the database"); return 0, nil },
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

func TestRunWarnsWhenClientIsOlderThanServer(t *testing.T) {
	for _, tt := range []struct {
		name   string
		client int
		warn   bool
	}{{"older", 16, true}, {"same", 18, false}, {"newer", 19, false}} {
		t.Run(tt.name, func(t *testing.T) {
			host := newFakeHost()
			sys := host.system(true)
			sys.ClientMajor = func(context.Context, string) (int, error) { return tt.client, nil }
			if err := Run(context.Background(), upgradeOptions(), NewPrompter(strings.NewReader(""), &host.output), sys); err != nil {
				t.Fatal(err)
			}
			got := host.output.String()
			if strings.Contains(got, "older than the PostgreSQL 18 server: pg_dump 16, pg_restore 16") != tt.warn ||
				strings.Contains(got, "apt.postgresql.org.sh") != tt.warn || strings.Contains(got, "postgresql-client-18") != tt.warn {
				t.Fatalf("warning = %t expected, output:\n%s", tt.warn, got)
			}
		})
	}
}

func TestDryRunListsRequirements(t *testing.T) {
	var output bytes.Buffer
	sys := System{
		GOOS: "linux", IsRoot: true, Runner: &fakeRunner{}, LookPath: missingCommands("pg_dump"),
		ClientMajor: func(context.Context, string) (int, error) { return 16, nil },
	}
	opts := upgradeOptions()
	opts.Yes, opts.DryRun = false, true
	if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &output), sys); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"systemctl: found", "pg_dump: MISSING", "pg_restore: found version 16", "systemctl restart supermetry"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("dry run missing %q:\n%s", want, output.String())
		}
	}
}
