package auth

import (
	"context"
	"crypto/subtle"
	"errors"

	"github.com/jackc/pgx/v5"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/oidc"
	"supermetry/internal/platform/store"
)

var (
	// ErrSSOConnected means that the account already has a person at the provider.
	ErrSSOConnected = store.ErrIdentityExists
	// ErrSSOTaken means that the person is connected to another account.
	ErrSSOTaken = store.ErrIdentityTaken
	// ErrSSOLastSignIn refuses to disconnect an account without a password.
	ErrSSOLastSignIn = errors.New("the account has no password, so this is its only way to sign in")
)

// SSOConnected reports whether an account is connected to a person at the
// provider, or nil when no provider is configured.
func (a *Auth) SSOConnected(ctx context.Context, userID int64) (*bool, error) {
	if a.sso == nil {
		return nil, nil
	}
	_, err := a.store.IdentityForUser(ctx, userID, a.sso.Issuer)
	connected := err == nil
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return &connected, err
}

// RequireConfirmation returns ErrReauthRequired unless the person confirmed who
// they are, with every factor of the account, in the session of WithSession and
// within StepUpWindow. Unlike for RequireRecentAuth, signing in is not enough.
func (a *Auth) RequireConfirmation(ctx context.Context, userID int64) error {
	return a.confirmed(ctx, a.store.Pool, userID)
}

func (a *Auth) confirmed(ctx context.Context, db store.DBTX, userID int64) error {
	at, err := store.SessionConfirmedAt(ctx, db, platformcrypto.HashToken(sessionFrom(ctx)), userID)
	if errors.Is(err, store.ErrNotFound) || err == nil && !a.recent(at) {
		return ErrReauthRequired
	}
	return err
}

// StartSSOLink begins connecting userID's account to a person at the provider,
// in the session of WithSession. It needs a confirmation (RequireConfirmation):
// whoever is connected can sign in from then on.
func (a *Auth) StartSSOLink(ctx context.Context, userID int64, next string) (location, cookie string, err error) {
	if a.sso == nil {
		return "", "", ErrSSOOff
	}
	if !a.sso.links.Take(clientKey(ctx), a.clock.Now()) {
		return "", "", ErrRateLimited
	}
	if err := a.RequireConfirmation(ctx, userID); err != nil {
		return "", "", err
	}
	connected, err := a.SSOConnected(ctx, userID)
	if err != nil {
		return "", "", err
	}
	if *connected {
		return "", "", ErrSSOConnected
	}
	return a.sso.Provider.Start(ctx, oidc.StartRequest{
		Purpose: oidc.PurposeLink, Next: next, UserID: userID, SessionHash: platformcrypto.HashToken(sessionFrom(ctx)),
	})
}

// ownSession reports whether the session of WithSession is the one a visit to
// the provider was started in, and is still its user's own.
func (a *Auth) ownSession(ctx context.Context, request oidc.StartRequest) (bool, error) {
	session, ok, err := a.session(ctx, sessionFrom(ctx), false)
	return ok && session.UserID == request.UserID && session.ImpersonatedBy == 0 &&
		subtle.ConstantTimeCompare(platformcrypto.HashToken(sessionFrom(ctx)), request.SessionHash) == 1, err
}

// finishSSOLink connects the account. Everything is checked again: the visit to
// the provider can take minutes.
func (a *Auth) finishSSOLink(ctx context.Context, result SSOResult, request oidc.StartRequest, identity oidc.Identity) (SSOResult, error) {
	if own, err := a.ownSession(ctx, request); err != nil {
		return result, err
	} else if !own {
		return result, ErrSSOOtherPerson
	}
	now := a.clock.Now()
	var email string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		account, err := lockAccount(ctx, tx, request.UserID)
		if err != nil {
			return err
		}
		if account.closed {
			return ErrSSOAccountClosed
		}
		email = account.email
		if err := a.confirmed(ctx, tx, request.UserID); err != nil {
			return err
		}
		if err := store.CreateIdentity(ctx, tx, request.UserID, identity.Issuer, identity.Subject, now); err != nil {
			return err
		}
		if err := a.replacePasswordSessions(ctx, tx, request.UserID, request.SessionHash); err != nil {
			return err
		}
		return auditUserOrgsWithActor(ctx, tx, request.UserID, &request.UserID, "account.sso_linked", ssoMethod)
	})
	if err != nil {
		return result, err
	}
	mail.SendAsync(a.mail, email, mail.SignInConnected(a.baseURL, a.sso.Name, now, !a.passwordOff()))
	result.Connected = true
	if identity.Email != "" {
		result.Shown = a.sso.seal(pending{Purpose: pendingShown, UserID: request.UserID, SessionHash: request.SessionHash, Email: identity.Email}, now)
	}
	return result, nil
}

// ConnectedAddress returns the address that the person just connected has at
// the provider, so that they notice a wrong account there. cookie is
// SSOResult.Shown. It works once, in the session of WithSession that connected
// the account; otherwise the result is ErrSSOExpired.
func (a *Auth) ConnectedAddress(ctx context.Context, userID int64, cookie string) (string, error) {
	if a.sso == nil {
		return "", ErrSSOOff
	}
	now := a.clock.Now()
	if !a.sso.shown.Take(clientKey(ctx), now) {
		return "", ErrRateLimited
	}
	p, ok := a.sso.open(cookie, now, SSOCodeTTL)
	if !ok || p.Purpose != pendingShown || p.UserID != userID {
		return "", ErrSSOExpired
	}
	if own, err := a.ownSession(ctx, oidc.StartRequest{UserID: p.UserID, SessionHash: p.SessionHash}); err != nil {
		return "", err
	} else if !own {
		return "", ErrSSOExpired
	}
	if err := a.usePending(ctx, p, now, func() error { return nil }); err != nil {
		return "", err
	}
	return p.Email, nil
}

// DisconnectSSO removes the connection of userID's own account, which must have
// a password, and needs a confirmation in the session of WithSession. It ends
// the account's other sessions that were opened through the provider.
func (a *Auth) DisconnectSSO(ctx context.Context, userID int64) error {
	if a.sso == nil {
		return ErrSSOOff
	}
	var email string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		if email, err = a.disconnectSSO(ctx, tx, userID, platformcrypto.HashToken(sessionFrom(ctx))); err != nil {
			return err
		}
		if err := a.confirmed(ctx, tx, userID); err != nil {
			return err
		}
		return auditUserOrgsWithActor(ctx, tx, userID, &userID, "account.sso_unlinked", ssoMethod)
	})
	if err != nil {
		return err
	}
	mail.SendAsync(a.mail, email, mail.SignInDisconnected(a.baseURL, a.sso.Name, a.clock.Now(), false))
	return nil
}

// DisconnectSSOByAdmin removes the connection of someone else's account. allow
// checks the administrator and writes the audit entry in the same transaction.
func (a *Auth) DisconnectSSOByAdmin(ctx context.Context, userID int64, allow func(context.Context, pgx.Tx) error) error {
	if a.sso == nil {
		return ErrSSOOff
	}
	var email string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		err := allow(ctx, tx)
		if err == nil {
			email, err = a.disconnectSSO(ctx, tx, userID, nil)
		}
		return err
	})
	if err != nil {
		return err
	}
	mail.SendAsync(a.mail, email, mail.SignInDisconnected(a.baseURL, a.sso.Name, a.clock.Now(), true))
	return nil
}

// disconnectSSO deletes the identity, the sessions opened through it except the
// one with the hash keep, and sign-ins under way. It returns the address of the
// account.
func (a *Auth) disconnectSSO(ctx context.Context, tx pgx.Tx, userID int64, keep []byte) (string, error) {
	if a.passwordOff() {
		return "", ErrPasswordSignInOff
	}
	account, err := lockAccount(ctx, tx, userID)
	if err != nil {
		return "", err
	}
	connected, err := store.DeleteIdentity(ctx, tx, userID, a.sso.Issuer)
	if err != nil {
		return "", err
	}
	if !connected {
		return "", ErrSSONotConnected
	}
	// An identity at another issuer is no other way in: only the configured
	// provider signs anyone in.
	if !account.passwordSet {
		return "", ErrSSOLastSignIn
	}
	if _, err := tx.Exec(ctx, `update users set sign_in_epoch=sign_in_epoch+1 where id=$1`, userID); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `delete from user_sessions where user_id=$1 and auth_method=$2 and id_hash is distinct from $3`,
		userID, store.AuthMethodOIDC, keep)
	return account.email, err
}

type lockedAccount struct {
	email               string
	passwordSet, closed bool
}

// lockAccount keeps the account's factors, and with store.LockForSignIn its
// sign-ins, as they are until tx ends.
func lockAccount(ctx context.Context, tx pgx.Tx, userID int64) (lockedAccount, error) {
	var account lockedAccount
	err := tx.QueryRow(ctx, `
		select email,password_set,disabled_at is not null or password_reset_required
		from users where id=$1 and deleted_at is null and not is_system for no key update`, userID).
		Scan(&account.email, &account.passwordSet, &account.closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return account, store.ErrNotFound
	}
	return account, err
}
