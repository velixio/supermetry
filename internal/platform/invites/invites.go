// Package invites creates, accepts, and revokes organization invitations.
package invites

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

const invitationLifetime = 7 * 24 * time.Hour

// acceptAttempts is how often per minute one invitation can be accepted with a
// new password. It is charged before hashing, because an abandoned request
// leaves the invitation usable.
const acceptAttempts = 5

var (
	ErrForbidden = errors.New("forbidden")
	ErrInvalid   = errors.New("invalid invitation")
	ErrNotFound  = errors.New("invitation not found")
	// ErrNotSent means that the invitation was created, but its email could not be sent.
	ErrNotSent = errors.New("send invitation")
	// ErrRateLimited means the invitation was tried too often with a new password.
	ErrRateLimited = errors.New("too many attempts to accept the invitation")
	// ErrProviderOnly means that a new account must come from the sign-in provider.
	ErrProviderOnly = errors.New("accept the invitation through the sign-in provider")
)

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Option func(*Invites)

func WithClock(clock Clock) Option {
	return func(invites *Invites) { invites.clock = clock }
}

type Invites struct {
	store   *store.Store
	users   *users.Users
	mail    mail.Sender
	baseURL string
	clock   Clock
	accepts *platformcrypto.Budget
	// providerOnly refuses new accounts with a password.
	providerOnly bool
}

// RequireProvider makes Accept refuse to create accounts with a password. Call
// it before serving.
func (i *Invites) RequireProvider() { i.providerOnly = true }

func New(data *store.Store, accounts *users.Users, sender mail.Sender, baseURL string, options ...Option) *Invites {
	service := &Invites{
		store: data, users: accounts, mail: sender,
		baseURL: strings.TrimRight(baseURL, "/"), clock: realClock{},
		accepts: platformcrypto.NewBudget(acceptAttempts),
	}
	for _, option := range options {
		option(service)
	}
	return service
}

// Access contains the additive project grants and the independent Billing Admin
// assignment. Create accepts one optional value for backwards compatibility.
type Access struct {
	Capabilities []string
	BillingAdmin bool
}

// EmailState says what happened to the email of a new invitation.
type EmailState string

const (
	EmailSent          EmailState = "sent"
	EmailNotConfigured EmailState = "not_configured"
	EmailFailed        EmailState = "failed"
)

// Created is a new invitation. Its link works whatever happened to the email.
type Created struct {
	ID    int64
	Link  string
	Email EmailState
	// SendError is why the email failed. It can name the recipient and the mail
	// server: log only its mail.ErrorStep, and answer with none of it.
	SendError error
}

// Create is CreateInvitation for callers that need the email: when it could not
// be sent, the invitation exists and the error is ErrNotSent.
func (i *Invites) Create(ctx context.Context, principal authz.Principal, email string, role authz.Role, siteIDs []int32, options ...Access) (link string, err error) {
	created, err := i.CreateInvitation(ctx, principal, email, role, siteIDs, options...)
	if err != nil {
		return "", err
	}
	if created.SendError != nil {
		return "", fmt.Errorf("%w: %w", ErrNotSent, created.SendError)
	}
	return created.Link, nil
}

// CreateInvitation stores an invitation and sends its email, if email is
// configured. A failed email is not an error: the person can get the link another
// way.
func (i *Invites) CreateInvitation(ctx context.Context, principal authz.Principal, email string, role authz.Role, siteIDs []int32, options ...Access) (Created, error) {
	if !authz.Can(principal, authz.ActionMembersManage, 0) || principal.UserID == 0 {
		return Created{}, ErrForbidden
	}
	if len(options) > 1 {
		return Created{}, ErrInvalid
	}
	access := Access{Capabilities: []string{}}
	if len(options) == 1 {
		access = options[0]
	}
	if !authz.ValidCapabilities(access.Capabilities) {
		return Created{}, ErrInvalid
	}
	if access.Capabilities == nil {
		access.Capabilities = []string{}
	}
	if role == authz.RoleOwner {
		return Created{}, ErrForbidden
	}
	if !validInvitationRole(role) {
		return Created{}, ErrInvalid
	}
	email = users.NormalizeEmail(email)
	if email == "" {
		return Created{}, ErrInvalid
	}
	siteIDs = cloneSiteIDs(siteIDs)

	plain, tokenHash := platformcrypto.NewToken("")
	now := i.clock.Now()
	var invitationID int64
	err := i.store.Tx(ctx, func(tx pgx.Tx) error {
		actorRole, err := invitationManager(ctx, tx, principal.OrgID, principal.UserID)
		if err != nil {
			return err
		}
		if access.BillingAdmin && actorRole != authz.RoleOwner {
			return ErrForbidden
		}
		if len(siteIDs) > 0 {
			valid, validateErr := store.InvitationSitesBelongToOrg(ctx, tx, principal.OrgID, siteIDs)
			if validateErr != nil {
				return validateErr
			}
			if !valid {
				return ErrInvalid
			}
		}
		if role == authz.RoleAdmin {
			siteIDs = nil
		}
		var createErr error
		invitationID, createErr = store.CreateInvitation(ctx, tx, store.Invitation{
			OrgID: principal.OrgID, Email: email, Role: string(role), SiteIDs: siteIDs,
			TokenHash: tokenHash, InvitedBy: principal.UserID, ExpiresAt: now.Add(invitationLifetime),
			Capabilities: access.Capabilities, BillingAdmin: access.BillingAdmin,
		})
		if createErr != nil {
			return createErr
		}
		return audit.Write(ctx, tx, principal, "invitation.created", "invitation", invitationID, map[string]any{
			"email": email, "role": role, "site_ids": siteIDs,
			"capabilities": access.Capabilities, "billing_admin": access.BillingAdmin,
		})
	})
	if err != nil {
		return Created{}, err
	}

	link := i.baseURL + "/invite?token=" + url.QueryEscape(plain)
	if !i.mail.Enabled() {
		i.replaceOlder(ctx, principal, invitationID, email)
		return Created{ID: invitationID, Link: link, Email: EmailNotConfigured}, nil
	}
	info := mail.InvitationInfo{InviteeEmail: email, Role: string(role), Lifetime: invitationLifetime}
	// Names are best effort: the invitation exists, so a failed lookup only
	// makes the email less specific.
	_ = i.store.Pool.QueryRow(ctx, `
		select o.name, u.name, u.email
		from orgs o, users u where o.id=$1 and u.id=$2`, principal.OrgID, principal.UserID).
		Scan(&info.OrgName, &info.InviterName, &info.InviterEmail)
	message := mail.Invitation(i.baseURL, link, info).Message(email)
	sendCtx, cancel := context.WithTimeout(ctx, mail.RequestTimeout)
	defer cancel()
	if err := i.mail.Send(sendCtx, message); err != nil {
		return Created{ID: invitationID, Link: link, Email: EmailFailed, SendError: err}, nil
	}
	i.replaceOlder(ctx, principal, invitationID, email)
	return Created{ID: invitationID, Link: link, Email: EmailSent}, nil
}

// replaceOlder revokes the open invitations to the same address in the
// organization, so that only the newest one can be accepted. It runs after the
// new one was sent: a failed email leaves the person with the older link, and so
// does a new one that can no longer be accepted. The new invitation is out by
// then, so an error here is only logged, and a caller that has gone away does not
// stop it.
func (i *Invites) replaceOlder(ctx context.Context, principal authz.Principal, invitationID int64, email string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := i.store.Tx(ctx, func(tx pgx.Tx) error {
		role, err := invitationManager(ctx, tx, principal.OrgID, principal.UserID)
		if errors.Is(err, ErrForbidden) || errors.Is(err, ErrInvalid) {
			return nil // the inviter or the organization is gone
		}
		if err != nil {
			return err
		}
		billingAdmin, err := store.OpenInvitation(ctx, tx, invitationID, i.clock.Now())
		if errors.Is(err, pgx.ErrNoRows) || err == nil && billingAdmin && role != authz.RoleOwner {
			return nil
		}
		if err != nil {
			return err
		}
		ids, err := store.RevokeOlderInvitations(ctx, tx, principal.OrgID, invitationID, email, i.clock.Now())
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := audit.Write(ctx, tx, principal, "invitation.revoked", "invitation", id, map[string]any{"replaced_by": invitationID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, "revoke older invitations", "invitation", invitationID, "error", err)
	}
}

func (i *Invites) Accept(ctx context.Context, token string, userID int64, name, password string) (int64, error) {
	if token == "" {
		return 0, ErrInvalid
	}
	tokenHash := platformcrypto.HashToken(token)
	now := i.clock.Now()
	var passwordHash string
	if userID == 0 {
		if i.providerOnly {
			return 0, ErrProviderOnly
		}
		var err error
		if passwordHash, err = i.hashNewPassword(ctx, tokenHash, name, password, now); err != nil {
			return 0, err
		}
	}
	var createdEmail, createdName string
	err := i.store.Tx(ctx, func(tx pgx.Tx) error {
		var acceptErr error
		userID, acceptErr = i.accept(ctx, tx, tokenHash, now, func(email string) (int64, error) {
			if userID == 0 {
				createdEmail, createdName = email, name
				return i.users.CreateWithHash(ctx, tx, email, name, passwordHash, now)
			}
			existingEmail, err := store.InvitationUserEmail(ctx, tx, userID)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && users.NormalizeEmail(existingEmail) != email {
				return 0, ErrInvalid
			}
			return userID, err
		})
		return acceptErr
	})
	if err != nil {
		return 0, err
	}
	if createdEmail != "" {
		mail.SendWelcomeAsync(i.mail, i.baseURL, createdEmail, createdName)
	}
	return userID, nil
}

// AcceptTx accepts an invitation in the caller's transaction for the user that
// person returns. person gets the invited address and decides who that is: it
// must not return an existing account without proof that it belongs to the
// caller. Its error is returned as it is and nothing is accepted then.
func (i *Invites) AcceptTx(ctx context.Context, tx pgx.Tx, token string, person func(email string) (int64, error)) (int64, error) {
	if token == "" {
		return 0, ErrInvalid
	}
	return i.accept(ctx, tx, platformcrypto.HashToken(token), i.clock.Now(), person)
}

func (i *Invites) accept(ctx context.Context, tx pgx.Tx, tokenHash []byte, now time.Time, person func(email string) (int64, error)) (int64, error) {
	// Every invite/member mutation locks the organization first. Looking up its
	// ID does not consume the token or expose invitation details to callers.
	var orgID int64
	if err := tx.QueryRow(ctx, `select org_id from invitations where token_hash=$1`, tokenHash).Scan(&orgID); errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrInvalid
	} else if err != nil {
		return 0, err
	}
	if err := lockInvitationOrg(ctx, tx, orgID); err != nil {
		return 0, err
	}
	invitation, err := store.ConsumeInvitation(ctx, tx, tokenHash, now)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrInvalid
	}
	if err != nil {
		return 0, err
	}

	role, err := currentInvitationManager(ctx, tx, invitation.OrgID, invitation.InvitedBy)
	if errors.Is(err, ErrForbidden) {
		return 0, ErrInvalid
	}
	if err != nil {
		return 0, err
	}
	if !validInvitationRole(authz.Role(invitation.Role)) || !authz.ValidCapabilities(invitation.Capabilities) || (invitation.BillingAdmin && role != authz.RoleOwner) {
		return 0, ErrInvalid
	}
	if len(invitation.SiteIDs) > 0 {
		valid, err := store.InvitationSitesBelongToOrg(ctx, tx, invitation.OrgID, invitation.SiteIDs)
		if err != nil {
			return 0, err
		}
		if !valid {
			return 0, ErrInvalid
		}
	}
	userID, err := person(invitation.Email)
	if err != nil {
		return 0, err
	}
	if err := store.CreateInvitationMembership(ctx, tx, invitation, userID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return 0, ErrInvalid
		}
		return 0, err
	}
	return userID, audit.Write(ctx, tx, authz.Principal{UserID: userID, OrgID: invitation.OrgID}, "invitation.accepted", "invitation", invitation.ID, map[string]any{
		"role": invitation.Role, "site_ids": invitation.SiteIDs,
		"capabilities": invitation.Capabilities, "billing_admin": invitation.BillingAdmin,
	})
}

// hashNewPassword hashes the password of an invited person without an account.
// It runs before the accepting transaction, which locks the organization, and
// checks first that the invitation can still be used. That transaction checks
// everything again.
func (i *Invites) hashNewPassword(ctx context.Context, tokenHash []byte, name, password string, now time.Time) (string, error) {
	var id int64
	err := i.store.Pool.QueryRow(ctx, `
		select i.id from invitations i join orgs o on o.id=i.org_id and o.deleted_at is null
		where i.token_hash=$1 and i.accepted_at is null and i.revoked_at is null and i.expires_at>$2`, tokenHash, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalid
	}
	if err != nil {
		return "", err
	}
	if err := platformcrypto.ValidateNewPassword(password); err != nil {
		return "", err
	}
	if strings.TrimSpace(name) == "" {
		return "", ErrInvalid
	}
	if !i.accepts.Take(strconv.FormatInt(id, 10), now) {
		return "", ErrRateLimited
	}
	return platformcrypto.HashPassword(ctx, password)
}

func (i *Invites) Revoke(ctx context.Context, principal authz.Principal, id int64) error {
	if !authz.Can(principal, authz.ActionMembersManage, 0) || principal.UserID == 0 {
		return ErrForbidden
	}
	return i.store.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := invitationManager(ctx, tx, principal.OrgID, principal.UserID); err != nil {
			return err
		}
		if err := store.RevokeInvitation(ctx, tx, principal.OrgID, id, i.clock.Now()); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		return audit.Write(ctx, tx, principal, "invitation.revoked", "invitation", id, nil)
	})
}

func validInvitationRole(role authz.Role) bool {
	switch role {
	case authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer:
		return true
	default:
		return false
	}
}

func cloneSiteIDs(siteIDs []int32) []int32 {
	if siteIDs == nil {
		return nil
	}
	out := make([]int32, len(siteIDs)) // keeps an empty restriction empty (no sites), unlike append on nil
	copy(out, siteIDs)
	return out
}

func invitationManager(ctx context.Context, tx pgx.Tx, orgID, userID int64) (authz.Role, error) {
	if err := lockInvitationOrg(ctx, tx, orgID); err != nil {
		return "", err
	}
	return currentInvitationManager(ctx, tx, orgID, userID)
}

func lockInvitationOrg(ctx context.Context, tx pgx.Tx, orgID int64) error {
	var id int64
	err := tx.QueryRow(ctx, `select id from orgs where id=$1 and deleted_at is null for update`, orgID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalid
	}
	return err
}

func currentInvitationManager(ctx context.Context, tx pgx.Tx, orgID, userID int64) (authz.Role, error) {
	var role authz.Role
	err := tx.QueryRow(ctx, `select role from memberships where org_id=$1 and user_id=$2 for update`, orgID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrForbidden
	}
	if err != nil {
		return "", err
	}
	if role != authz.RoleOwner && role != authz.RoleAdmin {
		return "", ErrForbidden
	}
	return role, nil
}

// Preview describes a pending invitation to whoever holds its token, without
// consuming it: the organization, the invited address and whether an account
// already uses that address (so the page can ask that person to sign in).
type Preview struct {
	OrgName       string    `json:"org_name"`
	OrgSlug       string    `json:"org_slug"`
	Email         string    `json:"email"`
	Role          string    `json:"role"`
	InvitedBy     string    `json:"invited_by"`
	ExpiresAt     time.Time `json:"expires_at"`
	AccountExists bool      `json:"account_exists"`
}

// Preview returns ErrInvalid for an unknown, accepted, revoked or expired token.
func (i *Invites) Preview(ctx context.Context, token string) (Preview, error) {
	if token == "" {
		return Preview{}, ErrInvalid
	}
	var preview Preview
	err := i.store.Pool.QueryRow(ctx, `
		select o.name, o.slug, i.email, i.role, coalesce(u.name, ''), i.expires_at,
			exists (select 1 from users x where x.email = i.email and x.deleted_at is null)
		from invitations i
		join orgs o on o.id = i.org_id and o.deleted_at is null
		left join users u on u.id = i.invited_by
		where i.token_hash = $1 and i.accepted_at is null and i.revoked_at is null and i.expires_at > $2`,
		platformcrypto.HashToken(token), i.clock.Now(),
	).Scan(&preview.OrgName, &preview.OrgSlug, &preview.Email, &preview.Role, &preview.InvitedBy, &preview.ExpiresAt, &preview.AccountExists)
	if errors.Is(err, pgx.ErrNoRows) {
		return Preview{}, ErrInvalid
	}
	return preview, err
}
