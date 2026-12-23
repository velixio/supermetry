package updatehelper

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrRolledBack means the backend restored and health-checked the previous
	// deployment after a failed activation. The job is terminally failed, but
	// does not require operator recovery.
	ErrRolledBack = errors.New("update rolled back to the previous deployment")
	// ErrRecoveryRequired means the backend cannot safely roll back, usually
	// because the database schema may have advanced.
	ErrRecoveryRequired = errors.New("update requires operator recovery")
)

type codedError struct {
	code string
	error
}

func (e codedError) Unwrap() error { return e.error }

// WithCode gives a step error the code that the job keeps, instead of "step_failed".
func WithCode(code string, err error) error { return codedError{code, err} }

type RunOptions struct {
	Dir string
	Env []string
}

type RunResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// Runner deliberately separates the executable from its argument vector. A
// backend must never pass either through a shell.
type Runner interface {
	Run(ctx context.Context, executable string, args []string, options RunOptions) (RunResult, error)
}

// Backend implements one fixed deployment mode. Each call must be idempotent
// for states that RecoveryFor classifies as resumable.
type Backend interface {
	RunStep(ctx context.Context, step State, job Job) error
	Recover(ctx context.Context, action RecoveryAction, job Job) error
}

// ActivationResumer is a backend that can repeat every step from activation on,
// and decides itself whether the previous deployment may start again.
type ActivationResumer interface {
	ResumesActivation() bool
}

type Engine struct {
	Store   JobStore
	Backend Backend
	Now     func() time.Time
}

func (e Engine) Run(ctx context.Context, job Job) (Job, error) {
	if e.Store == nil || e.Backend == nil {
		return job, errors.New("update engine is not configured")
	}
	if err := job.Validate(); err != nil {
		return job, fmt.Errorf("validate job: %w", err)
	}
	startRank, ordered := stateRanks[job.State]
	if !ordered || job.State.Terminal() {
		return job, fmt.Errorf("cannot run job in state %q", job.State)
	}
	return e.runFollowingSteps(ctx, job, startRank+1)
}

func (e Engine) runFollowingSteps(ctx context.Context, job Job, startIndex int) (Job, error) {
	for index := startIndex; index < len(orderedStates); index++ {
		next, previous := orderedStates[index], job
		if err := job.Advance(next); err != nil {
			return job, err
		}
		e.stamp(&job)
		saveErr := e.Store.Save(job)
		if saveErr != nil {
			saveErr = fmt.Errorf("persist %s: %w", next, saveErr)
			if index <= stateRanks[StateActivating] {
				// Nothing is changed yet, so the old deployment can go on.
				return e.failStep(ctx, previous, previous.State, saveErr)
			}
			// The deployment is changed. Ending here would leave it stopped or
			// unchecked; the saved state still asks for an operator.
		}
		if next == StateComplete {
			return job, saveErr
		}
		if err := e.Backend.RunStep(ctx, next, job); err != nil {
			return e.failStep(ctx, job, next, err)
		}
	}
	return job, nil
}

func (e Engine) failStep(ctx context.Context, job Job, step State, stepErr error) (Job, error) {
	if ctx.Err() != nil {
		// The helper is stopping, as at a shutdown. Its next start goes on from
		// the saved state.
		return job, fmt.Errorf("interrupted at %s: %w", step, stepErr)
	}
	failedState := StateFailed
	if errors.Is(stepErr, ErrRecoveryRequired) {
		failedState = StateRecoveryRequired
	} else if errors.Is(stepErr, ErrRolledBack) {
		// This is the one permitted post-activation transition to failed: the
		// backend has already restored and health-checked the old deployment.
		job.State = StateFailed
		failedState = StateFailed
	} else if stateRanks[step] >= stateRanks[StateActivating] {
		failedState = StateRecoveryRequired
	} else if stateRanks[step] >= stateRanks[StateStopping] {
		if recoveryErr := e.Backend.Recover(ctx, RecoveryFailSafely, job); recoveryErr != nil {
			return job, errors.Join(fmt.Errorf("run %s: %w", step, stepErr), fmt.Errorf("recover old deployment: %w", recoveryErr))
		}
	}
	if job.State != failedState {
		if transitionErr := job.Advance(failedState); transitionErr != nil {
			return job, errors.Join(stepErr, transitionErr)
		}
	}
	job.ErrorCode = "step_failed"
	if coded := (codedError{}); errors.As(stepErr, &coded) {
		job.ErrorCode = coded.code
	}
	e.stamp(&job)
	if persistErr := e.Store.Save(job); persistErr != nil {
		return job, errors.Join(fmt.Errorf("run %s: %w", step, stepErr), fmt.Errorf("persist failure: %w", persistErr))
	}
	return job, fmt.Errorf("run %s: %w", step, stepErr)
}

func (e Engine) Recover(ctx context.Context, jobID string) (Job, error) {
	if e.Store == nil {
		return Job{}, errors.New("update engine is not configured")
	}
	job, err := e.Store.Load(jobID)
	if err != nil {
		return Job{}, err
	}
	action := RecoveryFor(job.State)
	if resumer, ok := e.Backend.(ActivationResumer); ok && action == RecoveryRequireOperator && resumer.ResumesActivation() {
		action = RecoveryResume
	}
	switch action {
	case RecoveryResume:
		if e.Backend == nil {
			return job, errors.New("update backend is not configured")
		}
		if job.State == StateRequested {
			return e.Run(ctx, job)
		}
		// A persisted non-terminal state records that its operation was about
		// to start. Resumable operations are idempotent and must be rerun;
		// advancing first would silently skip interrupted work.
		if err := e.Backend.RunStep(ctx, job.State, job); err != nil {
			return e.failStep(ctx, job, job.State, err)
		}
		return e.runFollowingSteps(ctx, job, stateRanks[job.State]+1)
	case RecoveryFailSafely:
		if e.Backend == nil {
			return job, errors.New("update backend is not configured")
		}
		if err := e.Backend.Recover(ctx, RecoveryFailSafely, job); err != nil {
			return job, fmt.Errorf("recover old deployment: %w", err)
		}
		if err := job.Advance(StateFailed); err != nil {
			return job, err
		}
		job.ErrorCode = "interrupted_before_activation"
	case RecoveryRequireOperator:
		if err := job.Advance(StateRecoveryRequired); err != nil {
			return job, err
		}
		job.ErrorCode = "interrupted_during_activation"
	case RecoveryNone:
		return job, nil
	default:
		return job, fmt.Errorf("unknown recovery action for state %q", job.State)
	}
	e.stamp(&job)
	if err := e.Store.Save(job); err != nil {
		return job, err
	}
	return job, errors.New(job.ErrorCode)
}

func (e Engine) stamp(job *Job) {
	now := time.Now().UTC()
	if e.Now != nil {
		now = e.Now().UTC()
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
}
