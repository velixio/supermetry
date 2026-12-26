package platformhttp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
)

func (h *handler) createAPIKey(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	if _, ok := orgIDFromPath(w, r, principal); !ok {
		return
	}
	if !authz.Can(principal, authz.ActionKeysManage, 0) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot manage API keys")
		return
	}
	if !h.requireRecentAuth(w, r, principal) {
		return
	}
	var request CreateAPIKeyRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if h.deps.Mutations == nil {
		unavailable(w, "API key")
		return
	}
	created, err := h.deps.Mutations.CreateAPIKey(r.Context(), principal, request)
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *handler) listAudit(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	if _, ok := orgIDFromPath(w, r, principal); !ok {
		return
	}
	if !authz.Can(principal, authz.ActionAuditRead, 0) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot read the audit log")
		return
	}
	limit, ok := parseLimit(r)
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be between 1 and 100")
		return
	}
	if h.deps.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"data": []any{}, "next_cursor": nil})
		return
	}
	entries, next, err := h.auditEntries(r, principal.OrgID, limit)
	if errors.Is(err, errInvalidAuditCursor) {
		writeProblem(w, http.StatusBadRequest, "Bad request", "cursor is invalid")
		return
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": entries, "next_cursor": nullableCursor(next)})
}

// auditActor says who caused an entry. Name and email are there only for a user whom the
// members list shows, and name and prefix for a key that the list of API keys shows.
type auditActor struct {
	// user, not_member, deleted_user, admin_api_key, api_key, unknown, system, or system_or_deleted_api_key
	Kind   string  `json:"kind"`
	Name   *string `json:"name,omitempty"`
	Email  *string `json:"email,omitempty"`
	Prefix *string `json:"prefix,omitempty"`
}

// auditActorOf reads the actor of audit_log a. The entries of a deleted key have none any
// more; only the time of the deletion tells them from those of the server. A failed sign-in and
// a locked second factor are written without one: nobody proved who it was.
const auditActorOf = `
	case when a.actor_user_id is not null then
		case when u.is_system then 'admin_api_key' when u.deleted_at is not null then 'deleted_user' when m.user_id is null then 'not_member' else 'user' end
	when a.actor_key_id is not null then 'api_key'
	when a.action in ('auth.login_failed','auth.totp_locked') then 'unknown'
	when a.action <> 'api_key.erased' and a.created_at < (select max(created_at) from audit_log where org_id=$1 and action='api_key.erased') then 'system_or_deleted_api_key'
	else 'system' end,
	case when m.user_id is not null and u.deleted_at is null and not u.is_system then u.name else k.name end,
	case when m.user_id is not null and u.deleted_at is null and not u.is_system then u.email end,
	k.prefix`

type auditResponse struct {
	ID          int64           `json:"id"`
	Actor       auditActor      `json:"actor"`
	ActorUserID *int64          `json:"actor_user_id,omitempty"`
	ActorKeyID  *int64          `json:"actor_key_id,omitempty"`
	Action      string          `json:"action"`
	TargetType  string          `json:"target_type"`
	TargetID    int64           `json:"target_id"`
	Metadata    json.RawMessage `json:"metadata"`
	CreatedAt   time.Time       `json:"created_at"`
}

type auditCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        int64     `json:"id"`
}

var errInvalidAuditCursor = errors.New("invalid audit cursor")

func (h *handler) auditEntries(r *http.Request, orgID int64, limit int) ([]auditResponse, string, error) {
	cursor, hasCursor, err := decodeAuditCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		return nil, "", err
	}
	page := "true"
	args := []any{orgID, limit + 1}
	if hasCursor {
		page = "(created_at,id)<($3,$4)"
		args = append(args, cursor.CreatedAt, cursor.ID)
	}
	query := `with page as (
			select id,org_id,actor_user_id,actor_key_id,action,target_type,target_id,metadata,created_at
			from audit_log where org_id=$1 and ` + page + ` order by created_at desc,id desc limit $2)
		select a.id,a.actor_user_id,a.actor_key_id,a.action,a.target_type,a.target_id,a.metadata,a.created_at,` + auditActorOf + `
		from page a
		left join users u on u.id=a.actor_user_id
		left join memberships m on m.org_id=a.org_id and m.user_id=a.actor_user_id
		left join api_keys k on k.id=a.actor_key_id and k.org_id=a.org_id
		order by a.created_at desc,a.id desc`
	rows, err := h.deps.Store.Pool.Query(r.Context(), query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	entries := make([]auditResponse, 0, limit+1)
	for rows.Next() {
		var entry auditResponse
		if err := rows.Scan(&entry.ID, &entry.ActorUserID, &entry.ActorKeyID, &entry.Action, &entry.TargetType, &entry.TargetID, &entry.Metadata, &entry.CreatedAt,
			&entry.Actor.Kind, &entry.Actor.Name, &entry.Actor.Email, &entry.Actor.Prefix); err != nil {
			return nil, "", err
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(entries) > limit {
		last := entries[limit-1]
		next = encodeAuditCursor(auditCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		entries = entries[:limit]
	}
	return entries, next, nil
}

func encodeAuditCursor(cursor auditCursor) string {
	encoded, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeAuditCursor(value string) (auditCursor, bool, error) {
	if value == "" {
		return auditCursor{}, false, nil
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return auditCursor{}, false, errInvalidAuditCursor
	}
	var cursor auditCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.CreatedAt.IsZero() || cursor.ID <= 0 {
		return auditCursor{}, false, errInvalidAuditCursor
	}
	return cursor, true, nil
}

func nullableCursor(cursor string) any {
	if cursor == "" {
		return nil
	}
	return cursor
}

func (h *handler) deleteOrg(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	orgID, ok := orgIDFromPath(w, r, principal)
	if !ok {
		return
	}
	if !authz.Can(principal, authz.ActionOrgDelete, 0) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot delete the organization")
		return
	}
	var request struct {
		Password string `json:"password"`
		TOTPCode string `json:"totp_code,omitempty"`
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
	if h.deps.Mutations == nil {
		unavailable(w, "organization")
		return
	}
	if err := h.deps.Mutations.DeleteOrg(r.Context(), principal, orgID); err != nil {
		serviceError(w, err)
		return
	}
	if h.deps.Store == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	response, err := h.deletedOrgResult(r.Context(), orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Preserve compatibility for custom MutationService implementations that
		// perform deletion outside the configured platform store.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}
