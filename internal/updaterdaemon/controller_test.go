package updaterdaemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"supermetry/internal/updatehelper"
)

func TestControllerStartIsDurableIdempotentAndRejectsNonceReplay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	backend := &blockingBackend{entered: make(chan struct{}), release: make(chan struct{})}
	controller := NewController(Config{
		JobsDir: dir,
		BackendFactory: func(context.Context, updatehelper.Job) (updatehelper.Backend, error) {
			return backend, nil
		},
	})
	nonce := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	request := updatehelper.Request{Version: 1, Operation: updatehelper.OperationStart, JobID: "42", TargetVersion: "v1.2.3", Nonce: nonce}

	first := controller.Handle(context.Background(), request)
	if first.ErrorCode != "" || first.State != updatehelper.StateRequested {
		t.Fatalf("first response = %+v", first)
	}
	select {
	case <-backend.entered:
	case <-time.After(time.Second):
		t.Fatal("update did not start")
	}
	second := controller.Handle(context.Background(), request)
	if second.ErrorCode != "" || second.JobID != "42" {
		t.Fatalf("idempotent response = %+v", second)
	}

	replayed := request
	replayed.JobID = "43"
	replayed.TargetVersion = "v1.2.4"
	if got := controller.Handle(context.Background(), replayed); got.ErrorCode != "nonce_reused" {
		t.Fatalf("replayed nonce error = %q", got.ErrorCode)
	}
	close(backend.release)
	controller.Wait()
}

func TestControllerEnforcesOneActiveJobAndReturnsStatus(t *testing.T) {
	t.Parallel()
	backend := &blockingBackend{entered: make(chan struct{}), release: make(chan struct{})}
	controller := NewController(Config{
		JobsDir: t.TempDir(),
		BackendFactory: func(context.Context, updatehelper.Job) (updatehelper.Backend, error) {
			return backend, nil
		},
	})
	first := startRequest("10", "v1.2.3", 1)
	controller.Handle(context.Background(), first)
	select {
	case <-backend.entered:
	case <-time.After(time.Second):
		t.Fatal("update did not start")
	}
	if got := controller.Handle(context.Background(), startRequest("11", "v1.2.4", 2)); got.ErrorCode != "active_update" {
		t.Fatalf("second start = %+v", got)
	}
	status := controller.Handle(context.Background(), updatehelper.Request{Version: 1, Operation: updatehelper.OperationStatus, JobID: "10"})
	if status.JobID != "10" || status.ErrorCode != "" {
		t.Fatalf("status = %+v", status)
	}
	missing := controller.Handle(context.Background(), updatehelper.Request{Version: 1, Operation: updatehelper.OperationStatus, JobID: "999"})
	if missing.ErrorCode != "job_not_found" {
		t.Fatalf("missing status = %+v", missing)
	}
	close(backend.release)
	controller.Wait()
}

func TestControllerRecoversPersistedJobAfterRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := updatehelper.NewFileStore(dir)
	job := updatehelper.Job{ID: "7", TargetVersion: "v2.0.0", State: updatehelper.StateRequested}
	if err := store.Save(job); err != nil {
		t.Fatal(err)
	}
	backend := &recordingBackend{}
	controller := NewController(Config{
		JobsDir: dir,
		BackendFactory: func(context.Context, updatehelper.Job) (updatehelper.Backend, error) {
			return backend, nil
		},
	})
	if err := controller.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	controller.Wait()
	got, err := store.Load("7")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != updatehelper.StateComplete {
		t.Fatalf("state = %q", got.State)
	}
}

func TestControllerRequiresOperatorWhenBackendCannotRecoverStoppedJob(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	store := updatehelper.NewFileStore(dir)
	job := updatehelper.Job{ID: "9", TargetVersion: "v2.0.0", State: updatehelper.StateStopping}
	if err := store.Save(job); err != nil {
		t.Fatal(err)
	}
	controller := NewController(Config{
		JobsDir: dir,
		BackendFactory: func(context.Context, updatehelper.Job) (updatehelper.Backend, error) {
			return nil, errors.New("manifest unavailable")
		},
	})
	if err := controller.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	controller.Wait()
	got, err := store.Load("9")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != updatehelper.StateRecoveryRequired || got.ErrorCode != "backend_initialization_failed" {
		t.Fatalf("job = %+v", got)
	}
}

// Not parallel: it replaces the default logger.
func TestControllerLogsWhyAnUpdateFailed(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)

	for name, test := range map[string]struct {
		factory BackendFactory
		recover bool
	}{
		"prepare": {factory: func(context.Context, updatehelper.Job) (updatehelper.Backend, error) {
			return nil, errors.New("reason: prepare")
		}},
		"run":     {factory: failingFactory("reason: run")},
		"recover": {factory: failingFactory("reason: recover"), recover: true},
	} {
		log.Reset()
		dir := t.TempDir()
		controller := NewController(Config{JobsDir: dir, BackendFactory: test.factory})
		if test.recover {
			job := updatehelper.Job{ID: "42", TargetVersion: "v1.2.3", State: updatehelper.StateRequested}
			if err := updatehelper.NewFileStore(dir).Save(job); err != nil {
				t.Fatal(err)
			}
			if err := controller.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else {
			controller.Handle(t.Context(), startRequest("42", "v1.2.3", 1))
		}
		controller.Wait()
		if got := log.String(); !strings.Contains(got, "reason: "+name) || !strings.Contains(got, "job=42") {
			t.Errorf("%s: log = %q", name, got)
		}
	}
}

func failingFactory(reason string) BackendFactory {
	return func(context.Context, updatehelper.Job) (updatehelper.Backend, error) {
		return failingBackend{errors.New(reason)}, nil
	}
}

type failingBackend struct{ err error }

func (b failingBackend) RunStep(context.Context, updatehelper.State, updatehelper.Job) error {
	return b.err
}

func (b failingBackend) Recover(context.Context, updatehelper.RecoveryAction, updatehelper.Job) error {
	return b.err
}

func startRequest(jobID, target string, fill byte) updatehelper.Request {
	return updatehelper.Request{
		Version: 1, Operation: updatehelper.OperationStart, JobID: jobID, TargetVersion: target,
		Nonce: base64.RawURLEncoding.EncodeToString(bytesOf(fill, 32)),
	}
}

func bytesOf(value byte, count int) []byte {
	result := make([]byte, count)
	for index := range result {
		result[index] = value
	}
	return result
}

type blockingBackend struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingBackend) RunStep(ctx context.Context, step updatehelper.State, _ updatehelper.Job) error {
	if step != updatehelper.StatePreflight {
		return nil
	}
	select {
	case <-b.entered:
	default:
		close(b.entered)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}

func (*blockingBackend) Recover(context.Context, updatehelper.RecoveryAction, updatehelper.Job) error {
	return nil
}

type recordingBackend struct{}

func (*recordingBackend) RunStep(context.Context, updatehelper.State, updatehelper.Job) error {
	return nil
}
func (*recordingBackend) Recover(context.Context, updatehelper.RecoveryAction, updatehelper.Job) error {
	return errors.New("unexpected recovery")
}

func TestControllerReportsAnEndItCouldNotSave(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	full := true
	controller := NewController(Config{JobsDir: dir, BackendFactory: failingFactory("no space left on device")})
	controller.store.InjectFault = func(updatehelper.PersistPoint) error {
		if full {
			return errors.New("no space left on device")
		}
		return nil
	}
	job := updatehelper.Job{ID: "42", TargetVersion: "v1.2.3", State: updatehelper.StateRequested}
	if err := updatehelper.NewFileStore(dir).Save(job); err != nil {
		t.Fatal(err)
	}
	if err := controller.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	controller.Wait()
	status := updatehelper.Request{Version: updatehelper.ProtocolVersion, Operation: updatehelper.OperationStatus, JobID: "42"}
	if got := controller.Handle(t.Context(), status); got.State != updatehelper.StateFailed || got.ErrorCode != "step_failed" {
		t.Fatalf("status = %+v", got)
	}
	if got := controller.Handle(t.Context(), startRequest("43", "v1.2.4", 2)); got.ErrorCode != "state_unavailable" {
		t.Fatalf("start on a full disk = %+v", got)
	}
	full = false
	if got := controller.Handle(t.Context(), startRequest("43", "v1.2.4", 2)); got.ErrorCode != "" {
		t.Fatalf("start with space again = %+v", got)
	}
	controller.Wait()
	if saved, err := updatehelper.NewFileStore(dir).Load("42"); err != nil || saved.State != updatehelper.StateFailed {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
}
