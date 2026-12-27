package platformhttp

import (
	"net/http"

	"supermetry/internal/platform/authz"
)

// getDetailRemoval says what the removal of old visit details of a project waits for. Whoever
// sees the settings of the project may see it, but only instance admins who uses the server.
func (h *handler) getDetailRemoval(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionStatsRead, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
	if !ok {
		return
	}
	if h.deps.DetailRemoval == nil {
		unavailable(w, "detail removal")
		return
	}
	status, err := h.deps.DetailRemoval.DetailRemovalStatus(r.Context(), site.ID)
	if err != nil {
		serviceError(w, err)
		return
	}
	// An admin who has opened the session of another user is that user here.
	instanceAdmin := false
	if h.deps.Admin != nil && principal.UserID != 0 && principal.ImpersonatedBy == 0 {
		if instanceAdmin, err = h.deps.Admin.IsInstanceAdmin(r.Context(), principal.UserID); err != nil {
			serviceError(w, err)
			return
		}
	}
	if !instanceAdmin {
		status.Server = nil
	}
	if status.RecordingDeletionsPending != nil {
		allowed, err := h.canViewReplayStorage(r.Context(), principal)
		if err != nil {
			serviceError(w, err)
			return
		}
		if !allowed || principal.ImpersonatedBy != 0 {
			status.RecordingDeletionsPending = nil
		}
	}
	writeJSON(w, http.StatusOK, status)
}
