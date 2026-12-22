package installer

import (
	"bytes"
	"crypto/sha1"
	"fmt"
	"strings"
	"testing"
)

// Every release from v0.1.0 to v0.1.37 shipped this exact template:
// git rev-parse v0.1.0:internal/installer/templates/docker-compose.yml.tmpl
func TestEarlierComposeTemplateIsTheReleasedOne(t *testing.T) {
	blob := fmt.Sprintf("blob %d\x00%s", len(composeTemplateV010), composeTemplateV010)
	if got := fmt.Sprintf("%x", sha1.Sum([]byte(blob))); got != "8e8067ab08cccddf6367a95f2fa328db0649c92d" {
		t.Fatalf("the template of v0.1.0 was changed: git blob %s", got)
	}
}

func TestShippedComposeFilesAreNotEdited(t *testing.T) {
	// Earlier installers wrote the listen address and version exactly as given.
	for _, source := range append([]string{composeTemplate}, earlierComposeTemplates...) {
		for _, image := range []string{"download", "build"} {
			for _, version := range []string{"latest", "0.1.0", "v0.1.37", "0.2.0-rc.1"} {
				for _, host := range []string{"127.0.0.1", "0.0.0.0", "localhost", "192.168.1.5", "[::]", "[::1]"} {
					for _, port := range []string{"8787", "80", "9000"} {
						for _, gid := range []string{"", "987"} {
							values := ComposeValues{Version: version, Image: image, ListenHost: host, Port: port, Updater: gid != "", UpdaterGID: gid}
							compose := renderCompose(source, values)
							if composeEdited(compose) {
								t.Fatalf("a shipped file counts as edited: %+v\n%s", values, compose)
							}
							for _, edit := range [][2]string{
								{"postgres-data:/var/lib/postgresql", "other-data:/var/lib/postgresql"},
								{"    env_file: .env\n", "    env_file: .env\n    mem_limit: 1g\n"},
								{"SUPERMETRY_DATABASE_HOST: postgres", "SUPERMETRY_DATABASE_HOST: db.internal"},
								{"postgres:18-alpine", "postgres:17-alpine"},
							} {
								if edited := bytes.Replace(compose, []byte(edit[0]), []byte(edit[1]), 1); !composeEdited(edited) {
									t.Fatalf("an edit was missed: %q in %+v", edit[1], values)
								}
							}
						}
					}
				}
			}
		}
	}
}

func TestComposeRestartsBothServices(t *testing.T) {
	services, _, _ := strings.Cut(string(RenderCompose(ComposeValues{ListenHost: "127.0.0.1", Port: "8787"})), "\nvolumes:")
	app, postgres, found := strings.Cut(services, "\n  postgres:\n")
	const policy = "\n    restart: unless-stopped\n"
	if !found || !strings.Contains(app, policy) || !strings.Contains(postgres, policy) {
		t.Fatalf("a service does not come back after a restart of Docker:\n%s", services)
	}
}
