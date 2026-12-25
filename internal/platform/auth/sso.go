package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/oidc"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

const (
	ssoPendingInfo = "supermetry/oidc-pending/v1"
	// SSOCodeTTL is how long the person may take to give the second factor
	// after the provider's step.
	SSOCodeTTL = 5 * time.Minute
	// ssoAnswerTTL is how long a used answer is remembered. It is longer than
	// the login cookie and the pending cookie are valid, with room for clocks
	// that differ.
	ssoAnswerTTL = oidc.LoginTTL + 5*time.Minute
	// ssoPerMinute limits each client in each step. The steps do not share an
	// allowance with each other or with the password: any page can send a
	// browser to the first two.
	ssoPerMinute   = 20
	maxSealedState = 3800 // browsers drop cookies above 4096 bytes
)

// Reasons to refuse a sign-in that the provider approved. Errors of the
// provider's step are *oidc.Error.
var (
	ErrSSOOff = errors.New("no sign-in provider is configured")
	// ErrSSOExpired means that this sign-in ended or was already used.
	ErrSSOExpired = errors.New("the sign-in has expired; start again")
	// ErrSSONoAccount means that nobody here is connected to this person.
	ErrSSONoAccount = errors.New("no account is connected to this person")
	// ErrSSOAccountExists means that an account has this address but is not
	// connected. It is never connected because of the address.
	ErrSSOAccountExists = errors.New("an account with this address exists but is not connected")
	// ErrSSOAccountClosed means a disabled account, or one that must reset its password.
	ErrSSOAccountClosed = errors.New("the account cannot sign in")
	// ErrSSOOtherEmail means that the invitation is for another address.
	ErrSSOOtherEmail = errors.New("the invitation is for another address")
	// ErrSSOInvitation means that the invitation cannot be used.
	ErrSSOInvitation = errors.New("the invitation is invalid or expired")
	// ErrSSOOtherPerson means a confirmation by someone else, or in another session.
	ErrSSOOtherPerson = errors.New("the confirmation is not from the account's own person")
	// ErrSSONotConnected means that the account cannot confirm at the provider.
	ErrSSONotConnected = errors.New("the account does not confirm at the provider")
	// ErrSSONeedsPassword means that the provider does not say when a person
	// signed in, and the account has no second factor to make up for it.
	ErrSSONeedsPassword = errors.New("the provider's sign-in cannot confirm this account; it needs a password")
)

// SSO configures sign-in through a provider.
type SSO struct {
	Provider  *oidc.Provider
	Issuer    string
	Name      string // what people know the provider by
	SecretKey []byte // seals cookies
	Invites   *invites.Invites
	// ProviderMFA says that the provider enforces a second factor.
	ProviderMFA     bool
	SessionLifetime time.Duration
	// PasswordOff closes sign-in with a password, see PasswordSignIn.
	PasswordOff bool
}

type sso struct {
	SSO
	box *platformcrypto.SecretBox
	// passwords is what watchPasswordSignIn saw last.
	passwords struct {
		change sync.Mutex // held while a change is recorded
		seen   atomic.Value
	}
	// Every callback makes a request to the provider with our credentials, also
	// for an invented code.
	starts, invitations, reauths, links, shown, callbacks, codes *platformcrypto.Budget
}

// EnableSSO turns on sign-in through a provider. Call it before serving.
func (a *Auth) EnableSSO(options SSO) error {
	if options.Provider == nil || options.Issuer == "" || options.Invites == nil || options.SessionLifetime <= 0 {
		return errors.New("single sign-on is not completely configured")
	}
	box, err := platformcrypto.NewSecretBox(options.SecretKey, ssoPendingInfo)
	if err != nil {
		return err
	}
	options.SecretKey = nil
	if options.PasswordOff {
		options.Invites.RequireProvider()
	}
	a.sso = &sso{
		SSO: options, box: box,
		starts: platformcrypto.NewBudget(ssoPerMinute), invitations: platformcrypto.NewBudget(ssoPerMinute),
		reauths: platformcrypto.NewBudget(ssoPerMinute), links: platformcrypto.NewBudget(ssoPerMinute), shown: platformcrypto.NewBudget(ssoPerMinute),
		callbacks: platformcrypto.NewBudget(ssoPerMinute), codes: platformcrypto.NewBudget(ssoPerMinute),
	}
	return nil
}

func (a *Auth) SSOEnabled() bool { return a.sso != nil }

// SSOSessionLifetime is when a session opened through the provider ends,
// however active it is.
func (a *Auth) SSOSessionLifetime() time.Duration { return a.sso.SessionLifetime }

// SSOResult is what a finished step leads to. Exactly one of the cookies,
// Confirmed or Connected is set.
type SSOResult struct {
	Purpose oidc.Purpose
	Next    string // a path on this server, or empty
	Session string // a new session
	// Pending is for FinishSSOCode: the account's second factor is missing.
	Pending   string
	Confirmed bool // the current session is confirmed
	Connected bool // the current account is connected
	// Shown comes with Connected and is for ConnectedAddress. It is empty if the
	// provider gave no address.
	Shown string
}

// StartSSO begins a sign-in and returns the provider's address and the login
// cookie. next must be empty or satisfy oidc.LocalPath.
func (a *Auth) StartSSO(ctx context.Context, next string) (location, cookie string, err error) {
	if a.sso == nil {
		return "", "", ErrSSOOff
	}
	return a.startSSO(ctx, a.sso.starts, oidc.StartRequest{Purpose: oidc.PurposeSignIn, Next: next})
}

// StartSSOInvitation begins a sign-in that accepts an invitation, which can
// create an account. The caller must make sure that the person asked for it on
// the invitation's own page.
func (a *Auth) StartSSOInvitation(ctx context.Context, invitation string) (location, cookie string, err error) {
	if a.sso == nil {
		return "", "", ErrSSOOff
	}
	return a.startSSO(ctx, a.sso.invitations, oidc.StartRequest{Purpose: oidc.PurposeSignIn, Invite: invitation})
}

func (a *Auth) startSSO(ctx context.Context, allowance *platformcrypto.Budget, request oidc.StartRequest) (location, cookie string, err error) {
	if !allowance.Take(clientKey(ctx), a.clock.Now()) {
		return "", "", ErrRateLimited
	}
	if err := a.refuseDuringSetup(ctx); err != nil {
		return "", "", err
	}
	return a.sso.Provider.Start(ctx, request)
}

// StartSSOReauth begins a confirmation at the provider for the session of
// WithSession, which must be userID's. Only accounts without a password and
// with an identity at the provider confirm this way: ErrSSONotConnected.
func (a *Auth) StartSSOReauth(ctx context.Context, userID int64, next string) (location, cookie string, err error) {
	if a.sso == nil {
		return "", "", ErrSSOOff
	}
	if !a.sso.reauths.Take(clientKey(ctx), a.clock.Now()) {
		return "", "", ErrRateLimited
	}
	user, err := a.store.UserByID(ctx, userID)
	if err != nil {
		return "", "", err
	}
	_, err = a.store.IdentityForUser(ctx, userID, a.sso.Issuer)
	if errors.Is(err, store.ErrNotFound) || err == nil && user.PasswordSet {
		return "", "", ErrSSONotConnected
	}
	if err != nil {
		return "", "", err
	}
	return a.sso.Provider.Start(ctx, oidc.StartRequest{
		Purpose: oidc.PurposeReauth, Next: next, UserID: userID, SessionHash: platformcrypto.HashToken(sessionFrom(ctx)),
	})
}

// FinishSSO checks the provider's answer and signs the person in, or confirms
// the session of WithSession or connects its account. Each answer is accepted
// once. The result has the purpose and the next page also with an error, when
// the answer belongs to the login cookie.
func (a *Auth) FinishSSO(ctx context.Context, cookie, rawQuery string) (SSOResult, error) {
	if a.sso == nil {
		return SSOResult{}, ErrSSOOff
	}
	now := a.clock.Now()
	// Before the provider is asked anything.
	if !a.sso.callbacks.Take(clientKey(ctx), now) {
		return SSOResult{}, ErrRateLimited
	}
	if err := a.refuseDuringSetup(ctx); err != nil {
		return SSOResult{}, err
	}
	request, identity, err := a.sso.Provider.Finish(ctx, cookie, rawQuery)
	result := SSOResult{Purpose: request.Purpose, Next: request.Next}
	if err != nil {
		return result, err
	}
	first, err := store.UseSignInAnswer(ctx, a.store.Pool, identity.LoginID[:], now.Add(ssoAnswerTTL))
	if err != nil {
		return result, err
	}
	if !first {
		return result, ErrSSOExpired
	}
	switch request.Purpose {
	case oidc.PurposeSignIn:
		return a.finishSSOSignIn(ctx, result, request, identity, now)
	case oidc.PurposeReauth:
		return a.finishSSOReauth(ctx, result, request, identity, now)
	case oidc.PurposeLink:
		return a.finishSSOLink(ctx, result, request, identity)
	}
	return result, ErrSSOExpired
}

// refuseDuringSetup leaves the first account to the setup link.
func (a *Auth) refuseDuringSetup(ctx context.Context) error {
	required, err := a.SetupRequired(ctx)
	if err == nil && required {
		return ErrSetupRequired
	}
	return err
}

func (a *Auth) finishSSOSignIn(ctx context.Context, result SSOResult, request oidc.StartRequest, identity oidc.Identity, now time.Time) (SSOResult, error) {
	user, err := a.store.UserByIdentity(ctx, identity.Issuer, identity.Subject)
	if errors.Is(err, store.ErrNotFound) {
		if request.Invite != "" {
			result.Session, err = a.acceptWithIdentity(ctx, request.Invite, identity, now)
			return result, err
		}
		return result, a.unknownPerson(ctx, identity)
	}
	if err != nil {
		return result, err
	}
	if user.DisabledAt != nil || user.PasswordResetRequired {
		a.auditLoginFailure(user.ID, auditClientKey(ctx))
		return result, ErrSSOAccountClosed
	}
	if request.Invite != "" {
		// Someone with an account accepts an invitation on its page.
		result.Next = "/invite?token=" + url.QueryEscape(request.Invite)
	}
	if user.TOTPEnabled && !a.sso.ProviderMFA {
		result.Pending = a.sso.seal(pending{Purpose: pendingSignIn, UserID: user.ID, Epoch: user.SignInEpoch, Next: result.Next}, now)
		return result, nil
	}
	result.Session, err = a.openSSOSession(ctx, user.ID, user.SignInEpoch, now)
	return result, err
}

// unknownPerson says why nobody is signed in. It tells that an address has an
// account only to someone whose provider verified the address.
func (a *Auth) unknownPerson(ctx context.Context, identity oidc.Identity) error {
	if identity.Email == "" || !identity.EmailVerified {
		return ErrSSONoAccount
	}
	_, err := a.store.UserByEmail(ctx, users.NormalizeEmail(identity.Email))
	switch {
	case err == nil:
		return ErrSSOAccountExists
	case errors.Is(err, pgx.ErrNoRows):
		return ErrSSONoAccount
	}
	return err
}

// acceptWithIdentity creates an account for an invited person, connects it and
// signs the person in. The invitation is the proof, as it is for someone who
// sets a password there; the provider's address only catches a wrong account at
// the provider, so it need not be verified.
func (a *Auth) acceptWithIdentity(ctx context.Context, invitation string, identity oidc.Identity, now time.Time) (string, error) {
	var session, email, name string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		userID, err := a.sso.Invites.AcceptTx(ctx, tx, invitation, func(invited string) (int64, error) {
			if users.NormalizeEmail(identity.Email) != invited {
				return 0, ErrSSOOtherEmail
			}
			var exists bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from users where lower(email)=lower($1) and deleted_at is null)`, invited).Scan(&exists); err != nil {
				return 0, err
			}
			if exists {
				return 0, ErrSSOAccountExists
			}
			if email, name = invited, identity.Name; name == "" {
				name = invited
			}
			return a.users.CreateWithoutPassword(ctx, tx, email, name, now)
		})
		if err != nil {
			return err
		}
		if err := store.CreateIdentity(ctx, tx, userID, identity.Issuer, identity.Subject, now); err != nil {
			return err
		}
		for _, action := range []string{"account.created", "account.sso_linked"} {
			if err := auditUserOrgsWithActor(ctx, tx, userID, &userID, action, ssoMethod); err != nil {
				return err
			}
		}
		session, err = a.createSSOSession(ctx, tx, userID, now)
		return err
	})
	var duplicate *pgconn.PgError
	switch {
	case errors.Is(err, invites.ErrInvalid):
		return "", ErrSSOInvitation
	// Another request created the account or connected the person meanwhile.
	case errors.Is(err, store.ErrIdentityTaken), errors.As(err, &duplicate) && duplicate.Code == "23505":
		return "", ErrSSOAccountExists
	case err != nil:
		return "", err
	}
	mail.SendWelcomeAsync(a.mail, a.baseURL, email, name)
	return session, nil
}

var ssoMethod = map[string]any{"method": store.AuthMethodOIDC}

// openSSOSession completes a sign-in that began at the given epoch.
func (a *Auth) openSSOSession(ctx context.Context, userID, epoch int64, now time.Time) (string, error) {
	var session string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		allowed, err := store.LockForSignIn(ctx, tx, userID, epoch)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrSSOExpired
		}
		session, err = a.createSSOSession(ctx, tx, userID, now)
		return err
	})
	return session, err
}

// createSSOSession opens a session after a sign-in at the provider.
func (a *Auth) createSSOSession(ctx context.Context, tx pgx.Tx, userID int64, now time.Time) (string, error) {
	end := now.Add(a.sso.SessionLifetime)
	session, err := openSession(ctx, tx, store.UserSession{
		UserID: userID, CreatedAt: now, ExpiresAt: end, HardExpiresAt: &end, AuthMethod: store.AuthMethodOIDC,
	})
	if err != nil {
		return "", err
	}
	if err := store.TouchIdentity(ctx, tx, userID, a.sso.Issuer, now); err != nil {
		return "", err
	}
	return session, auditUserOrgsWithActor(ctx, tx, userID, &userID, "auth.login", ssoMethod)
}

// finishSSOReauth records a confirmation. The session and the person must be
// the ones it was started for.
func (a *Auth) finishSSOReauth(ctx context.Context, result SSOResult, request oidc.StartRequest, identity oidc.Identity, now time.Time) (SSOResult, error) {
	cookie := sessionFrom(ctx)
	hash := platformcrypto.HashToken(cookie)
	if own, err := a.ownSession(ctx, request); err != nil {
		return result, err
	} else if !own {
		return result, ErrSSOOtherPerson
	}
	user, err := a.store.UserByIdentity(ctx, identity.Issuer, identity.Subject)
	if errors.Is(err, store.ErrNotFound) || err == nil && user.ID != request.UserID {
		return result, ErrSSOOtherPerson
	}
	if err != nil {
		return result, err
	}
	if user.PasswordSet {
		return result, ErrSSONotConnected
	}
	confirmedAt := identity.AuthTime
	if confirmedAt.IsZero() {
		// The provider does not say whether it asked the person. Whoever has
		// only the session cookie does not get here, but someone at an unlocked
		// browser does. So this counts only together with the second factor. It
		// must not allow to set one up either: that would be the stranger's own.
		if !user.TOTPEnabled {
			return result, ErrSSONeedsPassword
		}
		confirmedAt, err = now, ErrTOTPRequired
	} else {
		err = a.ConfirmByProvider(ctx, user.ID, cookie, confirmedAt, "")
	}
	if errors.Is(err, ErrTOTPRequired) {
		result.Pending = a.sso.seal(pending{
			Purpose: pendingReauth, UserID: user.ID, SessionHash: hash, ConfirmedAt: confirmedAt, Next: result.Next,
		}, now)
		return result, nil
	}
	result.Confirmed = err == nil
	return result, err
}

// FinishSSOCode completes a sign-in or a confirmation whose second factor was
// missing. A wrong code is ErrInvalid and can be tried again.
func (a *Auth) FinishSSOCode(ctx context.Context, cookie, code string) (SSOResult, error) {
	if a.sso == nil {
		return SSOResult{}, ErrSSOOff
	}
	now := a.clock.Now()
	if !a.sso.codes.Take(clientKey(ctx), now) {
		return SSOResult{}, ErrRateLimited
	}
	p, ok := a.sso.open(cookie, now, SSOCodeTTL)
	if !ok || p.Purpose != pendingSignIn && p.Purpose != pendingReauth {
		return SSOResult{}, ErrSSOExpired
	}
	result := SSOResult{Purpose: oidc.PurposeSignIn, Next: p.Next}
	if p.Purpose == pendingReauth {
		result.Purpose = oidc.PurposeReauth
	}
	if code == "" {
		return result, ErrTOTPRequired
	}
	// Whatever happened since the provider's step counts.
	user, err := a.store.UserByID(ctx, p.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, ErrSSOExpired
	}
	if err != nil {
		return result, err
	}
	_, err = a.store.IdentityForUser(ctx, user.ID, a.sso.Issuer)
	if errors.Is(err, store.ErrNotFound) || err == nil && !user.TOTPEnabled {
		return result, ErrSSOExpired
	}
	if err != nil {
		return result, err
	}
	if user.DisabledAt != nil || user.PasswordResetRequired {
		return result, ErrSSOAccountClosed
	}
	if p.Purpose == pendingReauth {
		if subtle.ConstantTimeCompare(platformcrypto.HashToken(sessionFrom(ctx)), p.SessionHash) != 1 {
			return result, ErrSSOOtherPerson
		}
		if _, ok, err := a.session(ctx, sessionFrom(ctx), false); err != nil {
			return result, err
		} else if !ok {
			return result, ErrSSOExpired
		}
		if err := a.usePending(ctx, p, now, func() error {
			return a.ConfirmByProvider(ctx, user.ID, sessionFrom(ctx), p.ConfirmedAt, code)
		}); err != nil {
			return result, err
		}
		result.Confirmed = true
		return result, nil
	}
	if p.Epoch != user.SignInEpoch {
		return result, ErrSSOExpired // signed out everywhere since
	}
	if err := a.usePending(ctx, p, now, func() error {
		err := a.checkSecondFactor(ctx, user, code)
		if errors.Is(err, ErrInvalid) || errors.Is(err, ErrTOTPSecretUnreadable) { // the second one also for a wrong recovery code
			a.auditLoginFailure(user.ID, auditClientKey(ctx))
		}
		return err
	}); err != nil {
		return result, err
	}
	result.Session, err = a.openSSOSession(ctx, user.ID, p.Epoch, now)
	return result, err
}
