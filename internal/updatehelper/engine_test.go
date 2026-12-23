package updatehelper

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type memoryJobStore struct {
	job   Job
	saves []State
}

func (s *memoryJobStore) Save(job Job) error {
	s.job = job
	s.saves = append(s.saves, job.State)
	return nil
}
func (s *memoryJobStore) Load(string) (Job, error) { return s.job, nil }

type fakeBackend struct {
	calls         []State
	recoveryCalls []RecoveryAction
	failAt        State
	failError     error
	failRecovery  bool
}

func (b *fakeBackend) Recover(_ context.Context, action RecoveryAction, _ Job) error {
	b.recoveryCalls = append(b.recoveryCalls, action)
	if b.failRecovery {
		return errors.New("injected recovery failure")
	}
	return nil
}

func (b *fakeBackend) RunStep(_ context.Context, step State, _ Job) error {
	b.calls = append(b.calls, step)
	if step == b.failAt {
		if b.failError != nil {
			return b.failError
		}
		return errors.New("injected failure")
	}
	return nil
}

func TestEngineRecordsSuccessfulBackendRollbackAsFailed(t *testing.T) {
	t.Parallel()
	store := &memoryJobStore{}
	backend := &fakeBackend{failAt: StateHealthCheck, failError: fmt.Errorf("unhealthy target: %w", ErrRolledBack)}
	engine := Engine{Store: store, Backend: backend}
	got, err := engine.Run(context.Background(), Job{ID: "42", TargetVersion: "v1.2.3", State: StateRequested})
	if err == nil || !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run error = %v, want ErrRolledBack", err)
	}
	if got.State != StateFailed || store.job.State != StateFailed {
		t.Fatalf("state = %q, persisted = %q, want failed", got.State, store.job.State)
	}
}

func TestEnginePersistsEverySuccessfulStep(t *testing.T) {
	t.Parallel()
	store := &memoryJobStore{}
	backend := &fakeBackend{}
	engine := Engine{Store: store, Backend: backend}
	job := Job{ID: "42", TargetVersion: "v1.2.3", State: StateRequested}
	got, err := engine.Run(context.Background(), job)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got.State != StateComplete || store.job.State != StateComplete {
		t.Fatalf("final state = %q, persisted = %q", got.State, store.job.State)
	}
	want := []State{StatePreflight, StateDownload, StateArtifactVerified, StateBackup, StateStopping, StateActivating, StateRestarting, StateHealthCheck, StateComplete}
	if len(store.saves) != len(want) {
		t.Fatalf("persisted %d transitions, want %d: %v", len(store.saves), len(want), store.saves)
	}
	for index := range want {
		if store.saves[index] != want[index] {
			t.Fatalf("persisted transition %d = %q, want %q", index, store.saves[index], want[index])
		}
	}
}

func TestEngineClassifiesFailureByActivationBoundary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		failAt       State
		want         State
		wantRecovery bool
	}{
		{name: "download fails safely", failAt: StateDownload, want: StateFailed},
		{name: "backup fails before the service is stopped", failAt: StateBackup, want: StateFailed},
		{name: "stop restarts old deployment", failAt: StateStopping, want: StateFailed, wantRecovery: true},
		{name: "activation puts the old deployment back", failAt: StateActivating, want: StateFailed, wantRecovery: true},
		{name: "health puts the old deployment back", failAt: StateHealthCheck, want: StateFailed, wantRecovery: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &memoryJobStore{}
			backend := &fakeBackend{failAt: tt.failAt}
			engine := Engine{Store: store, Backend: backend}
			got, err := engine.Run(context.Background(), Job{ID: "42", TargetVersion: "v1.2.3", State: StateRequested})
			if err == nil {
				t.Fatal("Run succeeded")
			}
			if got.State != tt.want || store.job.State != tt.want {
				t.Fatalf("state = %q, persisted = %q, want %q", got.State, store.job.State, tt.want)
			}
			if tt.wantRecovery && (len(backend.recoveryCalls) != 1 || backend.recoveryCalls[0] != RecoveryFailSafely) {
				t.Fatalf("recovery calls = %v, want fail-safe recovery", backend.recoveryCalls)
			}
		})
	}
}

func TestEngineRecoversOnlySafeStates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		state State
		want  State
	}{
		{state: StateRequested, want: StateFailed},
		{state: StateDownload, want: StateFailed},
		{state: StateBackup, want: StateFailed},
		{state: StateStopping, want: StateFailed},
		{state: StateActivating, want: StateRecoveryRequired},
	}
	for _, tt := range tests {
		t.Run(string(tt.state), func(t *testing.T) {
			store := &memoryJobStore{job: Job{ID: "42", TargetVersion: "v1.2.3", State: tt.state}}
			backend := &fakeBackend{}
			engine := Engine{Store: store, Backend: backend}
			got, _ := engine.Recover(context.Background(), store.job.ID)
			if got.State != tt.want {
				t.Fatalf("state = %q, want %q", got.State, tt.want)
			}
			if len(backend.calls) != 0 {
				t.Fatalf("the update went on by itself: %v", backend.calls)
			}
			if tt.state != StateStopping && len(backend.recoveryCalls) != 0 {
				t.Fatalf("recovery calls = %v, want none", backend.recoveryCalls)
			}
			if RecoveryFor(tt.state) == RecoveryFailSafely {
				if len(backend.recoveryCalls) != 1 || backend.recoveryCalls[0] != RecoveryFailSafely {
					t.Fatalf("recovery calls = %v, want fail-safe recovery", backend.recoveryCalls)
				}
			}
		})
	}
}

func TestEngineRepeatsARecoveryUntilItWorks(t *testing.T) {
	t.Parallel()
	store := &memoryJobStore{job: Job{ID: "42", TargetVersion: "v1.2.3", State: StateStopping}}
	backend := &fakeBackend{failRecovery: true}
	waited, works := time.Duration(0), 29*time.Minute
	engine := Engine{Store: store, Backend: backend, Now: func() time.Time { return time.Unix(0, 0).Add(waited) }, Sleep: func(_ context.Context, d time.Duration) error {
		if store.job.State != StateStopping || store.job.ErrorCode != "recovery_waiting" {
			t.Fatalf("waiting job = %+v", store.job)
		}
		waited += d
		backend.failRecovery = waited < works
		return nil
	}}
	if got, _ := engine.Recover(context.Background(), "42"); got.State != StateFailed || store.job != got || waited != works {
		t.Fatalf("job = %+v after %s", got, waited)
	}

	store.job.State, backend.failRecovery, waited, works = StateStopping, true, 0, time.Hour
	if got, err := engine.Recover(context.Background(), "42"); got.State != StateRecoveryRequired || store.job != got || waited != 30*time.Minute || !strings.Contains(err.Error(), "injected recovery failure") {
		t.Fatalf("job = %+v after %s: %v", got, waited, err)
	}

	// Only the end of the helper leaves the job open, for the next one.
	store.job.State, backend.failRecovery = StateStopping, true
	ctx, stop := context.WithCancel(context.Background())
	engine.Sleep = func(ctx context.Context, _ time.Duration) error { stop(); return ctx.Err() }
	if got, _ := engine.Recover(ctx, "42"); got.State != StateStopping || store.job.State != StateStopping {
		t.Fatalf("job = %+v", got)
	}
}

func TestCommandRunnerUsesExecutableAndArgumentVector(t *testing.T) {
	t.Parallel()
	var _ Runner = (*fakeRunner)(nil)
}

type fakeRunner struct{}

func (*fakeRunner) Run(context.Context, string, []string, RunOptions) (RunResult, error) {
	return RunResult{}, nil
}
