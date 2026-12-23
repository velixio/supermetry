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
	restarts  int // before the update looks
	noAnswer  bool
	started   time.Time
	invalid   bool // Docker Compose refuses the file
	saveErr   error
	ctx       context.Context
	enter     func(updatehelper.State)
	tick      func()             // after every wait
	failFrom  updatehelper.State // saves fail from this state on
	store     *updatehelper.FileStore
	engine    updatehelper.Engine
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
	h.probe.containerOf = func() updatedocker.Container {
		restarts := 0
		if h.crashes {
			restarts = int(h.now.Sub(h.started) / time.Second)
		}
		return updatedocker.Container{Image: h.container, Running: h.running != "", Restarts: restarts + h.restarts, Started: h.started}
	}
	h.runner.on = h.docker
	h.runner.exit = func(args []string) int {
		if args[0] == "compose" && args[5] == "config" && h.invalid {
			return 14
		}
		return 0
	}
	return h
}

var newerImage = "ghcr.io/velixio/supermetry@sha256:" + strings.Repeat("9", 64)

// install is what a person does by hand: another image line, then "up".
func install(image string, schema int64) func(*host) {
	return func(h *host) {
		h.fs.files[updatedocker.ComposeFilePath] = []byte(strings.Replace(h.compose(), h.imageOf(updatedocker.ComposeFilePath), image, 1))
		h.running, h.container, h.started, h.probe.schema = image, image, h.now, schema
	}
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
	return "", updatehelper.ErrNoAnswer
}

func (h *host) update(t *testing.T) error {
	t.Helper()
	config := h.config()
	config.HealthTimeout, config.PollInterval = 0, time.Second // production values
	config.Now = func() time.Time { return h.now }
	config.Sleep = func(_ context.Context, d time.Duration) error {
		h.now = h.now.Add(d)
		if h.tick != nil {
			h.tick()
		}
		return nil
	}
	backend, err := updatedocker.New(config)
	if err != nil {
		t.Fatal(err)
	}
	h.store = updatehelper.NewFileStore(t.TempDir())
	h.store.InjectFault = func(updatehelper.PersistPoint) error { return h.saveErr }
	h.engine = updatehelper.Engine{Store: h, Backend: backend, Now: func() time.Time { return h.now }, Sleep: config.Sleep}
	h.job = updatehelper.Job{ID: "42", TargetVersion: "v1.2.0", State: updatehelper.StateRequested}
	if err := h.Save(h.job); err != nil {
		t.Fatal(err)
	}
	h.job, err = h.engine.Run(h.ctx, h.job)
	return err
}

func (h *host) Load(id string) (updatehelper.Job, error) { return h.store.Load(id) }

func (h *host) Save(job updatehelper.Job) error {
	if h.failFrom != "" && job.State == h.failFrom {
		h.saveErr = errors.New("no space left on device")
	}
	if h.enter != nil && job.ErrorCode == "" {
		h.enter(job.State)
	}
	return h.store.Save(job)
}

func (h *host) want(t *testing.T, err error, state updatehelper.State, code, running string) {
	t.Helper()
	if h.job.State != state || h.job.ErrorCode != code || h.running != running {
		t.Fatalf("state %s, code %q, running %q; want %s, %q, %q (error %v)", h.job.State, h.job.ErrorCode, h.running, state, code, running, err)
	}
}

func (h *host) commands() (names []string) {
	for _, call := range h.runner.calls {
		if call.args[0] == "compose" && call.args[5] != "config" {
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
	h.fs.files[updatedocker.ComposeDir+"/.env"] = []byte("# COMPOSE_FILE=extra.yml\nCOMPOSE_FILE=\nCOMPOSE_FILE=''\r\nCOMPOSE_FILE=\"docker-compose.yml\"\nMY_COMPOSE_FILE=x\n")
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

// The end of an update could not be saved, and the helper starts again later
// with the state from before. Until then nobody, or somebody, has installed a
// newer version by hand. The restart changes nothing either way.
func TestRestartOfTheHelperWithAnOldState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		failFrom, reported, saved, after updatehelper.State
	}{
		{updatehelper.StatePreflight, updatehelper.StateFailed, updatehelper.StateRequested, updatehelper.StateFailed},
		{updatehelper.StateDownload, updatehelper.StateFailed, updatehelper.StatePreflight, updatehelper.StateFailed},
		{updatehelper.StateArtifactVerified, updatehelper.StateFailed, updatehelper.StateDownload, updatehelper.StateFailed},
		{updatehelper.StateBackup, updatehelper.StateFailed, updatehelper.StateArtifactVerified, updatehelper.StateFailed},
		{updatehelper.StateStopping, updatehelper.StateFailed, updatehelper.StateBackup, updatehelper.StateFailed},
		{updatehelper.StateActivating, updatehelper.StateFailed, updatehelper.StateStopping, updatehelper.StateFailed},
		{updatehelper.StateRestarting, updatehelper.StateComplete, updatehelper.StateActivating, updatehelper.StateComplete},
		{updatehelper.StateHealthCheck, updatehelper.StateComplete, updatehelper.StateRestarting, updatehelper.StateComplete},
		{updatehelper.StateComplete, updatehelper.StateComplete, updatehelper.StateHealthCheck, updatehelper.StateComplete},
	} {
		for _, byHand := range []string{"", "running", "stopped"} {
			h := newHost()
			h.failFrom = tt.failFrom
			_ = h.update(t)
			saved, err := h.Load("42")
			if err != nil || h.job.State != tt.reported || saved.State != tt.saved {
				t.Fatalf("%s: reported %s, saved %s (%v)", tt.failFrom, h.job.State, saved.State, err)
			}
			after := tt.after
			if byHand != "" {
				if after == updatehelper.StateComplete {
					after = updatehelper.StateRecoveryRequired
				}
				h.fs.files[updatedocker.ComposeFilePath] = []byte(strings.Replace(h.compose(), h.imageOf(updatedocker.ComposeFilePath), newerImage, 1))
				h.running, h.container, h.started, h.probe.schema = newerImage, newerImage, h.now, 43
				if byHand == "stopped" {
					h.running = ""
				}
				if tt.saved == updatehelper.StateStopping {
					after = updatehelper.StateRecoveryRequired // it is not the previous version
				}
			}
			compose, running, calls := h.compose(), h.running, len(h.commands())
			h.saveErr, h.failFrom = nil, ""
			h.job, _ = h.engine.Recover(context.Background(), "42")
			if h.job.State != after || h.running != running || h.compose() != compose || after != updatehelper.StateComplete && len(h.commands()) != calls {
				t.Fatalf("saved %s, newer version %q: state %s, running %q, commands %v", tt.saved, byHand, h.job.State, h.running, h.commands()[calls:])
			}
		}
	}
}

func TestInterruptedStop(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		set     func(*host)
		state   updatehelper.State
		running string
	}{
		{"stopped", func(h *host) { h.running = "" }, updatehelper.StateFailed, oldImage},
		{"Docker is still stopping it", func(h *host) {
			h.job.UpdatedAt = h.now
			container := h.probe.containerOf
			h.probe.containerOf = func() updatedocker.Container {
				if h.now.Sub(time.Unix(0, 0)) > 20*time.Second {
					h.probe.containerOf, h.running = container, ""
				}
				return container()
			}
		}, updatehelper.StateFailed, oldImage},
		{"database starts later", func(h *host) {
			h.running = ""
			h.probe.schemaOf = func() (int64, error) {
				if h.now.Sub(time.Unix(0, 0)) < 5*time.Second {
					return 0, errors.New("starting up")
				}
				return 41, nil
			}
		}, updatehelper.StateFailed, oldImage},
		{"database converted meanwhile", func(h *host) {
			h.running = ""
			h.probe.schemaOf = func() (int64, error) { return 43, nil }
		}, updatehelper.StateRecoveryRequired, ""},
	} {
		h := newHost()
		h.failFrom = updatehelper.StateActivating // leaves the state "stopping"
		_ = h.update(t)
		h.saveErr, h.failFrom = nil, ""
		h.now, h.started = time.Unix(0, 0), time.Unix(-1, 0)
		tt.set(h)
		h.job, _ = h.engine.Recover(context.Background(), "42")
		t.Log(tt.name)
		h.want(t, nil, tt.state, "interrupted_before_activation", tt.running)
	}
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
		{"new version ended until the database was there, then converts it", "up", false, func(h *host) { h.restarts, h.migrating = 3, 20*time.Minute }, updatehelper.StateComplete, "", newImage},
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
		h.job, err = h.engine.Recover(h.ctx, "42")
		t.Log(tt.name)
		h.want(t, err, tt.state, tt.code, tt.running)
	}
}

// Whatever the state and the trouble: something runs in the end, or an operator
// is asked, or the recovery is still being tried.
func TestNoUpdateEndsStoppedAndForgotten(t *testing.T) {
	t.Parallel()
	const outage = 5 * time.Minute
	states := []updatehelper.State{
		updatehelper.StateRequested, updatehelper.StatePreflight, updatehelper.StateDownload, updatehelper.StateArtifactVerified, updatehelper.StateBackup,
		updatehelper.StateStopping, updatehelper.StateActivating, updatehelper.StateRestarting, updatehelper.StateHealthCheck,
	}
	troubles := map[string]func(h *host){
		"database away": func(h *host) {
			from, read := h.now, h.probe.schemaOf
			h.probe.schemaOf = func() (int64, error) {
				if h.now.Sub(from) < outage {
					return 0, errors.New("database away")
				}
				return read()
			}
		},
		"Docker away": func(h *host) {
			from, run, container := h.now, h.runner.on, h.probe.containerOf
			away := func() error {
				if h.now.Sub(from) < outage {
					return errors.New("Docker away")
				}
				return nil
			}
			h.runner.on = func(args []string) error { return errors.Join(away(), ignoreWhen(away() != nil, run, args)) }
			h.probe.containerErr = away
			h.probe.containerOf = container
		},
		"other schema": func(h *host) { h.probe.schemaOf = func() (int64, error) { return 43, nil } },
		"other image": func(h *host) {
			h.container = "example.test/other"
			if h.running != "" {
				h.running = h.container
			}
		},
		"none": func(*host) {},
	}
	for index, state := range states {
		for name, trouble := range troubles {
			// The helper dies in this state; the next one meets the trouble.
			h := newHost()
			h.migrating = time.Second
			h.failFrom = append(states, updatehelper.StateComplete)[index+1]
			_ = h.update(t)
			if index >= 5 { // from the stop on, nothing runs when the helper dies
				h.running = ""
			}
			h.saveErr, h.failFrom = nil, ""
			trouble(h)
			begin := h.now
			h.job, _ = h.engine.Recover(context.Background(), "42")
			want := updatehelper.StateFailed
			if index > 5 {
				want = updatehelper.StateComplete // the new version starts
			}
			if index >= 5 && strings.HasPrefix(name, "other") {
				want = updatehelper.StateRecoveryRequired
			}
			if want == updatehelper.StateComplete && h.running != newImage || h.job.State != want || (want == updatehelper.StateFailed && h.running == "") {
				t.Errorf("next helper at %s, %s: job %s %q, running %q", state, name, h.job.State, h.job.ErrorCode, h.running)
			}
			if index >= 5 && strings.HasSuffix(name, "away") && h.now.Sub(begin) < outage {
				t.Errorf("next helper at %s, %s: ended after %s", state, name, h.now.Sub(begin))
			}

			// The same helper meets the trouble in this state, and the step fails.
			if index == 0 {
				continue
			}
			h = newHost()
			if index >= 7 {
				h.crashes = true
			}
			h.enter = func(entered updatehelper.State) {
				if entered == state {
					trouble(h)
					h.fs.onWrite = func(path string, _ []byte) error {
						if path == updatedocker.ComposeFilePath && entered == updatehelper.StateActivating {
							return errors.New("no space left on device")
						}
						return nil
					}
				}
			}
			err := h.update(t)
			if !h.job.State.Terminal() || h.running == "" && h.job.State != updatehelper.StateRecoveryRequired {
				t.Errorf("live at %s, %s: job %s %q, running %q (%v)", state, name, h.job.State, h.job.ErrorCode, h.running, err)
			}
			if index >= 6 && h.job.State == updatehelper.StateFailed && h.running != oldImage {
				t.Errorf("live at %s, %s: failed, but running %q", state, name, h.running)
			}
			// Docker did not answer the stop, so the new version still runs.
			stillRuns := index == 8 && name == "Docker away" && h.running == newImage
			if index >= 6 && strings.HasSuffix(name, "away") && h.job.State != updatehelper.StateFailed && !stillRuns {
				t.Errorf("live at %s, %s: job %s, although it could go back later (%v)", state, name, h.job.State, err)
			}
			if name == "other schema" && index >= 6 && h.job.State != updatehelper.StateRecoveryRequired {
				t.Errorf("live at %s, %s: job %s, running %q", state, name, h.job.State, h.running)
			}
		}
	}
}

func ignoreWhen(skip bool, run func([]string) error, args []string) error {
	if skip {
		return nil
	}
	return run(args)
}

func TestEditDuringTheBackupIsReportedAtOnce(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.backup.on = func() { h.fs.files[updatedocker.ComposeFilePath] = []byte(addComment(h.compose())) }
	h.want(t, h.update(t), updatehelper.StateFailed, "compose_changed", oldImage)
	if took := h.now.Sub(time.Unix(0, 0)); took != 0 || slices.Contains(h.commands(), "stop") {
		t.Fatalf("took %s, commands %v", took, h.commands())
	}
}

// A person repairs the host while the helper waits for the database: after the
// new version failed, or after a restart of the helper at "stopping". The helper
// leaves alone what it finds.
func TestRepairByHandWhileTheHelperWaits(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		repair  func(*host)
		state   updatehelper.State
		running string
	}{
		{"another version, same schema", install(newerImage, 41), updatehelper.StateRecoveryRequired, newerImage},
		{"another version, newer schema", install(newerImage, 43), updatehelper.StateRecoveryRequired, newerImage},
		{"the new version again", install(newImage, 42), updatehelper.StateRecoveryRequired, newImage},
		{"the old version", install(oldImage, 41), updatehelper.StateFailed, oldImage},
		{"another version, stopped", func(h *host) { install(newerImage, 41)(h); h.running = "" }, updatehelper.StateRecoveryRequired, ""},
		{"container removed", func(h *host) { h.container = "" }, updatehelper.StateRecoveryRequired, ""},
		{"Compose file removed", func(h *host) { delete(h.fs.files, updatedocker.ComposeFilePath) }, updatehelper.StateRecoveryRequired, ""},
		{"Compose file invalid", func(h *host) { h.invalid = true }, updatehelper.StateRecoveryRequired, ""},
		{"nothing", func(*host) {}, updatehelper.StateFailed, oldImage},
	} {
		for _, restarted := range []bool{false, true} {
			for _, answers := range []bool{false, true} { // the database, as soon as the repair is done
				h := newHost()
				var stopped time.Time
				repaired, compose, calls := false, "", 0
				wait := func() (int64, error) {
					if h.running != "" || h.container == oldImage && !restarted {
						return h.probe.schema, nil
					}
					if stopped.IsZero() {
						stopped = h.now
					}
					if !repaired && h.now.Sub(stopped) >= time.Minute {
						tt.repair(h)
						repaired, compose, calls = true, h.compose(), len(h.commands())
					}
					if !repaired || !answers && h.now.Sub(stopped) < 5*time.Minute {
						return 0, errors.New("the database does not answer")
					}
					return h.probe.schema, nil
				}
				if restarted {
					h.failFrom = updatehelper.StateActivating
					_ = h.update(t)
					h.saveErr, h.failFrom, h.running = nil, "", ""
					h.probe.schemaOf = wait
					h.job, _ = h.engine.Recover(context.Background(), "42")
				} else {
					h.crashes = true
					h.probe.schemaOf = wait
					_ = h.update(t)
				}
				if !repaired || h.job.State != tt.state || h.running != tt.running {
					t.Errorf("%s (restarted %t, answers %t): repaired %t, job %s, running %q", tt.name, restarted, answers, repaired, h.job.State, h.running)
				}
				if tt.name != "nothing" && (h.compose() != compose || len(h.commands()) != calls) {
					t.Errorf("%s (restarted %t, answers %t): commands %v, Compose file:\n%s", tt.name, restarted, answers, h.commands()[calls:], h.compose())
				}
			}
		}
	}
}

func TestSeveralContainers(t *testing.T) {
	t.Parallel()
	for from, want := range map[updatehelper.State]struct {
		state   updatehelper.State
		running string
	}{
		updatehelper.StatePreflight:   {updatehelper.StateFailed, oldImage},
		updatehelper.StateActivating:  {updatehelper.StateRecoveryRequired, newImage},
		updatehelper.StateHealthCheck: {updatehelper.StateRecoveryRequired, newImage},
	} {
		h := newHost()
		h.noAnswer = true
		h.enter = func(entered updatehelper.State) {
			if entered == from {
				h.probe.containerErr = func() error { return updatedocker.ErrSeveralContainers }
			}
		}
		h.want(t, h.update(t), want.state, "several_containers", want.running)
		if took := h.now.Sub(time.Unix(0, 0)); took > time.Second {
			t.Errorf("from %s: took %s", from, took)
		}
	}

	h := newHost()
	h.failFrom = updatehelper.StateActivating // leaves the state "stopping"
	_ = h.update(t)
	h.saveErr, h.failFrom, h.running = nil, "", ""
	h.probe.containerErr = func() error { return updatedocker.ErrSeveralContainers }
	begin, calls := h.now, len(h.commands())
	h.job, _ = h.engine.Recover(context.Background(), "42")
	if h.job.State != updatehelper.StateRecoveryRequired || h.now != begin || len(h.commands()) != calls {
		t.Errorf("job %s after %s, commands %v", h.job.State, h.now.Sub(begin), h.commands()[calls:])
	}
}

// The server restarts during the activation and the database is away. A person
// repairs the host at any moment of the helper's cycle, and the database answers
// a little later.
func TestRepairByHandAtAnyMomentAfterARestart(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		saved   updatehelper.State
		repair  func(*host)
		state   updatehelper.State
		running string
	}{
		{"another version", updatehelper.StateActivating, install(newerImage, 41), updatehelper.StateRecoveryRequired, newerImage},
		{"another version", updatehelper.StateRestarting, install(newerImage, 41), updatehelper.StateRecoveryRequired, newerImage},
		{"another version", updatehelper.StateHealthCheck, install(newerImage, 41), updatehelper.StateRecoveryRequired, newerImage},
		// The Compose file already names the new version.
		{"old container started", updatehelper.StateRestarting, func(h *host) { h.running = h.container }, updatehelper.StateFailed, oldImage},
	} {
		step := 10
		if tt.saved == updatehelper.StateHealthCheck {
			step = 3
		}
		for second := 0; second <= 60; second += step {
			h := newHost()
			h.failFrom = map[updatehelper.State]updatehelper.State{
				updatehelper.StateActivating: updatehelper.StateRestarting, updatehelper.StateRestarting: updatehelper.StateHealthCheck, updatehelper.StateHealthCheck: updatehelper.StateComplete,
			}[tt.saved]
			_ = h.update(t)
			h.saveErr, h.failFrom, h.running = nil, "", ""
			if tt.name == "old container started" {
				h.container = oldImage
			}
			begin, repaired, compose, calls := h.now, time.Time{}, "", 0
			h.tick = func() {
				if repaired.IsZero() && h.now.Sub(begin) >= time.Duration(second)*time.Second {
					tt.repair(h)
					repaired, compose, calls = h.now, h.compose(), len(h.commands())
				}
			}
			h.tick()
			h.probe.schemaOf = func() (int64, error) {
				if repaired.IsZero() || h.now.Sub(repaired) < 3*time.Second {
					return 0, errors.New("the database does not answer")
				}
				return h.probe.schema, nil
			}
			h.job, _ = h.engine.Recover(context.Background(), "42")
			if h.job.State != tt.state || h.running != tt.running || h.compose() != compose || len(h.commands()) != calls {
				t.Errorf("%s at %s after %d s: job %s, running %q, commands %v", tt.name, tt.saved, second, h.job.State, h.running, h.commands()[calls:])
			}
		}
	}
}

func TestAnotherVersionDuringTheHealthWait(t *testing.T) {
	t.Parallel()
	for _, running := range []bool{true, false} {
		h := newHost()
		h.noAnswer = true
		calls := 0
		h.tick = func() {
			if h.container == newImage && h.now.Sub(h.started) >= 5*time.Minute {
				install(newerImage, 41)(h)
				if !running {
					h.running = ""
				}
				calls = len(h.commands())
			}
		}
		_ = h.update(t)
		if h.job.State != updatehelper.StateRecoveryRequired || (h.running != "") != running || h.container != newerImage || len(h.commands()) != calls {
			t.Errorf("running %t: job %s, running %q, commands %v", running, h.job.State, h.running, h.commands()[calls:])
		}
	}
}

// The previous version is not stopped once more when it already runs.
func TestInterruptedRollbackKeepsThePreviousVersion(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.failFrom = updatehelper.StateHealthCheck // leaves the state "restarting"
	_ = h.update(t)
	h.saveErr, h.failFrom, h.running, h.container, h.probe.schema = nil, "", "", oldImage, 41
	h.fs.files[updatedocker.ComposeFilePath] = h.fs.files[updatedocker.SnapshotPath("42")]
	calls := len(h.commands())
	h.job, _ = h.engine.Recover(context.Background(), "42")
	if got := h.commands()[calls:]; h.job.State != updatehelper.StateFailed || h.running != oldImage || !slices.Equal(got, []string{"up"}) {
		t.Errorf("job %s, running %q, commands %v", h.job.State, h.running, got)
	}
}

// The new version answers, but not as ready, and Docker does not answer at once
// when the rollback asks for the container.
func TestRollbackAsksDockerAgain(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.probe.readyOf = func() (string, error) {
		if h.running == newImage {
			return "", errors.New("status 503")
		}
		return h.ready()
	}
	failures, asked := 3, false
	h.probe.containerErr = func() error {
		asked = h.running == newImage && h.now.After(h.started)
		if asked && failures > 0 {
			return errors.New("Docker does not answer")
		}
		return nil
	}
	h.tick = func() {
		if asked {
			failures--
		}
	}
	_ = h.update(t)
	if h.job.State != updatehelper.StateFailed || h.running != oldImage || failures > 0 {
		t.Errorf("job %s, running %q, %d failures left", h.job.State, h.running, failures)
	}
}

// Someone saves the Compose file after the last look and before the updater
// writes it.
func TestComposeFileChangedDirectlyBeforeTheRollbackWrites(t *testing.T) {
	t.Parallel()
	h := newHost()
	h.failUp = newImage
	containerOf, schemaRead, saved, calls := h.probe.containerOf, false, "", 0
	h.probe.schemaOf = func() (int64, error) {
		schemaRead = h.container == newImage && h.running == ""
		return h.probe.schema, nil
	}
	h.probe.containerOf = func() updatedocker.Container {
		if schemaRead && saved == "" {
			saved, calls = h.compose()+"# mine\n", len(h.commands())
			h.fs.files[updatedocker.ComposeFilePath] = []byte(saved)
		}
		return containerOf()
	}
	_ = h.update(t)
	if h.job.State != updatehelper.StateRecoveryRequired || saved == "" || h.compose() != saved || len(h.commands()) != calls {
		t.Errorf("job %s, saved %t, kept %t, commands %v", h.job.State, saved != "", h.compose() == saved, h.commands()[calls:])
	}
}
