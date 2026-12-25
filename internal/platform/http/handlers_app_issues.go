package platformhttp

import (
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appissues"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
)

func (h *handler) appIssues() *appissues.Service {
	return appissues.New(h.deps.Store.Pool, h.deps.Now).WithLimit(h.deps.AppReads)
}

func appIssueError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, appissues.ErrNotFound):
		writeProblem(w, http.StatusNotFound, "Not found", "not found")
	case errors.Is(err, appissues.ErrForbidden):
		writeProblem(w, http.StatusForbidden, "Forbidden", err.Error())
	case errors.Is(err, appissues.ErrViewExists):
		writeProblem(w, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, appissues.ErrInvalidAssignee):
		writeProblem(w, http.StatusBadRequest, "Bad request", err.Error())
	case errors.Is(err, appissues.ErrInvalid):
		writeProblem(w, http.StatusBadRequest, "Bad request", strings.TrimPrefix(err.Error(), appissues.ErrInvalid.Error()+": "))
	default:
		appQueryError(w, r, err)
	}
}

// appIssueActor maps a principal to the service's actor; owners and admins may
// change other people's comments.
func appIssueActor(p authz.Principal) appissues.Actor {
	return appissues.Actor{UserID: p.UserID, Admin: p.Role == authz.RoleOwner || p.Role == authz.RoleAdmin}
}

type appIssueChangeResponse struct {
	appissues.IssueState
	Updated []int64 `json:"updated"`
	Skipped []int64 `json:"skipped"`
}

// updateAppIssue changes one issue's workflow state (status, assignee,
// priority, snooze, archive, GitHub link). It also serves the older status-only
// body: {status, resolved_in_release}.
func (h *handler) updateAppIssue(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	var in appissues.Change
	if !decodeJSON(w, r, &in) {
		return
	}
	var res appissues.Result
	err = h.deps.Store.Tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		res, err = h.appIssues().UpdateTx(r.Context(), tx, site.ID, []int64{id}, appIssueActor(principal), in)
		if err != nil {
			return err
		}
		if len(res.Updated) == 0 {
			return appissues.ErrNotFound
		}
		state := res.Issues[0]
		other := []string{}
		for _, f := range res.Fields {
			if f == "status" {
				meta := map[string]any{"site_id": site.ID, "from": state.Previous, "to": state.Status, "resolved_next": state.ResolvedNext}
				if state.ResolvedInRelease != nil {
					meta["resolved_in_release"] = *state.ResolvedInRelease
				}
				if err := audit.Write(r.Context(), tx, principal, "app.issue_status_changed", "app_issue", id, meta); err != nil {
					return err
				}
				continue
			}
			other = append(other, f)
		}
		if len(other) > 0 {
			return audit.Write(r.Context(), tx, principal, "app.issue_updated", "app_issue", id, map[string]any{"site_id": site.ID, "fields": other})
		}
		return nil
	})
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, appIssueChangeResponse{IssueState: res.Issues[0], Updated: res.Updated, Skipped: res.Skipped})
}

type appCommentBody struct {
	Body string `json:"body"`
}

func (h *handler) listAppIssueComments(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	list, err := h.appIssues().Comments(r.Context(), site.ID, id)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"comments": list})
}

func (h *handler) createAppIssueComment(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	var in appCommentBody
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.appIssues().Comment(r.Context(), site.ID, id, appIssueActor(principal), in.Body)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (h *handler) editAppIssueComment(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("comment"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "comment not found")
		return
	}
	var in appCommentBody
	if !decodeJSON(w, r, &in) {
		return
	}
	c, err := h.appIssues().EditComment(r.Context(), site.ID, id, appIssueActor(principal), in.Body)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (h *handler) deleteAppIssueComment(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("comment"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "comment not found")
		return
	}
	if err := h.appIssues().DeleteComment(r.Context(), site.ID, id, appIssueActor(principal)); err != nil {
		appIssueError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) listAppIssueActivity(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 200 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be between 1 and 200")
			return
		}
	}
	var before time.Time
	if v := r.URL.Query().Get("before"); v != "" {
		if before, err = time.Parse(time.RFC3339Nano, v); err != nil {
			writeProblem(w, http.StatusBadRequest, "Bad request", "before must be an RFC 3339 time")
			return
		}
	}
	items, err := h.appIssues().Timeline(r.Context(), site.ID, id, limit, before)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"activity": items})
}

// listAppAssignees lists the organisation members who can be assigned issues
// of the project: those with access to it. Names only, no emails.
func (h *handler) listAppAssignees(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	rows, err := h.deps.Store.Pool.Query(r.Context(), `select u.id, u.name from memberships m join users u on u.id = m.user_id
where m.org_id = $1 and (m.site_ids is null or $2 = any(m.site_ids)) order by lower(u.name), u.id`, site.OrgID, site.ID)
	if err != nil {
		appServiceError(w, r, err)
		return
	}
	defer rows.Close()
	type member struct {
		UserID int64  `json:"user_id"`
		Name   string `json:"name"`
	}
	out := []member{}
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.UserID, &m.Name); err != nil {
			appServiceError(w, r, err)
			return
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		appServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": out})
}

type appMergeBody struct {
	SourceIDs []int64 `json:"source_ids"`
}

// mergeAppIssues folds other issues of the project into the issue in the path.
func (h *handler) mergeAppIssues(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	var in appMergeBody
	if !decodeJSON(w, r, &in) {
		return
	}
	// The writer of events can still lock an issue in between, when it is new or just merged.
	err = h.deps.Store.TxRepeat(r.Context(), func(tx pgx.Tx) error {
		if err := h.appIssues().MergeTx(r.Context(), tx, site.ID, id, in.SourceIDs, appIssueActor(principal)); err != nil {
			return err
		}
		return audit.Write(r.Context(), tx, principal, "app.issues_merged", "app_issue", id, map[string]any{"site_id": site.ID, "sources": in.SourceIDs})
	})
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"merged": in.SourceIDs})
}

func (h *handler) listMergedAppIssues(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	list, err := h.appIssues().Merged(r.Context(), site.ID, id)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"merged": list})
}

type appUnmergeBody struct {
	Hashes []string `json:"hashes"`
}

// unmergeAppIssue splits merged issues back out by fingerprint hash.
func (h *handler) unmergeAppIssue(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	var in appUnmergeBody
	if !decodeJSON(w, r, &in) {
		return
	}
	hashes := make([][]byte, 0, len(in.Hashes))
	for _, s := range in.Hashes {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != 32 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "each hash must be 64 hex characters")
			return
		}
		hashes = append(hashes, b)
	}
	var newID int64
	// The writer of events can still lock an issue in between, when it is new or just merged.
	err = h.deps.Store.TxRepeat(r.Context(), func(tx pgx.Tx) error {
		var err error
		newID, err = h.appIssues().UnmergeTx(r.Context(), tx, site.ID, id, hashes, appIssueActor(principal))
		if err != nil {
			return err
		}
		return audit.Write(r.Context(), tx, principal, "app.issues_unmerged", "app_issue", id, map[string]any{"site_id": site.ID, "hashes": len(hashes)})
	})
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"issue_id": newID})
}

// listAppNotificationPrefs returns the caller's own workflow-notification
// switches for every app project they can read.
func (h *handler) listAppNotificationPrefs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	sites, err := appissues.ListPrefs(r.Context(), h.deps.Store.Pool, principal.UserID)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": sites})
}

// putAppNotificationPrefs saves the caller's own switches for one project. A
// project the caller cannot read (another organisation's) is a 404.
func (h *handler) putAppNotificationPrefs(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("site"), 10, 32)
	if err != nil || id < 1 {
		writeProblem(w, http.StatusNotFound, "Not found", "not found")
		return
	}
	var in struct {
		Assigned  *bool `json:"assigned"`
		Resolved  *bool `json:"resolved"`
		Regressed *bool `json:"regressed"`
		// WeeklyDigest is optional: absent leaves the digest switch as it is.
		WeeklyDigest *bool `json:"weekly_digest"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Assigned == nil || in.Resolved == nil || in.Regressed == nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "assigned, resolved and regressed are required")
		return
	}
	prefs := appissues.Prefs{Assigned: *in.Assigned, Resolved: *in.Resolved, Regressed: *in.Regressed}
	if err := appissues.SetPrefs(r.Context(), h.deps.Store.Pool, principal.UserID, int32(id), prefs); err != nil {
		appIssueError(w, r, err)
		return
	}
	if in.WeeklyDigest != nil {
		if err := appissues.SetWeeklyDigest(r.Context(), h.deps.Store.Pool, principal.UserID, int32(id), *in.WeeklyDigest); err != nil {
			appIssueError(w, r, err)
			return
		}
	}
	saved, err := appissues.GetPrefs(r.Context(), h.deps.Store.Pool, principal.UserID, int32(id))
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *handler) listAppIssueFeedback(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	h.writeAppFeedback(w, r, site.ID, appissues.FeedbackQuery{IssueID: id})
}

func (h *handler) listAppFeedback(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	var q appissues.FeedbackQuery
	switch v := r.URL.Query().Get("linked"); v {
	case "":
	case "true", "false":
		linked := v == "true"
		q.Linked = &linked
	default:
		writeProblem(w, http.StatusBadRequest, "Bad request", "linked must be true or false")
		return
	}
	h.writeAppFeedback(w, r, site.ID, q)
}

// writeAppFeedback reads the page from the request and lists user reports; the
// stored contact hash never leaves the database.
func (h *handler) writeAppFeedback(w http.ResponseWriter, r *http.Request, siteID int32, q appissues.FeedbackQuery) {
	var err error
	if v := r.URL.Query().Get("limit"); v != "" {
		if q.Limit, err = strconv.Atoi(v); err != nil || q.Limit < 1 || q.Limit > 200 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be between 1 and 200")
			return
		}
	}
	if v := r.URL.Query().Get("before"); v != "" {
		if q.Before, err = time.Parse(time.RFC3339Nano, v); err != nil {
			writeProblem(w, http.StatusBadRequest, "Bad request", "before must be an RFC 3339 time")
			return
		}
	}
	if v := r.URL.Query().Get("before_id"); v != "" {
		if q.BeforeID, err = parseInt64(v); err != nil || q.BeforeID < 1 || q.Before.IsZero() {
			writeProblem(w, http.StatusBadRequest, "Bad request", "before_id must be a report ID and needs before")
			return
		}
	}
	items, err := h.appIssues().Feedback(r.Context(), siteID, q)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"feedback": items})
}

func (h *handler) getAppIssueWebhooks(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	cfg, err := h.appIssues().WebhookSettings(r.Context(), site.ID)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// updateAppIssueWebhooks picks the notification channels and event kinds that
// receive issue webhooks.
func (h *handler) updateAppIssueWebhooks(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	var in appissues.WebhookSettings
	if !decodeJSON(w, r, &in) {
		return
	}
	err := h.deps.Store.Tx(r.Context(), func(tx pgx.Tx) error {
		if err := h.appIssues().SetWebhookSettingsTx(r.Context(), tx, site.OrgID, site.ID, in); err != nil {
			return err
		}
		return audit.Write(r.Context(), tx, principal, "app.issue_webhooks_updated", "site", int64(site.ID), map[string]any{"channels": len(in.ChannelIDs), "kinds": in.Kinds})
	})
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	cfg, err := h.appIssues().WebhookSettings(r.Context(), site.ID)
	if err != nil {
		appIssueError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}
