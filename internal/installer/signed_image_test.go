package installer

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	managedCompose = "/opt/supermetry/docker-compose.yml"
	signedRef      = "ghcr.io/velixio/supermetry@sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	earlierRef     = "ghcr.io/velixio/supermetry@sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func managedValues(version, ref string) ComposeValues {
	return ComposeValues{Version: version, Image: "download", Ref: ref, ListenHost: "127.0.0.1", Port: "8787", Updater: true, UpdaterGID: "987"}
}

func managedInstall(t *testing.T, host *fakeHost, signed func(context.Context, string) (string, error)) error {
	t.Helper()
	opts := upgradeOptions()
	opts.Mode, opts.Dir, opts.Image, opts.Version, opts.DB = "docker", "/opt/supermetry", "download", "0.1.39", DBConfig{}
	sys := host.system(true)
	sys.SignedImage = signed
	sys.ClientMajor = func(context.Context, string) (int, error) { return 18, nil }
	return Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &host.output), sys)
}

func signedFor(t *testing.T) func(context.Context, string) (string, error) {
	return func(_ context.Context, version string) (string, error) {
		if version != "0.1.39" {
			t.Errorf("signed image of %q wanted", version)
		}
		return signedRef, nil
	}
}

// Files that an installer or a dashboard update wrote are not edited by hand.
func TestManagedDockerInstallsTheSignedImage(t *testing.T) {
	for name, installed := range map[string][]byte{
		"new":              nil,
		"0.1.37":           renderCompose(composeTemplateV010, managedValues("0.1.37", "")),
		"0.1.38":           renderCompose(composeTemplateV0138, managedValues("0.1.38", "")),
		"dashboard update": RenderCompose(managedValues("0.1.38", earlierRef)),
		"same version":     RenderCompose(managedValues("0.1.39", signedRef)),
	} {
		t.Run(name, func(t *testing.T) {
			host := newFakeHost()
			if installed != nil {
				host.files[managedCompose] = installed
				host.files["/opt/supermetry/.env"] = []byte(operatorDockerEnv)
			}
			if err := managedInstall(t, host, signedFor(t)); err != nil {
				t.Fatalf("%v\n%s", err, host.output.String())
			}
			if got, want := string(host.files[managedCompose]), string(RenderCompose(managedValues("0.1.39", signedRef))); got != want {
				t.Fatalf("Compose file:\n%s\nwant:\n%s", got, want)
			}
			if !slices.Contains(host.calls, "docker pull "+signedRef) || strings.Contains(strings.Join(host.calls, "\n"), "supermetry:0.1.39") {
				t.Errorf("commands %q", host.calls)
			}
			if _, saved := host.files[managedCompose+".bak-test"]; saved || strings.Contains(host.output.String(), "by hand") {
				t.Errorf("the file counts as edited:\n%s", host.output.String())
			}
		})
	}
}

func TestDockerHelperStartsAfterDocker(t *testing.T) {
	host := newFakeHost()
	if err := managedInstall(t, host, signedFor(t)); err != nil {
		t.Fatal(err)
	}
	if unit := string(host.files["/etc/systemd/system/supermetry-updater.service"]); !strings.Contains(unit, "Wants=docker.service\nAfter=network-online.target docker.service") {
		t.Fatalf("unit:\n%s", unit)
	}
}

func TestUnverifiedImageStopsBeforeAnyChange(t *testing.T) {
	host := newFakeHost()
	compose := RenderCompose(managedValues("0.1.38", ""))
	host.files[managedCompose] = compose
	host.files["/opt/supermetry/.env"] = []byte(operatorDockerEnv)
	err := managedInstall(t, host, func(context.Context, string) (string, error) { return "", errors.New("release signature is invalid") })
	if err == nil || !strings.Contains(err.Error(), "signature is invalid") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("error %v", err)
	}
	if string(host.files[managedCompose]) != string(compose) || string(host.files["/opt/supermetry/.env"]) != operatorDockerEnv || len(host.files) != 2 {
		t.Errorf("files changed: %q", host.files)
	}
	for _, call := range host.calls {
		if strings.HasPrefix(call, "docker pull") || strings.HasPrefix(call, "systemctl") || strings.Contains(call, " up ") {
			t.Errorf("ran %q", call)
		}
	}
}

func TestEditedManagedComposeNamesTheSignedImage(t *testing.T) {
	host := newFakeHost()
	host.files[managedCompose] = append(RenderCompose(managedValues("0.1.38", "")), "# mine\n"...)
	host.files["/opt/supermetry/.env"] = []byte(operatorDockerEnv)
	if err := managedInstall(t, host, signedFor(t)); err == nil || !strings.Contains(err.Error(), "image: "+signedRef+"\n") {
		t.Fatalf("error %v", err)
	}
}

func TestPreviousImageOfASignedInstall(t *testing.T) {
	const list = "docker image ls --digests --format {{.Tag}} {{.Digest}} ghcr.io/velixio/supermetry"
	for _, tt := range []struct {
		installed, want string
		guessed         bool
	}{
		{earlierRef, earlierRef, false},
		{"ghcr.io/velixio/supermetry:0.1.38", "ghcr.io/velixio/supermetry:0.1.38", false},
		{signedRef, earlierRef, true},
		{"ghcr.io/velixio/supermetry:0.1.39", earlierRef, true},
	} {
		host := newFakeHost()
		host.runOut[list] = []byte("<none> " + strings.TrimPrefix(signedRef, "ghcr.io/velixio/supermetry@") + "\n<none> " + strings.TrimPrefix(earlierRef, "ghcr.io/velixio/supermetry@") + "\n")
		got, guessed := previousImage(context.Background(), RenderCompose(managedValues("", tt.installed)), "0.1.39", signedRef, host.system(true))
		if got != tt.want || guessed != tt.guessed {
			t.Errorf("installed %s: previous %q, guessed %t", tt.installed, got, guessed)
		}
	}
}

func TestDryRunSaysWhereTheDigestComesFrom(t *testing.T) {
	host := newFakeHost()
	opts := upgradeOptions()
	opts.Mode, opts.Dir, opts.Image, opts.Version, opts.DB, opts.DryRun = "docker", "/opt/supermetry", "download", "0.1.39", DBConfig{}, true
	sys := host.system(false)
	sys.SignedImage = signedFor(t)
	if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &host.output), sys); err != nil {
		t.Fatal(err)
	}
	if got := host.output.String(); !strings.Contains(got, "supermetry@DIGEST (the real run") || strings.Contains(got, "docker pull "+dockerImage("0.1.39")) {
		t.Fatalf("dry run:\n%s", got)
	}
}

func TestBuildWithoutKeysSaysSo(t *testing.T) {
	host := newFakeHost()
	if err := managedInstall(t, host, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(host.output.String(), "no release keys") || !slices.Contains(host.calls, "docker pull "+dockerImage("0.1.39")) {
		t.Fatalf("%v\n%s", host.calls, host.output.String())
	}
}

// sudo drops the environment, so the plan carries what a download needs.
func TestRootStepGetsOnlyTheDownloadSettings(t *testing.T) {
	want := map[string]string{"https_proxy": "http://proxy.test:3128", "NO_PROXY": "internal.test", "SUPERMETRY_RELEASE_URL": "https://mirror.test/v0.1.39"}
	for _, name := range append([]string{"LD_PRELOAD", "SUPERMETRY_SECRET_KEY"}, downloadSettings...) {
		t.Setenv(name, want[name])
	}
	t.Setenv("PRIVATE_VALUE", "sentinel")
	host := newFakeHost()
	sys := host.system(false)
	runner := &sudoEnvRunner{hostRunner: hostRunner{host: host}}
	sys.Runner = runner
	opts := upgradeOptions()
	if err := Run(context.Background(), opts, NewPrompter(strings.NewReader(""), &host.output), sys); err != nil {
		t.Fatalf("%v\n%s", err, host.output.String())
	}
	if !maps.Equal(runner.got, want) || strings.Contains(runner.plan, "sentinel") {
		t.Fatalf("root step got %v", runner.got)
	}
}

// sudoEnvRunner clears the environment before the root step, as sudo does.
type sudoEnvRunner struct {
	hostRunner
	plan string
	got  map[string]string
}

func (r *sudoEnvRunner) RunAttached(ctx context.Context, in io.Reader, out io.Writer, name string, args ...string) error {
	if name != "sudo" {
		return r.hostRunner.RunAttached(ctx, in, out, name, args...)
	}
	plan, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	r.plan, r.got = string(plan), map[string]string{}
	for _, name := range downloadSettings {
		_ = os.Unsetenv(name)
	}
	err = r.hostRunner.RunAttached(ctx, strings.NewReader(r.plan), out, name, args...)
	for _, name := range downloadSettings {
		if value := os.Getenv(name); value != "" {
			r.got[name] = value
		}
	}
	return err
}
