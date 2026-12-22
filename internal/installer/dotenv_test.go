package installer

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

func inTempDir(t *testing.T, env string) {
	t.Helper()
	dir := t.TempDir()
	if env != "" {
		if err := os.WriteFile(dir+"/.env", []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
}

func TestAdoptDotEnvUsesAndMasks(t *testing.T) {
	inTempDir(t, "SUPERMETRY_DATABASE_URL=postgres://u:hunter2@db:5432/s\nSUPERMETRY_BASE_URL=https://a.supermetry.com\nSUPERMETRY_LISTEN=0.0.0.0:8787\nSUPERMETRY_SECRET_KEY=topsecret\n")
	var out bytes.Buffer
	got, err := adoptDotEnv(Options{DotEnv: ".env"}, NewPrompter(strings.NewReader("y\n"), &out))
	if err != nil {
		t.Fatal(err)
	}
	if got.DB.URL == "" || got.BaseURL != "https://a.supermetry.com" || got.Listen != "0.0.0.0:8787" {
		t.Fatalf("not adopted: %+v", got)
	}
	for _, secret := range []string{"hunter2", "topsecret"} {
		if strings.Contains(out.String(), secret) {
			t.Fatalf("output leaks %q:\n%s", secret, out.String())
		}
	}
	if !strings.Contains(out.String(), "Found configuration") {
		t.Fatalf("missing notice:\n%s", out.String())
	}
}

func TestAdoptDotEnvDeclinedOrAbsent(t *testing.T) {
	inTempDir(t, "SUPERMETRY_DATABASE_URL=postgres://u:p@db/s\n")
	got, err := adoptDotEnv(Options{DotEnv: ".env"}, NewPrompter(strings.NewReader("n\n"), &bytes.Buffer{}))
	if err != nil || got.DB.URL != "" {
		t.Fatalf("declined must not adopt: %+v %v", got, err)
	}
	inTempDir(t, "")
	var out bytes.Buffer
	got, err = adoptDotEnv(Options{DotEnv: ".env"}, NewPrompter(strings.NewReader(""), &out))
	if err != nil || got.DB.URL != "" || out.Len() != 0 {
		t.Fatalf("absent .env must be silent: %+v %v %q", got, err, out.String())
	}
}

func TestAdoptDotEnvKeepsFlags(t *testing.T) {
	inTempDir(t, "SUPERMETRY_DATABASE_URL=postgres://u:p@db/s\n")
	opts := Options{DotEnv: ".env", DB: DBConfig{URL: "postgres://flag"}}
	got, _ := adoptDotEnv(opts, NewPrompter(strings.NewReader(""), &bytes.Buffer{}))
	if got.DB.URL != "postgres://flag" {
		t.Fatalf("flag overridden: %+v", got)
	}
}

// The answers of an upgrade come from the installed settings, also when only
// root can read them, and never from a file in the current folder.
func TestUpgradeIgnoresDotEnvInCurrentFolder(t *testing.T) {
	for _, tt := range []struct {
		name                string
		installed, rootOnly bool
	}{{"new install", false, false}, {"upgrade", true, false}, {"upgrade, root-only settings", true, true}} {
		t.Run(tt.name, func(t *testing.T) {
			inTempDir(t, "SUPERMETRY_DATABASE_URL=postgres://u:p@elsewhere:5432/other\n")
			host := newFakeHost()
			if tt.installed {
				host.files[linuxEnvFile] = []byte(operatorEnv)
				host.rootOnly[linuxEnvFile] = tt.rootOnly
			}
			var out bytes.Buffer
			// The input ends at the first question; only the offer matters here.
			_ = Run(context.Background(), Options{Mode: "binary", DotEnv: ".env"}, NewPrompter(strings.NewReader(""), &out), host.system(false))
			if offered := strings.Contains(out.String(), "Found configuration"); offered == tt.installed {
				t.Fatalf("offered=%t with installed settings=%t:\n%s", offered, tt.installed, out.String())
			}
		})
	}
}
