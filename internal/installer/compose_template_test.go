package installer

import (
	"bytes"
	"crypto/sha1"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The template of v0.1.0 is the one of every release up to v0.1.37:
// git rev-parse v0.1.0:internal/installer/templates/docker-compose.yml.tmpl
func TestEarlierComposeTemplatesAreTheReleasedOnes(t *testing.T) {
	for release, test := range map[string]struct{ template, want string }{
		"v0.1.0":  {composeTemplateV010, "8e8067ab08cccddf6367a95f2fa328db0649c92d"},
		"v0.1.38": {composeTemplateV0138, "131822c55edf7a5a87abb066a8b42dc36777b57c"},
	} {
		blob := fmt.Sprintf("blob %d\x00%s", len(test.template), test.template)
		if got := fmt.Sprintf("%x", sha1.Sum([]byte(blob))); got != test.want {
			t.Errorf("the template of %s was changed: git blob %s", release, got)
		}
	}
}

// The source archive is the repository, so the Dockerfile is where it is here.
func TestComposeBuildsFromTheDockerfileInTheSource(t *testing.T) {
	compose := string(RenderCompose(ComposeValues{Version: "1.2.3", Image: "build", ListenHost: "127.0.0.1", Port: "8787"}))
	match := regexp.MustCompile(`(?m)^    build:\n      context: \./src\n      dockerfile: (\S+)\n      args:\n        VERSION: "1\.2\.3"$`).FindStringSubmatch(compose)
	if match == nil {
		t.Fatalf("no build section:\n%s", compose)
	}
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(match[1])))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerfile), "\nARG VERSION=") {
		t.Errorf("%s does not take the version", match[1])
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
							if image == "build" {
								noted := composeBuild.ReplaceAll(compose, []byte(`        VERSION: "$1" # mine "x"`))
								if !bytes.Equal(noted, compose) && !composeEdited(noted) {
									t.Fatalf("a note on the version line was missed in %+v", values)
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
