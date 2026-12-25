package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

// ErrEmailTaken is returned when the email (compared case-insensitively) already
// belongs to an account, including the hidden admin API key system user.
var ErrEmailTaken = errors.New("email is already registered")

// ErrInvitationOnly refuses to create an account that nobody could sign in to,
// because only connected or invited people can.
var ErrInvitationOnly = errors.New("signing in with a password is turned off; invite the person to an organization instead")

const (
	maxEmailLength   = 254
	maxNameLength    = 200
	maxOrgNameLength = 100
)

// CreateUserInput describes a user an instance admin creates.
type CreateUserInput struct {
	Email, Name, OrgName string
	SendReset            bool
}

// CreatedUser is the create response: the user plus, when send_reset was set
// and mail is not configured, the one-time password-set link.
type CreatedUser struct {
	User
	ResetURL string `json:"reset_url,omitempty"`
	// ResetID names the link of ResetURL for PasswordLinkState.
	ResetID string `json:"reset_id,omitempty"`
}

// ResetStarter emails a password-set link to the address, or returns the link
// when no mail transport is configured.
type ResetStarter func(ctx context.Context, email string) (string, error)

// SetResetStarter wires the password-reset sender used by CreateUser. Call it
// during startup, before serving requests.
func (s *Service) SetResetStarter(start ResetStarter) { s.resetStarter = start }

// RequireInvitations makes CreateUser return ErrInvitationOnly. Call it during
// startup, before serving requests.
func (s *Service) RequireInvitations() { s.invitationOnly = true }

// CreateUser creates a user with a password hash nothing matches, optionally with
// an organization they own, and audits it in the same transaction. With
// SendReset it then emails a password-set link; creation does not depend on that
// succeeding (the password stays unusable until a reset is completed).
func (s *Service) CreateUser(ctx context.Context, actorUserID int64, in CreateUserInput) (CreatedUser, error) {
	if s.invitationOnly {
		return CreatedUser{}, ErrInvitationOnly
	}
	email := users.NormalizeEmail(in.Email)
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > maxEmailLength || !strings.Contains(email, "@") {
		return CreatedUser{}, ErrInvalid
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = strings.TrimSpace(strings.SplitN(email, "@", 2)[0])
	}
	orgName := strings.TrimSpace(in.OrgName)
	if name == "" || len(name) > maxNameLength || len(orgName) > maxOrgNameLength {
		return CreatedUser{}, ErrInvalid
	}
	var created User
	err = s.store.Tx(ctx, func(tx pgx.Tx) error {
		if err := requireAdmin(ctx, tx, actorUserID); err != nil {
			return err
		}
		userID, err := users.New(s.store).CreateWithoutPassword(ctx, tx, email, name, time.Now().UTC())
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && strings.HasPrefix(pgErr.ConstraintName, "users_email") {
				return ErrEmailTaken
			}
			return err
		}
		var orgID int64
		if orgName != "" {
			if orgID, err = store.CreateOrg(ctx, tx, orgName, userID); err != nil {
				return err
			}
		}
		if err := store.WriteInstanceAudit(ctx, tx, store.InstanceAuditEntry{
			ActorUserID: actorUserID, Action: "instance.user.created", TargetType: "user", TargetID: userID,
			Metadata: map[string]any{"org_created": orgID != 0, "send_reset": in.SendReset},
		}); err != nil {
			return err
		}
		items, err := s.listUsers(ctx, tx, "", userID, 1)
		if err != nil {
			return err
		}
		if len(items) != 1 {
			return ErrNotFound
		}
		created = items[0]
		return nil
	})
	if err != nil {
		return CreatedUser{}, err
	}
	result := CreatedUser{User: created}
	if in.SendReset {
		if s.resetStarter == nil {
			slog.Warn("admin-created user: password reset requested but no reset sender is wired", "user_id", created.ID)
		} else if link, err := s.resetStarter(ctx, email); err != nil {
			// The account exists either way; an unsent link must not turn a
			// successful creation into an error the caller would retry into a 409.
			slog.Warn("admin-created user: password reset not sent", "user_id", created.ID, "error", err)
		} else {
			// A link is returned only when no mail transport is configured.
			result.ResetURL, result.ResetID = link, passwordLinkID(link)
		}
	}
	return result, nil
}
