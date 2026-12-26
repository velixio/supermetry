package platformhttp

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authn"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/reports"
	"supermetry/internal/platform/shares"
	"supermetry/internal/reqlog"
)

func (h *handler) listInvitations(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.orgManager(w, r, authz.ActionMembersManage)
	if !ok {
		return
	}
	if h.deps.Store == nil {
		unavailable(w, "invitation")
		return
	}
	rows, err := h.deps.Store.Pool.Query(r.Context(), `select id,email,role,site_ids,capabilities,billing_admin,invited_by,expires_at,accepted_at,revoked_at from invitations where org_id=$1 order by id`, principal.OrgID)
	if err != nil {
		serviceError(w, err)
		return
	}
	defer rows.Close()
	type invitation struct {
		ID           int64      `json:"id"`
		Email        string     `json:"email"`
		Role         authz.Role `json:"role"`
		SiteIDs      []int32    `json:"site_ids"`
		Capabilities []string   `json:"capabilities"`
		BillingAdmin bool       `json:"billing_admin"`
		InvitedBy    int64      `json:"invited_by"`
		ExpiresAt    time.Time  `json:"expires_at"`
		AcceptedAt   *time.Time `json:"accepted_at,omitempty"`
		RevokedAt    *time.Time `json:"revoked_at,omitempty"`
	}
	items := make([]invitation, 0)
	for rows.Next() {
		var item invitation
		if err := rows.Scan(&item.ID, &item.Email, &item.Role, &item.SiteIDs, &item.Capabilities, &item.BillingAdmin, &item.InvitedBy, &item.ExpiresAt, &item.AcceptedAt, &item.RevokedAt); err != nil {
			serviceError(w, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
}

// previewInvitation tells the holder of an invitation link which organization
// it is for, without consuming the token.
func (h *handler) previewInvitation(w http.ResponseWriter, r *http.Request) {
	if h.deps.Invites == nil {
		unavailable(w, "invitation")
		return
	}
	preview, err := h.deps.Invites.Preview(r.Context(), r.PathValue("token"))
	if err != nil {
		if errors.Is(err, invites.ErrInvalid) {
			writeProblem(w, http.StatusNotFound, "Not found", "the invitation is invalid or expired")
			return
		}
		serviceError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, preview)
}

// leaveOrganization removes the signed-in user's own membership.
func (h *handler) leaveOrganization(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	if _, ok := orgIDFromPath(w, r, principal); !ok {
		return
	}
	if h.deps.Orgs == nil {
		unavailable(w, "organization")
		return
	}
	if err := h.deps.Orgs.Leave(r.Context(), principal); err != nil {
		if errors.Is(err, orgs.ErrLastOwner) {
			writeProblem(w, http.StatusConflict, "Conflict", "the last owner cannot leave; make another member an owner or delete the organization")
			return
		}
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) acceptInvitation(w http.ResponseWriter, r *http.Request) {
	// It authenticates directly rather than through handler.principal, so it
	// applies the impersonation guard itself, before anything else.
	if h.deps.Authenticator != nil {
		principal, ok, err := h.deps.Authenticator.Authenticate(r)
		if err != nil {
			checkFailed(w)
			return
		}
		if ok && principal.ImpersonatedBy != 0 {
			impersonationForbidden(w)
			return
		}
	}
	if h.deps.Invites == nil {
		unavailable(w, "invitation")
		return
	}
	var request struct {
		Name     string `json:"name,omitempty"`
		Password string `json:"password,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	userID := int64(0)
	if h.deps.Authenticator != nil {
		principal, ok, err := h.deps.Authenticator.Authenticate(r)
		if err != nil {
			checkFailed(w)
			return
		}
		if ok && principal.UserID != 0 {
			userID = principal.UserID
		}
	}
	userID, err := h.deps.Invites.Accept(r.Context(), r.PathValue("token"), userID, request.Name, request.Password)
	if err != nil {
		if writePasswordPolicyProblem(w, err) || writePasswordBusyProblem(w, err) {
			return
		}
		if errors.Is(err, invites.ErrRateLimited) {
			rateLimited(w)
			return
		}
		if errors.Is(err, invites.ErrProviderOnly) {
			writeProblemCode(w, http.StatusForbidden, "Forbidden", "accept the invitation through the sign-in provider", passwordSignInOffCode)
			return
		}
		writeProblem(w, http.StatusBadRequest, "Bad request", "the invitation is invalid or expired")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"user_id": userID})
}

func (h *handler) openShare(w http.ResponseWriter, r *http.Request) {
	if h.deps.Shares == nil {
		unavailable(w, "share")
		return
	}
	var request struct {
		Password string `json:"password,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	ctx := shares.WithClientKey(r.Context(), h.clientRateKey(r))
	cookieValue, err := h.deps.Shares.Open(ctx, r.PathValue("slug"), request.Password)
	if err != nil {
		if errors.Is(err, shares.ErrRateLimited) {
			w.Header().Set("Retry-After", "60")
			writeProblem(w, http.StatusTooManyRequests, "Rate limit exceeded", "retry after the indicated delay")
			return
		}
		if writePasswordBusyProblem(w, err) {
			return
		}
		if errors.Is(err, shares.ErrInvalid) || errors.Is(err, shares.ErrPasswordRequired) {
			writeProblem(w, http.StatusUnauthorized, "Unauthorized", "invalid shared dashboard or password")
			return
		}
		shareCheckFailed(w, err)
		return
	}
	if cookieValue != "" {
		h.setCookie(w, r, authn.ShareCookieName, cookieValue, 12*time.Hour)
	}
	w.WriteHeader(http.StatusNoContent)
}

// shareCheckFailed logs why a shared link could not be checked and answers 503.
func shareCheckFailed(w http.ResponseWriter, err error) {
	reqlog.Failure(w, requestOf(w), "private API request failed", err)
	checkFailed(w)
}

func (h *handler) createInvitation(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.orgManager(w, r, authz.ActionMembersManage)
	if !ok {
		return
	}
	var request struct {
		Email        string     `json:"email"`
		Role         authz.Role `json:"role"`
		SiteIDs      []int32    `json:"site_ids"`
		Capabilities []string   `json:"capabilities"`
		BillingAdmin bool       `json:"billing_admin"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if h.deps.Invites == nil {
		unavailable(w, "invitation")
		return
	}
	created, err := h.deps.Invites.CreateInvitation(r.Context(), principal, request.Email, request.Role, request.SiteIDs, invites.Access{Capabilities: request.Capabilities, BillingAdmin: request.BillingAdmin})
	if err != nil {
		serviceError(w, err)
		return
	}
	if created.SendError != nil {
		slog.ErrorContext(r.Context(), "invitation email not sent", "step", mail.ErrorStep(created.SendError)) // the whole error can name the recipient
	}
	writeJSON(w, http.StatusCreated, struct {
		ID    int64              `json:"id"`
		Link  string             `json:"link"`
		Email invites.EmailState `json:"email"`
	}{created.ID, created.Link, created.Email})
}

func (h *handler) revokeInvitation(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.orgManager(w, r, authz.ActionMembersManage)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("invitation"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "invitation not found")
		return
	}
	if h.deps.Invites == nil {
		unavailable(w, "invitation")
		return
	}
	if err := h.deps.Invites.Revoke(r.Context(), principal, id); err != nil {
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.orgManager(w, r, authz.ActionKeysManage)
	if !ok {
		return
	}
	if h.deps.Keys == nil {
		unavailable(w, "API key")
		return
	}
	items, err := h.deps.Keys.List(r.Context(), principal)
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": apiKeyResponses(items)})
}

func (h *handler) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.orgManager(w, r, authz.ActionKeysManage)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("key"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "API key not found")
		return
	}
	if h.deps.Keys == nil {
		unavailable(w, "API key")
		return
	}
	if err := h.deps.Keys.Revoke(r.Context(), principal, id); err != nil {
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) createShare(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSharesManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	var request struct {
		Password      string          `json:"password,omitempty"`
		ExpiresInDays json.RawMessage `json:"expires_in_days"`
		Config        *shares.Config  `json:"config,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if h.deps.Shares == nil {
		unavailable(w, "share")
		return
	}
	expiresInDays, ok := decodeExpiryDays(w, request.ExpiresInDays)
	if !ok {
		return
	}
	config := shares.LegacyConfig()
	if request.Config != nil {
		config = *request.Config
	}
	slug, info, err := h.deps.Shares.CreateConfigured(r.Context(), principal, site.ID, request.Password, expiresInDays, config)
	if err != nil {
		if writePasswordPolicyProblem(w, err) {
			return
		}
		if errors.Is(err, shares.ErrRateLimited) {
			rateLimited(w)
			return
		}
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"slug": slug, "share": info})
}

func (h *handler) listShares(w http.ResponseWriter, r *http.Request) {
	_, site, ok := h.sitePrincipal(w, r, authz.ActionSharesManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	if h.deps.Store == nil {
		unavailable(w, "share")
		return
	}
	rows, err := h.deps.Store.Pool.Query(r.Context(), `select id,site_id,created_by,created_at,expires_at,revoked_at,password_hash is not null,config from shared_links where site_id=$1 order by id`, site.ID)
	if err != nil {
		serviceError(w, err)
		return
	}
	defer rows.Close()
	type share struct {
		ID                int64         `json:"id"`
		SiteID            int32         `json:"site_id"`
		CreatedBy         int64         `json:"created_by"`
		CreatedAt         time.Time     `json:"created_at"`
		ExpiresAt         *time.Time    `json:"expires_at"`
		RevokedAt         *time.Time    `json:"revoked_at,omitempty"`
		PasswordProtected bool          `json:"password_protected"`
		Config            shares.Config `json:"config"`
	}
	items := make([]share, 0)
	for rows.Next() {
		var item share
		var rawConfig []byte
		if err := rows.Scan(&item.ID, &item.SiteID, &item.CreatedBy, &item.CreatedAt, &item.ExpiresAt, &item.RevokedAt, &item.PasswordProtected, &rawConfig); err != nil {
			serviceError(w, err)
			return
		}
		item.Config, err = shares.DecodeConfig(rawConfig)
		if err != nil {
			serviceError(w, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *handler) changeShare(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSharesManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("share"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "share not found")
		return
	}
	var request struct {
		ExpiresInDays json.RawMessage `json:"expires_in_days"`
		ShowGoalNames *bool           `json:"show_goal_names"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if len(request.ExpiresInDays) == 0 && request.ShowGoalNames == nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "expires_in_days or show_goal_names is required")
		return
	}
	expiresInDays, ok := decodeExpiryDays(w, request.ExpiresInDays)
	if !ok {
		return
	}
	if h.deps.Shares == nil || h.deps.Store == nil {
		unavailable(w, "share")
		return
	}
	var actualSiteID int32
	if err := h.deps.Store.Pool.QueryRow(r.Context(), `select sl.site_id from shared_links sl join sites s on s.id=sl.site_id where sl.id=$1 and sl.site_id=$2 and s.org_id=$3`, id, site.ID, principal.OrgID).Scan(&actualSiteID); errors.Is(err, pgx.ErrNoRows) {
		writeProblem(w, http.StatusNotFound, "Not found", "share not found")
		return
	} else if err != nil {
		serviceError(w, err)
		return
	}
	if err := h.deps.Shares.Change(r.Context(), principal, id, shares.Change{
		Expiry: len(request.ExpiresInDays) > 0, ExpiresInDays: expiresInDays, ShowGoalNames: request.ShowGoalNames,
	}); err != nil {
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeExpiryDays(w http.ResponseWriter, raw json.RawMessage) (*int, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	var days int
	if err := json.Unmarshal(raw, &days); err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "expires_in_days must be null, 7, 30, 90, or 365")
		return nil, false
	}
	switch days {
	case 7, 30, 90, 365:
		return &days, true
	default:
		writeProblem(w, http.StatusBadRequest, "Bad request", "expires_in_days must be null, 7, 30, 90, or 365")
		return nil, false
	}
}

func (h *handler) revokeShare(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSharesManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("share"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "share not found")
		return
	}
	if h.deps.Shares == nil {
		unavailable(w, "share")
		return
	}
	if h.deps.Store == nil {
		unavailable(w, "share")
		return
	}
	var actualSiteID int32
	if err := h.deps.Store.Pool.QueryRow(r.Context(), `select sl.site_id from shared_links sl join sites s on s.id=sl.site_id where sl.id=$1 and sl.site_id=$2 and s.org_id=$3`, id, site.ID, principal.OrgID).Scan(&actualSiteID); errors.Is(err, pgx.ErrNoRows) {
		writeProblem(w, http.StatusNotFound, "Not found", "share not found")
		return
	} else if err != nil {
		serviceError(w, err)
		return
	}
	if err := h.deps.Shares.Revoke(r.Context(), principal, id); err != nil {
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) subscribeReport(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionReportsManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
	if !ok {
		return
	}
	var request struct {
		Cadence string `json:"cadence"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if h.deps.Reports == nil {
		unavailable(w, "report")
		return
	}
	if err := h.deps.Reports.Subscribe(r.Context(), principal, site.ID, request.Cadence); err != nil {
		if err == reports.ErrInvalidCadence {
			writeProblem(w, http.StatusBadRequest, "Bad request", err.Error())
			return
		}
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (h *handler) listReports(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionReportsManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
	if !ok {
		return
	}
	if h.deps.Store == nil {
		unavailable(w, "report")
		return
	}
	// Who gets a report is for the people who also see the list of members; everyone sees their own address.
	query := `select rs.id,rs.site_id,rs.user_id,rs.cadence,rs.last_sent_at,case when rs.user_id=$2 or $3 then u.email else '' end
		from report_subscriptions rs join users u on u.id=rs.user_id where rs.site_id=$1`
	args := []any{site.ID, principal.UserID, authz.Can(principal, authz.ActionMembersManage, 0)}
	if principal.Role == authz.RoleViewer {
		query += ` and rs.user_id=$2`
	}
	query += ` order by rs.id`
	rows, err := h.deps.Store.Pool.Query(r.Context(), query, args...)
	if err != nil {
		serviceError(w, err)
		return
	}
	defer rows.Close()
	type report struct {
		ID         int64      `json:"id"`
		SiteID     int32      `json:"site_id"`
		UserID     int64      `json:"user_id"`
		Cadence    string     `json:"cadence"`
		LastSentAt *time.Time `json:"last_sent_at,omitempty"`
		Email      string     `json:"email,omitempty"`
	}
	items := make([]report, 0)
	for rows.Next() {
		var item report
		if err := rows.Scan(&item.ID, &item.SiteID, &item.UserID, &item.Cadence, &item.LastSentAt, &item.Email); err != nil {
			serviceError(w, err)
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": items, "mail_enabled": h.deps.Reports != nil && h.deps.Reports.MailEnabled()})
}

func (h *handler) deleteReport(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionReportsManage, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("report"))
	if err != nil || h.deps.Store == nil {
		writeProblem(w, http.StatusNotFound, "Not found", "report not found")
		return
	}
	err = h.deps.Store.Tx(r.Context(), func(tx pgx.Tx) error {
		query := `delete from report_subscriptions where id=$1 and site_id=$2`
		args := []any{id, site.ID}
		if principal.Role == authz.RoleViewer {
			query += ` and user_id=$3`
			args = append(args, principal.UserID)
		}
		tag, err := tx.Exec(r.Context(), query, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return pgx.ErrNoRows
		}
		return audit.Write(r.Context(), tx, principal, "report.unsubscribed", "report_subscription", id, map[string]any{"site_id": site.ID})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeProblem(w, http.StatusNotFound, "Not found", "report not found")
		return
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) orgManager(w http.ResponseWriter, r *http.Request, action authz.Action) (authz.Principal, bool) {
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return authz.Principal{}, false
	}
	if _, ok := orgIDFromPath(w, r, principal); !ok {
		return authz.Principal{}, false
	}
	if !authz.Can(principal, action, 0) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot perform this action")
		return authz.Principal{}, false
	}
	return principal, true
}
