package platformhttp

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"supermetry/internal/appproduct"
	"supermetry/internal/profileerasure"

	"github.com/jackc/pgx/v5"
)

const maxAppUserIDBytes = 512

// eraseAppUser queues the erasure of what an app project stores about one end
// user, one install or both. For a user that is the stored event bodies of their
// events, the feedback about them, their logs and the user hash on their event
// rows; for an install its product events, the bodies and feedback of its error
// events, and its hash on these events and on sessions. A worker does the batched deletion, so the call returns 202 with
// a status URL at once: that of the user's erasure, or of the install's if no user
// is named. The request stores only the keyed hash of the user id
// (never the id), and a repeat call for the same user returns the live request.
// The audit row (counts only, no user id) is written when the worker finishes.
func (h *handler) eraseAppUser(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appSite(w, r)
	if !ok {
		return
	}
	if h.deps.AppErasures == nil {
		unavailable(w, "app user erasure")
		return
	}
	var in struct {
		UserID    *string `json:"user_id"`
		InstallID string  `json:"install_id"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.UserID == nil && strings.TrimSpace(in.InstallID) == "" {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user_id or install_id is required")
		return
	}
	// A blank user_id is an error also with an install_id: the caller meant a user.
	if in.UserID != nil && (strings.TrimSpace(appproduct.WholeUserID(*in.UserID)) == "" || len(*in.UserID) > maxAppUserIDBytes) {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user_id must not be blank and is at most 512 bytes")
		return
	}
	if len(in.InstallID) > maxAppUserIDBytes || (in.InstallID != "" && appproduct.UserID(in.InstallID) == "") {
		writeProblem(w, http.StatusBadRequest, "Bad request", "install_id must not be blank and is at most 512 bytes")
		return
	}
	if in.InstallID != "" && h.deps.ProfileErasures == nil {
		unavailable(w, "app install erasure")
		return
	}
	var request profileerasure.AppRequest
	var install profileerasure.Request
	var installRows int64
	err := h.deps.Store.Tx(r.Context(), func(tx pgx.Tx) error {
		if in.UserID != nil {
			var err error
			request, err = h.deps.AppErasures.CreateOrGetTx(r.Context(), tx, site.ID, *in.UserID, erasureRequester(principal))
			if err != nil {
				return err
			}
			if in.InstallID == "" {
				install, err = profileerasure.OpenInstallErasure(r.Context(), tx, request)
				return err
			}
		}
		secret, err := profileerasure.AppHashSecret(r.Context(), tx, site.ID)
		if err != nil {
			return err
		}
		install, installRows, err = profileerasure.EraseAppInstall(r.Context(), tx, h.deps.ProfileErasures, site.ID, in.InstallID, secret, erasureRequester(principal))
		return err
	})
	if err != nil {
		appServiceError(w, r, err)
		return
	}
	status := "/api/private/sites/" + strconv.FormatInt(int64(site.ID), 10) + "/app/users/erasures/" + strconv.FormatInt(request.ID, 10)
	if in.UserID == nil && install.ID != 0 {
		status = installErasureURL(install)
		request = profileerasure.AppRequest{ID: install.ID, Status: install.Status, Attempts: install.Attempts, LastError: install.ShownError(),
			CreatedAt: install.CreatedAt, CompletedAt: install.CompletedAt}
		if request.Status == profileerasure.StatusSettling { // not a status of this answer
			request.Status = profileerasure.StatusRunning
		}
	}
	w.Header().Set("Location", status)
	body := newAppErasureResponse(request)
	body["status_url"] = status
	if in.InstallID != "" {
		body["install_active_days_deleted"] = installRows
	}
	if install.ID != 0 {
		body["install_status_url"] = installErasureURL(install)
	}
	writeJSON(w, http.StatusAccepted, body)
}

func installErasureURL(install profileerasure.Request) string {
	return "/api/private/erasures/" + strconv.FormatInt(install.ID, 10)
}

func (h *handler) getAppUserErasure(w http.ResponseWriter, r *http.Request) {
	_, site, ok := h.appSite(w, r)
	if !ok {
		return
	}
	if h.deps.AppErasures == nil {
		unavailable(w, "app user erasure")
		return
	}
	id, err := parseInt64(r.PathValue("erasure"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "erasure request not found")
		return
	}
	request, err := h.deps.AppErasures.GetForSite(r.Context(), id, site.ID)
	if errors.Is(err, profileerasure.ErrNotFound) {
		writeProblem(w, http.StatusNotFound, "Not found", "erasure request not found")
		return
	}
	if err != nil {
		appServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newAppErasureResponse(request))
}

func newAppErasureResponse(request profileerasure.AppRequest) map[string]any {
	return map[string]any{
		"id": request.ID, "status": request.Status,
		"bodies_deleted": request.BodiesDeleted, "events_anonymized": request.EventsAnonymized,
		"attempts": request.Attempts, "last_error": request.LastError,
		"created_at": request.CreatedAt, "completed_at": request.CompletedAt,
	}
}
