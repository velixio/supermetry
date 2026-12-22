package installer

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const volumeUsers = `docker ps --filter volume=supermetry_postgres-data --format {{.Names}} {{.Label "com.docker.compose.project"}}`

func TestForeignContainerOnDatabaseVolumeStops(t *testing.T) {
	own := "supermetry-postgres-1 supermetry\n"
	for _, tt := range []struct {
		name, users, late string
		settings, root    bool
		stop              string
	}{
		{"own container", own, own, true, true, ""},
		{"other project", own + "copy-postgres-1 copy\n", "", true, true, "docker stop copy-postgres-1"},
		{"no project", "helper \n", "", true, true, "docker stop helper"},
		{"sudo user", "helper \n", "", true, false, "docker stop helper"},
		{"secrets missing", "helper \n", "", false, true, "docker stop helper"},
		{"started during the download", own, own + "helper \n", true, true, "docker stop helper"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := newFakeHost()
			host.files["/opt/supermetry/docker-compose.yml"] = []byte(dockerCompose("0.1.37"))
			if tt.settings {
				host.files["/opt/supermetry/.env"] = []byte(operatorDockerEnv)
			}
			host.runOut["docker volume ls --filter label=com.docker.compose.project=supermetry --format {{.Name}}"] = []byte("supermetry_postgres-data\n")
			host.runOut[volumeUsers] = []byte(tt.users)
			host.onCall = func(call string) {
				if strings.HasPrefix(call, "docker pull") {
					host.runOut[volumeUsers] = []byte(tt.late)
				}
			}
			before := maps.Clone(host.files)
			opts := upgradeOptions()
			opts.Mode = "docker"
			err := host.install(t, tt.root, "", opts)
			if tt.stop == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.stop) || !strings.Contains(err.Error(), "Nothing was changed") {
				t.Fatalf("error = %v", err)
			}
			if strings.Contains(err.Error(), "volume rm") || strings.Contains(err.Error(), "docker run") {
				t.Errorf("unsafe advice:\n%v", err)
			}
			if !maps.EqualFunc(before, host.files, bytes.Equal) {
				t.Error("files were changed")
			}
		})
	}
	t.Run("root step", func(t *testing.T) {
		// The user may not ask Docker, so only the root step finds it.
		host := newFakeHost()
		host.files["/opt/supermetry/.env"] = []byte(operatorDockerEnv)
		host.userErr = map[string]error{volumeUsers: errors.New("permission denied")}
		host.runOut[volumeUsers] = []byte("helper \n")
		opts := upgradeOptions()
		opts.Mode = "docker"
		if err := host.install(t, false, "", opts); err == nil || !strings.Contains(host.output.String(), "docker stop helper") || len(host.files) != 1 {
			t.Fatalf("error = %v\n%s", err, host.output.String())
		}
	})
}

func TestPasswordResetIsOneSafeCommand(t *testing.T) {
	if command := passwordReset("supermetry_postgres-data", "darwin"); strings.Contains(command, "setsid") {
		t.Errorf("macOS has no setsid: %s", command)
	}
	command := passwordReset("supermetry_postgres-data", "linux")
	for _, unwanted := range []string{"\n", "--detach", "--interactive", "--tty", "--name"} {
		if strings.Contains(command, unwanted) {
			t.Errorf("command contains %q: %s", unwanted, command)
		}
	}
	// The script is one single-quoted word for the operator's shell.
	if strings.Count(command, "'") != 2 || !strings.Contains(command, "--rm") || strings.Index(command, "postmaster.pid") > strings.Index(command, "--single") {
		t.Errorf("command = %s", command)
	}
}

func TestBrokenComposeLinkStops(t *testing.T) {
	for _, replace := range []bool{false, true} {
		for _, during := range []bool{false, true} {
			dir := t.TempDir()
			compose, target := filepath.Join(dir, "docker-compose.yml"), filepath.Join(dir, "gone.yml")
			writeTestFile(t, filepath.Join(dir, ".env"), operatorDockerEnv)
			link := func() {
				if err := os.Symlink(target, compose); err != nil {
					t.Skip(err)
				}
			}
			runner := &fakeRunner{}
			want := "is a link to " + target
			if during {
				want = "was changed while the installer was running"
				runner.onRun = func(call string) {
					if strings.HasPrefix(call, "docker pull") {
						link()
					}
				}
			} else {
				link()
			}
			sys := System{GOOS: "linux", IsRoot: true, LookPath: allCommands, Runner: runner}
			if !during {
				// The running installation holds the port; that must not hide the reason.
				sys.CheckPort = func(string) error { return errors.New("address already in use") }
			}
			opts := upgradeOptions()
			opts.Mode, opts.Dir, opts.ReplaceCompose = "docker", dir, replace
			err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &bytes.Buffer{}), sys)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("replace = %t, during = %t: error = %v", replace, during, err)
			}
			if got, err := os.Readlink(compose); err != nil || got != target {
				t.Errorf("the link was replaced: %q, %v", got, err)
			}
			if got, _ := os.ReadFile(filepath.Join(dir, ".env")); string(got) != operatorDockerEnv {
				t.Error("the settings were changed")
			}
		}
	}
}

// editedCompose stores the database in a volume the installer does not know.
func editedCompose() string {
	return strings.ReplaceAll(dockerCompose("0.1.37"), "postgres-data:", "my-database:")
}

func TestEditedComposeFileStopsBeforeChanges(t *testing.T) {
	const compose = "/opt/supermetry/docker-compose.yml"
	for _, tt := range []struct {
		name            string
		root, yes, hide bool
	}{
		{"root", true, true, false},
		{"root asks", true, false, false},
		{"sudo user", false, true, false},
		{"sudo user asks", false, false, false},
		{"only root can read it", false, true, true},
		{"only root can read it, asks", false, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := newFakeHost()
			host.files["/opt/supermetry/.env"] = []byte(operatorDockerEnv)
			host.files[compose] = []byte(editedCompose())
			host.rootOnly["/opt/supermetry/.env"] = true
			host.rootOnly[compose] = tt.hide
			before := maps.Clone(host.files)
			opts := upgradeOptions()
			opts.Mode, opts.Dir, opts.Listen, opts.Yes = "docker", "/opt/supermetry", "127.0.0.1:8787", tt.yes
			input := ""
			if !tt.yes {
				input = "y\ny\n"
			}
			err := host.install(t, tt.root, input, opts)
			if err == nil {
				t.Fatalf("an edited Compose file was replaced:\n%s", host.output.String())
			}
			got := host.output.String() + err.Error()
			for _, want := range []string{"Nothing was changed", "--replace-compose", "image: ghcr.io/velixio/supermetry:0.1.38", "supermetry_postgres-data", "WARNING"} {
				if !strings.Contains(got, want) {
					t.Errorf("message missing %q:\n%s", want, got)
				}
			}
			if !maps.EqualFunc(before, host.files, bytes.Equal) {
				t.Error("files were changed")
			}
			for _, call := range host.calls {
				if call != "docker compose version" && call != volumeUsers {
					t.Errorf("ran %q", call)
				}
			}

			opts.ReplaceCompose = true
			host.output.Reset()
			if err := host.install(t, tt.root, input, opts); err != nil {
				t.Fatalf("%v\n%s", err, host.output.String())
			}
			if got := string(host.files[compose+".bak-test"]); got != editedCompose() {
				t.Errorf("backup = %q", got)
			}
			if composeEdited(host.files[compose]) || !slices.Contains(host.calls, "docker compose --project-directory /opt/supermetry up -d") {
				t.Errorf("--replace-compose did not install the new file: %v", host.calls)
			}
		})
	}
}

func TestLeftoversSayHowToGoOn(t *testing.T) {
	const (
		volumes = "docker volume ls --filter label=com.docker.compose.project=supermetry --format {{.Name}}"
		remove  = "sudo docker volume rm supermetry_postgres-data supermetry_supermetry-data"
		purpose = "If you uninstalled Supermetry on purpose"
	)
	docker := func(compose bool, containers string) error {
		host := newFakeHost()
		host.runOut[volumes] = []byte("supermetry_postgres-data\nsupermetry_supermetry-data\n")
		host.runOut["docker ps --all --filter label=com.docker.compose.project=supermetry --format {{.Names}}"] = []byte(containers)
		if compose {
			host.files["/opt/supermetry/docker-compose.yml"] = []byte(dockerCompose("0.1.37"))
		}
		opts := upgradeOptions()
		opts.Mode = "docker"
		return host.install(t, true, "", opts)
	}
	contains := func(t *testing.T, err error, want ...string) {
		t.Helper()
		if err == nil {
			t.Fatal("no stop")
		}
		for _, text := range want {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("message missing %q:\n%v", text, err)
			}
		}
	}
	t.Run("volumes", func(t *testing.T) {
		err := docker(false, "")
		contains(t, err, "Nothing was changed", "\n  "+passwordReset("supermetry_postgres-data", "linux")+"\n", "WARNING: this permanently deletes all Supermetry data", remove)
		if strings.Index(err.Error(), "WARNING") > strings.Index(err.Error(), remove) {
			t.Error("the warning comes after the command")
		}
	})
	t.Run("volumes and Compose file", func(t *testing.T) {
		contains(t, docker(true, ""), "sudo rm /opt/supermetry/docker-compose.yml", "WARNING", remove)
	})
	t.Run("container still there", func(t *testing.T) {
		// A second PostgreSQL on the same volume would damage it.
		err := docker(true, "supermetry-postgres-1\n")
		contains(t, err, "sudo docker inspect")
		if strings.Contains(err.Error(), "volume rm") || strings.Contains(err.Error(), "docker run") {
			t.Errorf("unsafe advice while a container exists:\n%v", err)
		}
	})
	t.Run("Docker does not answer", func(t *testing.T) {
		host := newFakeHost()
		host.files["/opt/supermetry/docker-compose.yml"] = []byte(dockerCompose("0.1.37"))
		host.runErr[volumes] = errors.New("exit status 1")
		opts := upgradeOptions()
		opts.Mode = "docker"
		contains(t, host.install(t, true, "", opts), "Nothing was changed", "Start Docker")
	})
	t.Run("binary", func(t *testing.T) {
		host := newFakeHost()
		host.files[serviceFile] = serviceUnit
		host.current = "0.1.37"
		contains(t, host.install(t, true, "", upgradeOptions()), purpose, "sudo rm "+serviceFile+" "+currentLink)
		host.runOut["systemctl show supermetry --property=MainPID --value"] = []byte("4242\n")
		if err := host.install(t, true, "", upgradeOptions()); err == nil || strings.Contains(err.Error(), purpose) {
			t.Errorf("a running service holds the key, but the message says to remove it: %v", err)
		}
	})
}

func TestPreparedSettingsFileIsNotASignOfUse(t *testing.T) {
	const prepared = "# mail\nSUPERMETRY_SMTP_HOST=smtp.example.com\n"
	for _, root := range []bool{true, false} {
		for path, mode := range map[string]string{linuxEnvFile: "binary", "/opt/supermetry/.env": "docker"} {
			host := newFakeHost()
			host.files[path] = []byte(prepared)
			opts := upgradeOptions()
			opts.Mode = mode
			if err := host.install(t, root, "", opts); err != nil {
				t.Fatalf("%s: %v\n%s", mode, err, host.output.String())
			}
			if got := string(host.files[path]); !strings.HasPrefix(got, prepared) || !strings.Contains(got, keySecretKey+"=") {
				t.Errorf("%s settings:\n%s", mode, got)
			}
		}
	}
}

func TestDockerManageCommandsKeepPostgresRunning(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, ".env"), operatorDockerEnv)
	var output bytes.Buffer
	sys := System{
		GOOS: "linux", IsRoot: true, Runner: &fakeRunner{}, LookPath: allCommands,
		Ready:         func(context.Context, string, time.Duration) error { return nil },
		SetupRequired: func(context.Context, string) (bool, error) { return true, nil },
	}
	opts := upgradeOptions()
	opts.Mode, opts.Dir = "docker", dir
	if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &output), sys); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"setup?token=", dir + " up -d\n", dir + " stop\n", dir + " restart supermetry\n"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("output missing %q:\n%s", want, output.String())
		}
	}
	if strings.Contains(output.String(), "sign in with your existing admin account") {
		t.Error("a new installation has no account to sign in with")
	}
}
