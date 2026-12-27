package platformhttp

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
)

const adminRequestsPerMinute = 120

type adminRateWindow struct {
	start time.Time
	count int
}

// MinAdminAPIKeyLength is the shortest SUPERMETRY_ADMIN_API_KEY that may
// authenticate the instance admin routes. Shorter keys leave key auth off.
const MinAdminAPIKeyLength = 32

// adminKeyEnabled reports whether the admin API key may authenticate the
// instance admin routes.
func (h *handler) adminKeyEnabled() bool {
	return len(h.deps.AdminAPIKey) >= MinAdminAPIKeyLength && h.deps.AdminServiceUserID != 0 && h.deps.Admin != nil
}

func (h *handler) adminPrincipal(w http.ResponseWriter, r *http.Request) (authz.Principal, bool) {
	// The admin API key is accepted here only: adminPrincipal guards
	// /api/private/admin/* and nothing else. A bearer credential on these
	// routes must be the key; it never falls back to the session cookie.
	// Other schemes (e.g. Basic from a reverse proxy) fall through to the cookie path.
	if authorization := r.Header.Get("Authorization"); bearerScheme(authorization) {
		if !h.adminKeyEnabled() || !validAdminBearer(authorization, h.deps.AdminAPIKey) {
			writeProblem(w, http.StatusUnauthorized, "Unauthorized", "valid authentication is required")
			return authz.Principal{}, false
		}
		if !h.allowAdminRequest(h.deps.AdminServiceUserID) {
			w.Header().Set("Retry-After", "60")
			writeProblem(w, http.StatusTooManyRequests, "Rate limit exceeded", "retry after the indicated delay")
			return authz.Principal{}, false
		}
		return authz.Principal{UserID: h.deps.AdminServiceUserID}, true
	}
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return authz.Principal{}, false
	}
	// A session an admin opened as another user never administers the
	// instance, even if that user is (or later becomes) an instance admin.
	if principal.ImpersonatedBy != 0 {
		impersonationForbidden(w)
		return authz.Principal{}, false
	}
	if h.deps.Admin == nil || principal.UserID == 0 {
		writeProblem(w, http.StatusForbidden, "Forbidden", "instance administration is required")
		return authz.Principal{}, false
	}
	allowed, err := h.deps.Admin.IsInstanceAdmin(r.Context(), principal.UserID)
	if err != nil {
		serviceError(w, err)
		return authz.Principal{}, false
	}
	if !allowed {
		writeProblem(w, http.StatusForbidden, "Forbidden", "instance administration is required")
		return authz.Principal{}, false
	}
	if !h.allowAdminRequest(principal.UserID) {
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusTooManyRequests, "Rate limit exceeded", "retry after the indicated delay")
		return authz.Principal{}, false
	}
	return principal, true
}

// bearerScheme reports whether an Authorization header uses the Bearer scheme,
// parsed the same way as validAdminBearer.
func bearerScheme(header string) bool {
	scheme, _, ok := strings.Cut(header, " ")
	return ok && strings.EqualFold(scheme, "Bearer")
}

func (h *handler) allowAdminRequest(userID int64) bool {
	now := h.deps.Now()
	h.adminLimitMu.Lock()
	defer h.adminLimitMu.Unlock()
	window := h.adminLimits[userID]
	if window.start.IsZero() || now.Sub(window.start) >= time.Minute {
		window = adminRateWindow{start: now}
	}
	if window.count >= adminRequestsPerMinute {
		h.adminLimits[userID] = window
		return false
	}
	window.count++
	h.adminLimits[userID] = window
	return true
}

func adminLimit(r *http.Request) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 50, true
	}
	limit, err := strconv.Atoi(raw)
	return limit, err == nil && limit >= 1 && limit <= admin.MaxListLimit
}

// adminListParams reads the shared paging query: limit, cursor, sort, order
// and the search text (`search`, or `q` as an alias).
func adminListParams(r *http.Request) (admin.ListParams, bool) {
	limit, ok := adminLimit(r)
	query := r.URL.Query()
	search := query.Get("search")
	if search == "" {
		search = query.Get("q")
	}
	if !ok || len(search) > 200 || len(query.Get("cursor")) > 512 || len(query.Get("sort")) > 32 {
		return admin.ListParams{}, false
	}
	return admin.ListParams{Search: search, Limit: limit, Cursor: query.Get("cursor"), Sort: query.Get("sort"), Order: query.Get("order")}, true
}

// nextCursor is the JSON value of a page's next_cursor: null on the last page.
func nextCursor(cursor string) any {
	if cursor == "" {
		return nil
	}
	return cursor
}

func adminID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func (h *handler) adminListUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	params, ok := adminListParams(r)
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "search, limit or cursor is invalid")
		return
	}
	page, err := h.deps.Admin.ListUsersPage(r.Context(), params)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": page.Items, "next_cursor": nextCursor(page.NextCursor)})
}

func (h *handler) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	var request struct {
		Email     string `json:"email"`
		Name      string `json:"name"`
		OrgName   string `json:"org_name"`
		SendReset bool   `json:"send_reset"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	user, err := h.deps.Admin.CreateUser(r.Context(), principal.UserID, admin.CreateUserInput{
		Email: request.Email, Name: request.Name, OrgName: request.OrgName, SendReset: request.SendReset,
	})
	if err != nil {
		if errors.Is(err, admin.ErrEmailTaken) {
			writeProblem(w, http.StatusConflict, "Conflict", "a user with this email already exists")
			return
		}
		if errors.Is(err, admin.ErrInvitationOnly) {
			writeProblemCode(w, http.StatusConflict, "Conflict", err.Error(), passwordSignInOffCode)
			return
		}
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, user) // user.ResetURL is set only when mail is off
}

func (h *handler) adminUpdateUser(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	userID, ok := adminID(r, "user")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user is invalid")
		return
	}
	var request struct {
		Disabled              *bool `json:"disabled"`
		PasswordResetRequired *bool `json:"password_reset_required"`
		InstanceAdmin         *bool `json:"instance_admin"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if err := h.deps.Admin.UpdateUser(r.Context(), principal.UserID, userID, admin.UserPatch(request)); err != nil {
		adminError(w, err)
		return
	}
	user, err := h.deps.Admin.User(r.Context(), userID)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (h *handler) adminListOrganizations(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	params, ok := adminListParams(r)
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "search, limit or cursor is invalid")
		return
	}
	page, err := h.deps.Admin.ListOrganizationsPage(r.Context(), params, h.deps.MaxSitesPerOrg)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": page.Items, "next_cursor": nextCursor(page.NextCursor)})
}

func (h *handler) adminGetOrganization(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	orgID, ok := adminID(r, "org")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "organization is invalid")
		return
	}
	query := r.URL.Query()
	paged := query.Has("members_limit") || query.Has("members_cursor")
	var item admin.OrganizationDetail
	var err error
	if paged {
		item, err = h.deps.Admin.GetOrganizationWithoutMembers(r.Context(), orgID, h.deps.MaxSitesPerOrg)
	} else {
		item, err = h.deps.Admin.GetOrganization(r.Context(), orgID, h.deps.MaxSitesPerOrg)
	}
	if err != nil {
		adminError(w, err)
		return
	}
	// members_limit / members_cursor page the member list; without them the
	// detail carries up to 1000 members and members_next_cursor when there are more.
	if paged {
		limit := 50
		if raw := query.Get("members_limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > admin.MaxListLimit {
				writeProblem(w, http.StatusBadRequest, "Bad request", "members_limit is invalid")
				return
			}
			limit = n
		}
		page, err := h.deps.Admin.GetOrganizationMembers(r.Context(), orgID, admin.ListParams{Limit: limit, Cursor: query.Get("members_cursor")})
		if err != nil {
			adminError(w, err)
			return
		}
		item.Members, item.MembersNextCursor = page.Items, page.NextCursor
	}
	writeJSON(w, http.StatusOK, item)
}

// adminOrgDeleter is implemented by Services; custom MutationService
// implementations opt in by providing it.
type adminOrgDeleter interface {
	AdminDeleteOrg(ctx context.Context, actorUserID int64, orgID int64) error
}

func (h *handler) adminDeleteOrganization(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	orgID, ok := adminID(r, "org")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "organization is invalid")
		return
	}
	deleter, ok := h.deps.Mutations.(adminOrgDeleter)
	if !ok {
		unavailable(w, "organization")
		return
	}
	if err := deleter.AdminDeleteOrg(r.Context(), principal.UserID, orgID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
			return
		}
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) adminRestoreOrganization(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	orgID, ok := adminID(r, "org")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "organization is invalid")
		return
	}
	if h.deps.Orgs == nil {
		unavailable(w, "organization")
		return
	}
	if err := h.deps.Orgs.AdminRestore(r.Context(), principal.UserID, orgID, h.deps.Now()); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
		case errors.Is(err, orgs.ErrForbidden):
			writeProblem(w, http.StatusForbidden, "Forbidden", "instance administration is required")
		case errors.Is(err, orgs.ErrNotRestorable):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "not_restorable"})
		case errors.Is(err, orgs.ErrSiteLimit):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "site_limit"})
		default:
			serviceError(w, err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// adminSiteRetentionSetter is implemented by Services; custom MutationService
// implementations opt in by providing it.
type adminSiteRetentionSetter interface {
	AdminSetSiteRetention(ctx context.Context, actorUserID int64, siteID int32, days int, confirmed sitesvc.Confirmation, recentSignIn bool) error
}

func (h *handler) adminSetSiteRetention(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	siteID, err := strconv.ParseInt(r.PathValue("site_id"), 10, 32)
	if err != nil || siteID < 1 {
		writeProblem(w, http.StatusBadRequest, "Bad request", "site is invalid")
		return
	}
	var request struct {
		RetentionDays        *int   `json:"retention_days"`
		ConfirmDetailRemoval bool   `json:"confirm_detail_removal"`
		SeenRetentionDays    *int   `json:"seen_retention_days"`
		SeenDetailRetention  string `json:"seen_detail_retention"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.RetentionDays == nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "retention_days is required")
		return
	}
	setter, ok := h.deps.Mutations.(adminSiteRetentionSetter)
	if !ok {
		unavailable(w, "site")
		return
	}
	confirmed := sitesvc.Confirmation{Removal: request.ConfirmDetailRemoval, SeenDays: request.SeenRetentionDays, SeenRetention: request.SeenDetailRetention}
	set := func(recentSignIn bool) error {
		return setter.AdminSetSiteRetention(r.Context(), principal.UserID, int32(siteID), *request.RetentionDays, confirmed, recentSignIn)
	}
	// The admin API key has no sign-in.
	err = set(h.deps.AdminServiceUserID != 0 && principal.UserID == h.deps.AdminServiceUserID)
	if errors.Is(err, sitesvc.ErrRecentSignIn) {
		if !h.requireRecentAuth(w, r, principal) {
			return
		}
		err = set(true)
	}
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
			return
		}
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": siteID, "retention_days": *request.RetentionDays})
}

func (h *handler) adminListSites(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	params, ok := adminListParams(r)
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "search, limit or cursor is invalid")
		return
	}
	if raw := r.URL.Query().Get("org"); raw != "" {
		orgID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || orgID < 1 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "org is invalid")
			return
		}
		params.OrgID = orgID
	}
	page, err := h.deps.Admin.ListSitesPage(r.Context(), params)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": page.Items, "next_cursor": nextCursor(page.NextCursor)})
}

func (h *handler) adminGetSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	settings, err := h.deps.Admin.EffectiveSettings(r.Context(), h.deps.Signup)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *handler) adminUpdateSettings(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	var request struct {
		SignupMode    *string `json:"signup_mode"`
		ReplayVisible *bool   `json:"replay_visible"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if err := h.deps.Admin.UpdateSettings(r.Context(), principal.UserID, admin.SettingsPatch(request)); err != nil {
		adminError(w, err)
		return
	}
	settings, err := h.deps.Admin.EffectiveSettings(r.Context(), h.deps.Signup)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (h *handler) adminGetTwoFactorPolicy(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	policy, err := h.deps.Admin.TwoFactorPolicy(r.Context())
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

func (h *handler) adminUpdateTwoFactorPolicy(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	var policy admin.TwoFactorPolicy
	if !decodeJSON(w, r, &policy) {
		return
	}
	if err := h.deps.Admin.UpdateTwoFactorPolicy(r.Context(), principal.UserID, policy); err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

func (h *handler) adminSetTwoFactorExemption(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	userID, ok := adminID(r, "user")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user is invalid")
		return
	}
	var request struct {
		Reason    string     `json:"reason"`
		ExpiresAt *time.Time `json:"expires_at,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	request.Reason = strings.TrimSpace(request.Reason)
	if err := h.deps.Admin.SetExemption(r.Context(), principal.UserID, userID, request.Reason, request.ExpiresAt); err != nil {
		adminError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) adminDeleteTwoFactorExemption(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	userID, ok := adminID(r, "user")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user is invalid")
		return
	}
	if err := h.deps.Admin.DeleteExemption(r.Context(), principal.UserID, userID); err != nil {
		adminError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) adminListAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.adminPrincipal(w, r); !ok {
		return
	}
	limit, ok := adminLimit(r)
	query := r.URL.Query()
	filter := admin.AuditFilter{Limit: limit, Cursor: query.Get("cursor"), Action: query.Get("action")}
	if !ok || len(filter.Cursor) > 512 || len(filter.Action) > 200 {
		writeProblem(w, http.StatusBadRequest, "Bad request", "limit, cursor or action is invalid")
		return
	}
	for _, id := range []struct {
		name string
		dst  *int64
	}{{"actor", &filter.ActorUserID}, {"org", &filter.OrgID}} {
		if raw := query.Get(id.name); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 1 {
				writeProblem(w, http.StatusBadRequest, "Bad request", id.name+" is invalid")
				return
			}
			*id.dst = n
		}
	}
	for _, bound := range []struct {
		name string
		dst  **time.Time
	}{{"from", &filter.From}, {"to", &filter.To}} {
		if raw := query.Get(bound.name); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeProblem(w, http.StatusBadRequest, "Bad request", bound.name+" must be an RFC 3339 time")
				return
			}
			*bound.dst = &t
		}
	}
	page, err := h.deps.Admin.ListAuditPage(r.Context(), filter)
	if err != nil {
		adminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": page.Items, "next_cursor": nextCursor(page.NextCursor)})
}

// adminImpersonateUser signs the caller in as another user for support. With a
// cookie session the admin re-verifies their password (and TOTP), and the new
// session replaces theirs in this browser. With the admin API key the token is
// returned instead, so a front service can hand the cookie to a browser.
func (h *handler) adminImpersonateUser(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	userID, ok := adminID(r, "user")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user is invalid")
		return
	}
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	// adminPrincipal resolves the admin API key to the system user only.
	keyPath := h.deps.AdminServiceUserID != 0 && principal.UserID == h.deps.AdminServiceUserID
	if !keyPath {
		var request struct {
			Password string `json:"password"`
			TOTPCode string `json:"totp_code,omitempty"`
		}
		if !decodeJSON(w, r, &request) {
			return
		}
		if err := h.deps.Auth.VerifySensitiveAction(h.clientContext(r), principal.UserID, request.Password, request.TOTPCode); err != nil {
			sensitiveActionError(w, err)
			return
		}
	}
	now := h.deps.Now()
	token, err := h.deps.Auth.CreateImpersonationSession(h.clientContext(r), principal.UserID, userID, now)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
		case errors.Is(err, platformauth.ErrImpersonationResetRequired):
			writeProblem(w, http.StatusConflict, "Conflict", "user must reset their password first")
		case errors.Is(err, platformauth.ErrImpersonationForbidden):
			writeProblem(w, http.StatusForbidden, "Forbidden", "this user cannot be signed in as")
		default:
			serviceError(w, err)
		}
		return
	}
	if keyPath {
		writeJSON(w, http.StatusOK, map[string]any{"token": token, "expires_at": now.Add(platformauth.ImpersonationLifetime).UTC()})
		return
	}
	csrfToken, err := randomCookieToken()
	if err != nil {
		serviceError(w, err)
		return
	}
	// The impersonation replaces the admin's own session in this browser.
	if cookie, err := r.Cookie(platformauth.CookieName); err == nil && cookie.Value != "" {
		if err := h.deps.Auth.Logout(r.Context(), cookie.Value); err != nil {
			serviceError(w, err)
			return
		}
	}
	h.setAuthCookiesFor(w, r, token, csrfToken, platformauth.ImpersonationLifetime)
	w.WriteHeader(http.StatusNoContent)
}

func sensitiveActionError(w http.ResponseWriter, err error) {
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
}

func adminError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, admin.ErrForbidden):
		writeProblem(w, http.StatusForbidden, "Forbidden", "instance administration is required")
	case errors.Is(err, admin.ErrNotFound):
		writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
	case errors.Is(err, admin.ErrUpdateActive):
		writeProblem(w, http.StatusConflict, "Update already active", err.Error())
	case errors.Is(err, admin.ErrInvalid), errors.Is(err, admin.ErrLastAdmin), errors.Is(err, admin.ErrWouldLockOut):
		writeProblem(w, http.StatusBadRequest, "Bad request", err.Error())
	default:
		serviceError(w, err)
	}
}
