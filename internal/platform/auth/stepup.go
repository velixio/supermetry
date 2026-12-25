package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

// StepUpWindow is how long a sign-in or re-authentication keeps sensitive
// actions (creating or rolling an API key, changing roles, exporting data,
// deleting a site or organization) available without asking again.
const StepUpWindow = 10 * time.Minute

// reauthClockSkew is how far ahead the clock of another server may be. A
// confirmation later than that is not believed: it would stay recent for longer
// than StepUpWindow.
const reauthClockSkew = time.Minute

// ErrReauthRequired means the session has not proved the user's identity
// within StepUpWindow.
var ErrReauthRequired = errors.New("recent authentication required")

type sessionContextKey struct{}

// WithSession attaches the caller's session cookie, by which an account without
// a password confirms its identity.
func WithSession(ctx context.Context, cookieValue string) context.Context {
	return context.WithValue(ctx, sessionContextKey{}, cookieValue)
}

func sessionFrom(ctx context.Context) string {
	cookieValue, _ := ctx.Value(sessionContextKey{}).(string)
	return cookieValue
}

// proof is what a caller offers to show it is the account's owner.
type proof struct {
	password string
	session  string // session cookie; empty when the session must not count
}

// confirmIdentity checks a call admitted by allowAccountCheck. An account with a
// password must give it: ErrInvalid when it is wrong, ErrPasswordBusy when it
// could not be checked. The caller then checks the second factor. Without a
// password, the person must have confirmed their identity in this session within
// StepUpWindow, otherwise ErrReauthRequired; ConfirmByProvider asked for the
// second factor then.
func (a *Auth) confirmIdentity(ctx context.Context, user store.User, p proof) error {
	if user.PasswordSet {
		return checkAccountPassword(ctx, user, p.password)
	}
	at, err := store.SessionConfirmedAt(ctx, a.store.Pool, platformcrypto.HashToken(p.session), user.ID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrReauthRequired
	}
	if err != nil {
		return err
	}
	if !a.recent(at) {
		return ErrReauthRequired
	}
	return nil
}

func (a *Auth) recent(at time.Time) bool {
	age := a.clock.Now().Sub(at)
	return age >= -reauthClockSkew && age < StepUpWindow
}

// ConfirmByProvider stamps the session of an account without a password after
// the person signed in again at the provider at the given time. The caller must
// have checked that the provider's subject is the one connected to this user.
//
// The stamp stands for every factor of the account, so an account with a second
// factor needs its code here: ErrTOTPRequired without one. It returns ErrInvalid
// for an account with a password, which confirms with that, and
// ErrReauthRequired when the sign-in is not recent, the session is not one of
// the user's own, or the account's factors changed meanwhile.
func (a *Auth) ConfirmByProvider(ctx context.Context, userID int64, cookieValue string, at time.Time, code string) error {
	if !a.allowAccountCheck(ctx, userID) {
		return ErrRateLimited
	}
	user, err := a.store.UserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && user.PasswordSet {
		return ErrInvalid
	}
	if err != nil {
		return err
	}
	hash := platformcrypto.HashToken(cookieValue)
	session, err := a.store.SessionByHash(ctx, hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err != nil || session.UserID != userID || session.ImpersonatedBy != 0 || !a.recent(at) {
		return ErrReauthRequired
	}
	if err := a.checkSecondFactor(ctx, user, code); err != nil {
		if errors.Is(err, ErrTOTPRequired) {
			// The person gives the code next: together one confirmation.
			a.limits.refundPair(userLimitKey(userID), clientKey(ctx))
		}
		return err
	}
	now := a.clock.Now()
	if at.After(now) {
		at = now
	}
	err = a.store.StampSessionReauth(ctx, user, hash, at, now)
	if errors.Is(err, store.ErrNotFound) {
		return ErrReauthRequired
	}
	return err
}

// Reauthenticate checks the password (and the second factor, when enabled) of
// the session's own user and stamps the session. An account without a password
// always gets ErrReauthRequired: an earlier confirmation must not extend itself.
func (a *Auth) Reauthenticate(ctx context.Context, userID int64, cookieValue, password, code string) error {
	if cookieValue == "" {
		return ErrInvalid
	}
	user, err := a.verifySensitiveAction(ctx, userID, proof{password: password}, code)
	if err != nil {
		return err
	}
	now := a.clock.Now()
	err = a.store.StampSessionReauth(ctx, user, platformcrypto.HashToken(cookieValue), now, now)
	if errors.Is(err, store.ErrNotFound) {
		return ErrInvalid
	}
	return err
}

// RequireRecentAuth returns ErrReauthRequired unless the session signed in or
// re-authenticated within StepUpWindow. Any other error means that this could
// not be checked; the action must not proceed then either.
func (a *Auth) RequireRecentAuth(ctx context.Context, cookieValue string) error {
	if cookieValue == "" {
		return ErrReauthRequired
	}
	at, err := a.store.SessionReauthAt(ctx, platformcrypto.HashToken(cookieValue))
	if errors.Is(err, store.ErrNotFound) {
		return ErrReauthRequired
	}
	if err != nil {
		return err
	}
	if !a.recent(at) {
		return ErrReauthRequired
	}
	return nil
}
