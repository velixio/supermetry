package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type AuditEntry struct {
	OrgID       int64
	ActorUserID int64
	ActorKeyID  int64
	Action      string
	TargetType  string
	TargetID    int64
	Metadata    map[string]any
}

type InstanceAuditEntry struct {
	ActorUserID int64
	Action      string
	TargetType  string
	TargetID    int64
	Metadata    map[string]any
}

// AuditActor says who caused an entry. Name and email are there only for a user whom the reader
// of the list may see, and name and prefix for an API key.
type AuditActor struct {
	// user, not_member, deleted_user, admin_api_key, api_key, unknown, system, or system_or_deleted_api_key
	Kind   string  `json:"kind"`
	Name   *string `json:"name,omitempty"`
	Email  *string `json:"email,omitempty"`
	Prefix *string `json:"prefix,omitempty"`
}

// AuditActorColumns selects the fields of AuditActor for audit_log a with its user u and its API
// key k. The SQL condition shown says whether the reader may see an existing user, and
// keysDeleted is the SQL time of the last deletion of a key, or null. The entries of a deleted key
// have no actor any more; only that time tells them from those of the server. A failed sign-in and
// a locked second factor are written without an actor: nobody proved who it was.
func AuditActorColumns(shown, keysDeleted string) string {
	user := `(` + shown + `) and u.deleted_at is null and not u.is_system`
	return `
	case when a.actor_user_id is not null then
		case when u.is_system then 'admin_api_key' when u.deleted_at is not null then 'deleted_user' when ` + shown + ` then 'user' else 'not_member' end
	when a.actor_key_id is not null then 'api_key'
	when a.action in ('auth.login_failed','auth.totp_locked') then 'unknown'
	when a.action <> 'api_key.erased' and a.created_at < ` + keysDeleted + `::timestamptz then 'system_or_deleted_api_key'
	else 'system' end,
	case when ` + user + ` then u.name else k.name end,
	case when ` + user + ` then u.email end,
	k.prefix`
}

func WriteAudit(ctx context.Context, tx pgx.Tx, entry AuditEntry) error {
	metadata := entry.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode audit metadata: %w", err)
	}
	_, err = tx.Exec(ctx, `
		insert into audit_log (
			org_id, actor_user_id, actor_key_id, action, target_type, target_id, metadata
		) values ($1, nullif($2, 0), nullif($3, 0), $4, $5, $6, $7)`,
		entry.OrgID, entry.ActorUserID, entry.ActorKeyID, entry.Action,
		entry.TargetType, entry.TargetID, encoded)
	if err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	return nil
}

func WriteInstanceAudit(ctx context.Context, tx pgx.Tx, entry InstanceAuditEntry) error {
	metadata := entry.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode instance audit metadata: %w", err)
	}
	_, err = tx.Exec(ctx, `
		insert into audit_log(org_id,actor_user_id,action,target_type,target_id,metadata)
		values (null,nullif($1,0),$2,$3,$4,$5)`, entry.ActorUserID, entry.Action, entry.TargetType, entry.TargetID, encoded)
	if err != nil {
		return fmt.Errorf("insert instance audit entry: %w", err)
	}
	return nil
}
