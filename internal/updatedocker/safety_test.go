package updatedocker_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/updatedocker"
	"supermetry/internal/updatehelper"
)

// host is a Docker host with one Supermetry container: a failure in a test ends
// with the version that runs there.
type host struct {
	*fixture
	running   string // image of the running container, empty when stopped
	container string // image of the existing container
	failUp    string // image whose "up" fails
	edit      map[string]func(compose string) string
	now       time.Time
	migrating time.Duration // how long the new version does not answer
	crashes   bool
	noAnswer  bool
	started   time.Time
	saveErr   error
	jobs      string
	ctx       context.Context
	job       updatehelper.Job
}

const (
	oldImage = "ghcr.io/velixio/supermetry@" + oldDigest
	newImage = "ghcr.io/velixio/supermetry@" + newDigest
)

func newHost() *host {
	h := &host{ctx: context.Background(), fixture: baseFixture(), running: oldImage, container: oldImage, now: time.Unix(0, 0), edit: map[string]func(string) string{}}
	h.probe.schema = 41
	h.probe.schemaOf = func() (int64, error) { return h.probe.schema, nil }
	h.probe.readyOf = h.ready
	h.probe.startingOf = func() bool { return h.running != "" && !h.crashes }
	h.runner.on = h.docker
	return h
}

func (h *host) compose() string { return string(h.fs.files[updatedocker.ComposeFilePath]) }

func (h *host) imageOf(path string) string {
	for line := range strings.Lines(string(h.fs.files[path])) {
		if image, ok := strings.CutPrefix(strings.TrimSpace(line), "image: ghcr.io/"); ok {
			return "ghcr.io/" + image
		}
	}
	return ""
}

func (h *host) docker(args []string) error {
	if args[0] != "compose" {
		return nil
	}
	file, command := args[4], args[5]
	defer func() {
		if edit := h.edit[command]; edit != nil {
			delete(h.edit, command)
			h.fs.files[updatedocker.ComposeFilePath] = []byte(edit(h.compose()))
		}
	}()
	switch command {
	case "stop":
		h.running = ""
	case "start":
		h.running = h.container
	case "up":
		image := h.imageOf(file)
		h.container = image
		if image == h.failUp {
			h.running = ""
			return errors.New("port is already allocated")
		}
		h.running, h.started = image, h.now
	}
	return nil
}

func (h *host) ready() (string, error) {
	switch {
	case h.running == oldImage:
		return "v1.1.0", nil
	case h.running == newImage && !h.noAnswer && !h.crashes && h.now.Sub(h.started) >= h.migrating:
		h.probe.schema = 42
		return "v1.2.0", nil
	}
	return "", updatedocker.ErrNoAnswer
}

func (h *host) update(t *testing.T) (err error) {
	t.Helper()
	h.jobs = t.TempDir()
	h.job, err = h.engine(t).Run(h.ctx, updatehelper.Job{ID: "42", TargetVersion: "v1.2.0", State: updatehelper.StateRequested})
	return err
}

func (h *host) recover(t *testing.T) (err error) {
	t.Helper()
	h.job, err = h.engine(t).Recover(h.ctx, "42")
	return err
}

func (h *host) engine(t *testing.T) updatehelper.Engine {
	t.Helper()
	config := h.config()
	config.HealthTimeout, config.PollInterval = 0, time.Second // production values
	config.Now = func() time.Time { return h.now }
	config.Sleep = func(_ context.Context, d time.Duration) error { h.now = h.now.Add(d); return nil }
	backend, err := updatedocker.New(config)
	if err != nil {
		t.Fatal(err)
	}
	store := updatehelper.NewFileStore(h.jobs)
	store.InjectFault = func(updatehelper.PersistPoint) error { return h.saveErr }
	return updatehelper.Engine{Store: store, Backend: backend}
}

func (h *host) want(t *testing.T, err error, state updatehelper.State, code, running string) {
	t.Helper()
	if h.job.State != state || h.job.ErrorCode != code || h.running != running {
		t.Fatalf("state %s, code %q, running %q; want %s, %q, %q (error %v)", h.job.State, h.job.ErrorCode, h.running, state, code, running, err)
	}
}

func (h *host) commands() (names []string) {
	for _, call := range h.runner.calls {
		if call.args[0] == "compose" {
			names = append(names, call.args[5])
		}
	}
	return names
}

func addComment(compose string) string { return compose + "# mine\n" }

func TestEditDuringTheUpdateIsKept(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"backup", "stop"} {
		h := newHost()
		if when == "backup" {
			h.backup.on = func() { h.fs.files[updatedocker.ComposeFilePath] = []byte(addComment(h.compose())) }
		} else {
			h.edit["stop"] = addComment
		}
		before := h.compose()
		err := h.update(t)
		h.want(t, err, updatehelper.StateFailed, "compose_changed", oldImage)
		if h.compose() != addComment(before) {
			t.Fatalf("edit after %s:\n%s", when, h.compose())
		}
		if slices.Contains(h.commands(), "up") {
			t.Fatalf("the edited file was applied: %v", h.commands())
		}
	}
}

func TestRollbackKeepsAnEdit(t *testing.T) {
	t.Parallel()
	h := newHost()
	before := h.compose()
	h.failUp = newImage
	h.edit["up"] = addComment
	err := h.update(t)
	h.want(t, err, updatehelper.StateFailed, "step_failed", oldImage)
	if h.compose() != addComment(before) {
		t.Fatalf("after the rollback:\n%s", h.compose())
	}

	h = newHost()
	h.failUp = newImage
	other := strings.Replace(before, oldImage, "example.test/other", 1)
	h.edit["up"] = func(string) string { return other }
	err = h.update(t)
	h.want(t, err, updatehelper.StateRecoveryRequired, "compose_changed", "")
	if h.compose() != other {
		t.Fatalf("after the rollback:\n%s", h.compose())
	}
}

func TestFailedStartOfTheNewVersionRollsBack(t *testing.T) {
	t.Parallel()
	h := newHost()
	before := h.compose()
	h.failUp = newImage
	err := h.update(t)
	h.want(t, err, updatehelper.StateFailed, "step_failed", oldImage)
	if h.compose() != before {
		t.Fatalf("after the rollback:\n%s", h.compose())
	}
}

func TestHealthWait(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		set     func(*host)
		state   updatehelper.State
		running string
		atLeast time.Duration
		atMost  time.Duration
	}{
		{"long migration", func(h *host) { h.migrating = 20 * time.Minute }, updatehelper.StateComplete, newImage, 20 * time.Minute, 21 * time.Minute},
		{"never answers", func(h *host) { h.noAnswer = true }, updatehelper.StateFailed, oldImage, 30 * time.Minute, 31 * time.Minute},
		{"crashes", func(h *host) { h.crashes = true }, updatehelper.StateFailed, oldImage, 30 * time.Second, time.Minute},
	} {
		h := newHost()
		tt.set(h)
		err := h.update(t)
		code := "step_failed"
		if tt.state == updatehelper.StateComplete {
			code = ""
		}
		t.Log(tt.name)
		h.want(t, err, tt.state, code, tt.running)
		if took := h.now.Sub(time.Unix(0, 0)); took < tt.atLeast || took > tt.atMost {
			t.Fatalf("%s: took %s", tt.name, took)
		}
	}
}

// The new version may finish a migration until it is stopped, so the schema
// counts only after that.
func TestRollbackReadsTheSchemaAfterTheStop(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.crashes = true
	h.probe.schemaOf = func() (int64, error) {
		if h.running == "" && h.container == newImage {
			return 42, nil
		}
		return 41, nil
	}
	err := h.update(t)
	h.want(t, err, updatehelper.StateRecoveryRequired, "step_failed", "")
}

func TestPreflightRefusesBeforeAnyChange(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, code string
		set        func(*host)
	}{
		{"override", "compose_override", func(h *host) {
			h.fs.files[updatedocker.ComposeDir+"/docker-compose.override.yml"] = []byte("services: {}\n")
		}},
		{"other main file", "compose_override", func(h *host) { h.fs.files[updatedocker.ComposeDir+"/compose.yaml"] = []byte("services: {}\n") }},
		{"other files in .env", "compose_override", func(h *host) {
			h.fs.files[updatedocker.ComposeDir+"/.env"] = []byte("A=b\n export COMPOSE_FILE = docker-compose.yml:extra.yml\n")
		}},
		{"tag", "image_not_pinned", func(h *host) {
			h.fs.files[updatedocker.ComposeFilePath] = []byte(strings.Replace(h.compose(), "@"+oldDigest, ":1.1.0", 1))
		}},
		{"database", "database_unavailable", func(h *host) { h.probe.schemaOf = func() (int64, error) { return 0, errors.New("no such service") } }},
	} {
		h := newHost()
		tt.set(h)
		before := h.compose()
		err := h.update(t)
		t.Log(tt.name)
		h.want(t, err, updatehelper.StateFailed, tt.code, oldImage)
		if h.compose() != before || len(h.runner.calls) != 0 {
			t.Fatalf("changed: %v\n%s", h.runner.calls, h.compose())
		}
	}
}

func TestUnusedComposeFileSettingIsAccepted(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.fs.files[updatedocker.ComposeDir+"/.env"] = []byte("# COMPOSE_FILE=extra.yml\nCOMPOSE_FILE=\nMY_COMPOSE_FILE=x\n")
	h.want(t, h.update(t), updatehelper.StateComplete, "", newImage)
}

func TestFullDiskAfterTheStopKeepsTheOldVersion(t *testing.T) {
	t.Parallel()
	full := errors.New("no space left on device")
	for _, tt := range []struct {
		name string
		set  func(*host)
	}{
		{"Compose file", func(h *host) {
			h.fs.onWrite = func(path string, _ []byte) error {
				if path == updatedocker.ComposeFilePath {
					return full
				}
				return nil
			}
		}},
		{"Compose file written, error afterwards", func(h *host) {
			h.fs.onWrite = func(path string, data []byte) error {
				if path == updatedocker.ComposeFilePath {
					h.fs.onWrite = nil
					h.fs.files[path] = data
					return full
				}
				return nil
			}
		}},
		{"job state", func(h *host) {
			h.edit["stop"] = func(compose string) string { h.saveErr = full; return compose }
		}},
	} {
		h := newHost()
		before := h.compose()
		tt.set(h)
		err := h.update(t)
		t.Log(tt.name)
		h.want(t, err, updatehelper.StateFailed, "step_failed", oldImage)
		if h.compose() != before {
			t.Fatalf("Compose file:\n%s", h.compose())
		}
	}
}

// The new version still starts and is checked when only the progress cannot be saved.
func TestFullDiskAfterActivationFinishesTheUpdate(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.fs.onWrite = func(path string, _ []byte) error {
		if path == updatedocker.ComposeFilePath {
			h.saveErr = errors.New("no space left on device")
		}
		return nil
	}
	if err := h.update(t); err == nil {
		t.Fatal("the failed save is not reported")
	}
	h.want(t, nil, updatehelper.StateComplete, "", newImage)
}

// The host shuts down during a Docker command. After it starts again, the helper
// goes on: with the old version before activation, with the new one after it.
func TestInterruptedUpdateGoesOn(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		command string // the last one before the shutdown
		written bool   // the Compose file has the new image, but nothing ran yet
		set     func(*host)
		state   updatehelper.State
		code    string
		running string
	}{
		{"at the stop", "stop", false, nil, updatehelper.StateFailed, "interrupted_before_activation", oldImage},
		{"after the new Compose file", "", true, nil, updatehelper.StateComplete, "", newImage},
		{"at the start", "up", false, nil, updatehelper.StateComplete, "", newImage},
		{"during the rollback", "up", false, func(h *host) {
			h.crashes = true
			h.fs.files[updatedocker.ComposeFilePath] = h.fs.files[updatedocker.SnapshotPath("42")]
		}, updatehelper.StateFailed, "step_failed", oldImage},
		{"new version does not start", "up", false, func(h *host) { h.crashes = true }, updatehelper.StateFailed, "step_failed", oldImage},
		{"new version changed the database", "up", false, func(h *host) {
			h.crashes = true
			h.probe.schemaOf = func() (int64, error) { return 42, nil }
		}, updatehelper.StateRecoveryRequired, "step_failed", ""},
	} {
		h := newHost()
		ctx, shutdown := context.WithCancel(context.Background())
		docker := h.runner.on
		h.runner.on = func(args []string) error {
			err := docker(args)
			if args[0] == "compose" && args[5] == tt.command {
				shutdown()
				return errors.New("signal: killed")
			}
			return err
		}
		if tt.written {
			h.fs.onWrite = func(path string, data []byte) error {
				if path == updatedocker.ComposeFilePath {
					h.runner.on = func([]string) error { return context.Canceled }
					shutdown()
				}
				return nil
			}
		}
		h.ctx = ctx
		err := h.update(t)
		if err == nil || h.job.State.Terminal() {
			t.Fatalf("%s: job after the shutdown = %+v, %v", tt.name, h.job, err)
		}

		h.running, h.runner.on, h.fs.onWrite, h.ctx = "", docker, nil, context.Background()
		if tt.set != nil {
			tt.set(h)
		}
		err = h.recover(t)
		t.Log(tt.name)
		h.want(t, err, tt.state, tt.code, tt.running)
	}
}
