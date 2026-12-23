package updatehelper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	// ErrNothingStopped means that a step from the stop on failed before it did
	// anything: the previous deployment still runs.
	ErrNothingStopped = errors.New("the previous deployment was not stopped")
	// ErrNotActivated means that activation failed without a change, so that the
	// stopped previous deployment can go on.
	ErrNotActivated = errors.New("the new version was not activated")
	// ErrRollBackLater means that a rollback has begun, but Docker or the
	// database did not answer.
	ErrRollBackLater = errors.New("the rollback could not go on")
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

// codeWaiting is the code of an open job whose recovery is tried again.
const codeWaiting = "recovery_waiting"

const recoveryInterval = 30 * time.Second

// Backend implements one fixed deployment mode. Recover checks before it starts
// anything, and must leave alone what someone else installed meanwhile. Its result
// has one of three meanings:
//   - nil or ErrRolledBack: checked and safe, the previous deployment runs.
//   - ErrRecoveryRequired: not safe, or not clear.
//   - any other error: it cannot be checked or done now. Recover is called again.
type Backend interface {
	RunStep(ctx context.Context, step State, job Job) error
	Recover(ctx context.Context, action RecoveryAction, job Job) error
}

// ActivationResumer is a backend that can repeat every step from activation on.
type ActivationResumer interface {
	// CheckResume returns nil if the job may go on, ErrRolledBack if the previous
	// deployment already runs again, ErrRecoveryRequired if an operator has to
	// look, and another error if it cannot be checked now. It changes nothing.
	CheckResume(ctx context.Context, job Job) error
}

type Engine struct {
	Store   JobStore
	Backend Backend
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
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
	rank := stateRanks[step]
	outcome := stepErr
	switch {
	case errors.Is(stepErr, ErrNothingStopped) || rank < stateRanks[StateStopping]:
		outcome = nil
	case errors.Is(stepErr, ErrRecoveryRequired) || errors.Is(stepErr, ErrRolledBack):
	case errors.Is(stepErr, ErrNotActivated) || rank < stateRanks[StateActivating]:
		outcome = e.settle(ctx, &job, func() error { return e.Backend.Recover(ctx, RecoveryFailSafely, job) })
	case errors.Is(stepErr, ErrRollBackLater):
		outcome = e.settle(ctx, &job, func() error { return e.Backend.Recover(ctx, RecoveryRollBack, job) })
	default:
		outcome = ErrRecoveryRequired
	}
	if !settled(outcome) {
		return job, errors.Join(fmt.Errorf("run %s: %w", step, stepErr), outcome)
	}
	job.State = endOf(outcome)
	if outcome != nil && !errors.Is(stepErr, outcome) {
		stepErr = errors.Join(stepErr, outcome)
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

func settled(outcome error) bool {
	return outcome == nil || errors.Is(outcome, ErrRolledBack) || errors.Is(outcome, ErrRecoveryRequired)
}

func endOf(outcome error) State {
	if errors.Is(outcome, ErrRecoveryRequired) {
		return StateRecoveryRequired
	}
	return StateFailed
}

// settle repeats a recovery until its outcome is clear, however long Docker or
// the database does not answer: the deployment may be stopped, and nobody else
// starts it again. It returns another error only when the helper ends; the next
// helper goes on from the saved state.
func (e Engine) settle(ctx context.Context, job *Job, recoverOnce func() error) error {
	reason, saved := "", false
	for {
		err := recoverOnce()
		if settled(err) || ctx.Err() != nil {
			return err
		}
		if err.Error() != reason {
			reason = err.Error()
			slog.Warn("the recovery of an update waits for Docker or the database, and is tried again every 30 seconds", "job", job.ID, "error", err)
		}
		job.ErrorCode = codeWaiting
		if !saved {
			saved = e.Store.Save(*job) == nil
		}
		if err := e.sleep(ctx, recoveryInterval); err != nil {
			return err
		}
	}
}

func (e Engine) sleep(ctx context.Context, duration time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, duration)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(duration):
		return nil
	}
}

func (e Engine) Recover(ctx context.Context, jobID string) (Job, error) {
	if e.Store == nil {
		return Job{}, errors.New("update engine is not configured")
	}
	job, err := e.Store.Load(jobID)
	if err != nil {
		return Job{}, err
	}
	var cause error
	switch RecoveryFor(job.State) {
	case RecoveryEnd:
		if err := job.Advance(StateFailed); err != nil {
			return job, err
		}
		job.ErrorCode = "interrupted"
	case RecoveryFailSafely:
		if e.Backend == nil {
			return job, errors.New("update backend is not configured")
		}
		outcome := e.settle(ctx, &job, func() error { return e.Backend.Recover(ctx, RecoveryFailSafely, job) })
		if !settled(outcome) {
			return job, fmt.Errorf("recover old deployment: %w", outcome)
		}
		cause = outcome
		job.State = endOf(outcome)
		job.ErrorCode = "interrupted_before_activation"
	case RecoveryRequireOperator:
		if resumer, ok := e.Backend.(ActivationResumer); ok {
			cause = e.settle(ctx, &job, func() error { return resumer.CheckResume(ctx, job) })
			if cause == nil {
				job.ErrorCode = ""
				// The saved state was about to start or had not finished.
				if job.State == StateHealthCheck {
					// The host may have started without the new version.
					if err := e.Backend.RunStep(ctx, StateRestarting, job); err != nil {
						return e.failStep(ctx, job, job.State, err)
					}
				}
				if err := e.Backend.RunStep(ctx, job.State, job); err != nil {
					return e.failStep(ctx, job, job.State, err)
				}
				return e.runFollowingSteps(ctx, job, stateRanks[job.State]+1)
			}
			if !settled(cause) {
				return job, cause
			}
		} else {
			cause = ErrRecoveryRequired
		}
		job.State = endOf(cause)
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
	return job, errors.Join(errors.New(job.ErrorCode), cause)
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
