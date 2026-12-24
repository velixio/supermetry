package platformhttp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"time"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	"supermetry/internal/reqlog"
	"supermetry/internal/updatecheck"
	"supermetry/internal/updateclient"
	"supermetry/internal/updatehelper"
)

type adminUpdateStatusResponse struct {
	updatecheck.Status
	UpdateSupported bool              `json:"update_supported"`
	DeploymentMode  string            `json:"deployment_mode,omitempty"`
	Job             *admin.UpdateJob  `json:"job,omitempty"`
	History         []admin.UpdateJob `json:"history"`
}

// updateHistoryLimit is how many recent update jobs the status response carries.
const updateHistoryLimit = 10

func (h *handler) adminUpdateStatus(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	h.writeUpdateStatus(w, r, principal, h.deps.UpdateChecker.Check(r.Context()))
}

// adminCheckUpdate forces a fresh release check; it never downloads or applies
// anything.
func (h *handler) adminCheckUpdate(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	if h.refuseManagedUpdate(w) {
		return
	}
	h.writeUpdateStatus(w, r, principal, h.deps.UpdateChecker.Refresh(r.Context()))
}

// refuseManagedUpdate answers 409 on a managed instance, where the operator owns updates.
func (h *handler) refuseManagedUpdate(w http.ResponseWriter) bool {
	if !h.deps.Managed {
		return false
	}
	writeProblem(w, http.StatusConflict, "Update unavailable", "updates are managed by the operator of this instance")
	return true
}

func (h *handler) writeUpdateStatus(w http.ResponseWriter, r *http.Request, principal authz.Principal, checked updatecheck.Status) {
	response := adminUpdateStatusResponse{
		Status:          checked,
		UpdateSupported: !h.deps.Managed && h.deps.UpdateStarter != nil && (h.deps.UpdateMode == updatehelper.DeploymentBinary || h.deps.UpdateMode == updatehelper.DeploymentDocker),
		DeploymentMode:  string(h.deps.UpdateMode),
	}
	if h.deps.Admin != nil {
		job, err := h.currentUpdateJob(r.Context(), principal.UserID)
		if err != nil {
			serviceError(w, err)
			return
		}
		response.Job = job
		history, err := h.deps.Admin.RecentUpdateJobs(r.Context(), updateHistoryLimit)
		if err != nil {
			serviceError(w, err)
			return
		}
		response.History = history
	}
	if response.History == nil {
		response.History = []admin.UpdateJob{}
	}
	writeJSON(w, http.StatusOK, response)
}

// currentUpdateJob returns the latest job after asking the helper how far it is.
// While an update is being started its number can still belong to an old job of the
// helper, so the database alone answers then, and nobody waits.
func (h *handler) currentUpdateJob(ctx context.Context, actorID int64) (*admin.UpdateJob, error) {
	select {
	case h.updateTurn <- struct{}{}:
		defer func() { <-h.updateTurn }()
	default:
		return h.deps.Admin.LatestUpdateJob(ctx)
	}
	job, err := h.deps.Admin.LatestUpdateJob(ctx)
	if err != nil || job == nil || h.deps.UpdateStarter == nil || terminalUpdateStatus(job.Status) {
		return job, err
	}
	status, err := h.deps.UpdateStarter.Status(ctx, strconv.FormatInt(job.ID, 10))
	if err != nil {
		return job, nil
	}
	if err := h.deps.Admin.SyncUpdateJob(ctx, actorID, job.ID, status.State, status.ErrorCode); err != nil {
		return nil, err
	}
	return h.deps.Admin.LatestUpdateJob(ctx)
}

func terminalUpdateStatus(status string) bool {
	return status == string(updatehelper.StateComplete) || status == string(updatehelper.StateFailed) || status == string(updatehelper.StateRecoveryRequired)
}

const (
	// maxUpdateRenumbers is far above the number of updates between a backup and
	// its restore.
	maxUpdateRenumbers = 1000
	// A request waits for its turn and then starts the update. Both together stay
	// below the default write timeout of 60 seconds.
	updateTurnTimeout  = 20 * time.Second
	updateStartTimeout = 30 * time.Second
)

func (h *handler) adminApplyUpdate(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	if h.refuseManagedUpdate(w) {
		return
	}
	if h.deps.UpdateStarter == nil || h.deps.UpdateMode != updatehelper.DeploymentBinary && h.deps.UpdateMode != updatehelper.DeploymentDocker {
		writeProblem(w, http.StatusConflict, "Update unavailable", "this deployment is not managed by the Supermetry updater")
		return
	}
	var request struct {
		TargetVersion  string `json:"target_version"`
		IdempotencyKey string `json:"idempotency_key"`
		Password       string `json:"password"`
		TOTPCode       string `json:"totp_code,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	if err := h.deps.Auth.VerifySensitiveAction(h.clientContext(r), principal.UserID, request.Password, request.TOTPCode); err != nil {
		switch {
		case errors.Is(err, platformauth.ErrRateLimited):
			authRateLimited(w, err)
		case errors.Is(err, platformauth.ErrTOTPRequired):
			writeProblem(w, http.StatusBadRequest, "Verification required", "a TOTP code is required")
		case errors.Is(err, platformauth.ErrInvalid):
			writeProblem(w, http.StatusUnauthorized, "Unauthorized", "password or verification code is invalid")
		default:
			serviceError(w, err)
		}
		return
	}
	h.startUpdate(w, r, principal, request.IdempotencyKey, request.TargetVersion)
}

// startUpdate keeps its turn until the helper has answered. A second request with
// the same key then finds the job known to the helper, instead of starting it too.
// Once it has begun, it goes on when the client leaves: the job could be left with
// the number of an old one and take over its result.
func (h *handler) startUpdate(w http.ResponseWriter, r *http.Request, principal authz.Principal, key, target string) {
	turn, stopWaiting := context.WithTimeout(r.Context(), updateTurnTimeout)
	defer stopWaiting()
	select {
	case h.updateTurn <- struct{}{}:
		defer func() { <-h.updateTurn }()
	case <-turn.Done():
		writeProblem(w, http.StatusServiceUnavailable, "Updater unavailable", "another update is being started")
		return
	}
	if r.Context().Err() != nil {
		return // both were ready
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), updateStartTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	job, created, err := h.deps.Admin.RequestUpdate(r.Context(), principal.UserID, admin.UpdateRequest{
		IdempotencyKey: key,
		FromVersion:    h.deps.Version,
		TargetVersion:  target,
		DeploymentMode: string(h.deps.UpdateMode),
	})
	if err != nil {
		adminError(w, err)
		return
	}
	if !created {
		helperStatus, statusErr := h.deps.UpdateStarter.Status(r.Context(), strconv.FormatInt(job.ID, 10))
		if statusErr != nil {
			reqlog.Failure(w, r, "ask the updater for the status of an update", statusErr, "job_id", job.ID)
			writeProblem(w, http.StatusServiceUnavailable, "Updater unavailable", "the host updater helper could not confirm the request")
			return
		}
		if helperStatus.ErrorCode != "job_not_found" {
			if err := h.deps.Admin.SyncUpdateJob(r.Context(), principal.UserID, job.ID, helperStatus.State, helperStatus.ErrorCode); err != nil {
				serviceError(w, err)
				return
			}
			job.Status = string(helperStatus.State)
			job.ErrorCode = helperStatus.ErrorCode
			writeJSON(w, http.StatusAccepted, job)
			return
		}
	}
	nonce, err := h.deps.UpdateNonce()
	if err != nil {
		_ = h.deps.Admin.FailUndispatchedUpdate(r.Context(), principal.UserID, job.ID, "nonce_generation_failed")
		serviceError(w, err)
		return
	}
	first := job.ID
	for renumbered := 0; ; renumbered++ {
		var answer updatehelper.Response
		answer, err = h.dispatchUpdate(r.Context(), updatehelper.Request{
			Version: updatehelper.ProtocolVersion, JobID: strconv.FormatInt(job.ID, 10),
			TargetVersion: job.TargetVersion, Nonce: nonce,
		})
		if err == nil || answer.ErrorCode != "job_conflict" || renumbered == maxUpdateRenumbers {
			break
		}
		next, renumberErr := h.deps.Admin.RenumberUndispatchedUpdate(r.Context(), principal.UserID, job.ID)
		if renumberErr != nil {
			err = errors.Join(err, renumberErr)
			break
		}
		job.ID = next
	}
	if job.ID != first {
		if auditErr := h.deps.Admin.AuditRenumberedUpdate(r.Context(), principal.UserID, first, job.ID); auditErr != nil {
			reqlog.Failure(w, r, "write the audit entry of a renumbered update", auditErr, "job_id", job.ID)
		}
	}
	if err != nil {
		if errors.Is(err, updateclient.ErrUnavailable) {
			_ = h.deps.Admin.FailUndispatchedUpdate(r.Context(), principal.UserID, job.ID, "helper_unavailable")
		}
		reqlog.Failure(w, r, "start an update", err, "job_id", job.ID)
		writeProblem(w, http.StatusServiceUnavailable, "Updater unavailable", "the host updater helper could not accept the request")
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

// dispatchUpdate asks again when the answer of the helper is lost. The helper
// takes the same number, nonce and version for the same update, and reports a
// conflict if the number belongs to another one.
func (h *handler) dispatchUpdate(ctx context.Context, request updatehelper.Request) (updatehelper.Response, error) {
	answer, err := h.deps.UpdateStarter.Start(ctx, request)
	for range 2 {
		if err == nil || errors.Is(err, updateclient.ErrRejected) || errors.Is(err, updateclient.ErrUnavailable) || ctx.Err() != nil {
			break
		}
		again, againErr := h.deps.UpdateStarter.Start(ctx, request)
		if errors.Is(againErr, updateclient.ErrUnavailable) {
			break // the first call can have started the update all the same
		}
		answer, err = again, againErr
	}
	return answer, err
}

func newUpdateNonce() (string, error) {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(nonce), nil
}
