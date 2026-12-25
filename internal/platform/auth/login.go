// Package auth provides password, TOTP, reset, setup, and session
// authentication for platform users.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

var (
	ErrInvalid               = errors.New("invalid credentials")
	ErrTOTPRequired          = errors.New("TOTP code required")
	ErrPasswordResetRequired = errors.New("password reset required")
	ErrRateLimited           = errors.New("too many authentication attempts")
	ErrSMTPRequired          = errors.New("email change requires SMTP")
	ErrLastOwner             = errors.New("account is the last owner of an organization")
)

// SecondFactorLockedError is an ErrRateLimited that knows when the second
// factor of the account can be tried again. It is returned only after the
// password was verified, so it tells nothing to a caller without it.
type SecondFactorLockedError struct{ RetryAfter time.Duration }

func (e *SecondFactorLockedError) Error() string { return "second factor is locked" }

func (e *SecondFactorLockedError) Unwrap() error { return ErrRateLimited }

const CookieName = "supermetry_session"

const loginClientHashPurpose = "supermetry/auth-login-client/v1"

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

type Option func(*Auth)

type PolicySource interface {
	RequiresTwoFactorSetup(context.Context, int64, time.Time) (setupRequired bool, graceExpired bool, err error)
}

func WithClock(clock Clock) Option {
	return func(a *Auth) { a.clock = clock }
}

// WithAuditSecret configures the server secret used to pseudonymize client
// identifiers in failed-login audit entries.
func WithAuditSecret(secret []byte) Option {
	return func(a *Auth) { a.auditSecret = append([]byte(nil), secret...) }
}

// WithLoginAttemptCapacity overrides the in-memory login budget. It is
// intended for isolated test harnesses; production callers should use the
// security defaults.
func WithLoginAttemptCapacity(capacity int) Option {
	return func(a *Auth) { a.limits.setLoginCapacity(capacity) }
}

func WithPolicySource(policy PolicySource) Option {
	return func(a *Auth) { a.policy = policy }
}

type Auth struct {
	store            *store.Store
	users            *users.Users
	mail             mail.Sender
	box              *platformcrypto.SecretBox
	baseURL          string
	clock            Clock
	limits           *loginLimiter
	totpLimits       *secondFactorLimiter
	sso              *sso // nil when no provider is configured
	enrollmentLimits *secondFactorLimiter
	resetClients     *platformcrypto.Budget
	resetUsers       *platformcrypto.Budget
	policy           PolicySource
	mailQueue        *mailQueue

	auditMu                sync.Mutex
	auditWG                sync.WaitGroup
	auditClosed            bool
	auditSecret            []byte
	writeLoginFailureAudit func(context.Context, int64, string) error
	writeTOTPLockoutAudit  func(context.Context, int64) error
}

// dummyPHC is checked when no account matches, so that an unknown email costs
// the same, and can be busy in the same way, as a known one.
var dummyPHC = platformcrypto.UnusablePasswordHash()

func New(s *store.Store, sender mail.Sender, box *platformcrypto.SecretBox, baseURL string, options ...Option) *Auth {
	a := &Auth{
		store:            s,
		users:            users.New(s),
		mail:             sender,
		box:              box,
		baseURL:          strings.TrimRight(baseURL, "/"),
		clock:            realClock{},
		limits:           newLoginLimiter(),
		totpLimits:       newSecondFactorLimiter(secondFactorMaxFailures, secondFactorWindow, secondFactorLockout),
		enrollmentLimits: newSecondFactorLimiter(secondFactorMaxFailures, secondFactorWindow, enrollmentLockout),
		resetClients:     platformcrypto.NewBudget(resetConfirmClientAttempts),
		resetUsers:       platformcrypto.NewBudget(resetConfirmUserAttempts),
		mailQueue:        newMailQueue(),
	}
	for _, option := range options {
		option(a)
	}
	if len(a.auditSecret) == 0 {
		a.auditSecret = make([]byte, 32)
		if _, err := rand.Read(a.auditSecret); err != nil {
			panic("initialize login audit secret: " + err.Error())
		}
	}
	a.writeLoginFailureAudit = func(ctx context.Context, userID int64, clientHash string) error {
		return a.store.Tx(ctx, func(tx pgx.Tx) error {
			return auditUserOrgsWithActor(ctx, tx, userID, nil, "auth.login_failed", map[string]any{
				"client_hash": clientHash,
			})
		})
	}
	a.writeTOTPLockoutAudit = func(ctx context.Context, userID int64) error {
		return a.store.Tx(ctx, func(tx pgx.Tx) error {
			return auditUserOrgsWithActor(ctx, tx, userID, nil, "auth.totp_locked", nil)
		})
	}
	return a
}

func (a *Auth) Login(ctx context.Context, email, password, totpCode, deviceLabel string) (string, error) {
	now := a.clock.Now()
	normalizedEmail := users.NormalizeEmail(email)
	if !a.limits.allow(normalizedEmail, clientKey(ctx), now) {
		return "", ErrRateLimited
	}
	state, err := a.watchPasswordSignIn(ctx)
	if err != nil {
		return "", err
	}
	if state == PasswordSignInOff {
		return "", ErrPasswordSignInOff
	}
	user, err := a.store.UserByEmail(ctx, normalizedEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := platformcrypto.VerifyPassword(ctx, dummyPHC, password); errors.Is(err, platformcrypto.ErrPasswordBusy) {
			return "", err
		}
		return "", ErrInvalid
	}
	if err != nil {
		return "", err
	}
	valid, err := platformcrypto.VerifyPassword(ctx, user.PasswordHash, password)
	if errors.Is(err, platformcrypto.ErrPasswordBusy) {
		return "", err
	}
	if err != nil || !valid {
		a.auditLoginFailure(user.ID, auditClientKey(ctx))
		return "", ErrInvalid
	}
	if user.DisabledAt != nil {
		return "", ErrInvalid
	}
	if err := a.allowPasswordSession(ctx, user.IsAdmin); err != nil {
		return "", err
	}
	if user.PasswordResetRequired {
		return "", ErrPasswordResetRequired
	}
	if a.policy != nil && !user.TOTPEnabled {
		if _, _, err := a.policy.RequiresTwoFactorSetup(ctx, user.ID, now); err != nil {
			return "", err
		}
	}
	if user.TOTPEnabled {
		if totpCode == "" {
			// The browser asks for the code next and sends the password again.
			// Together they are one sign-in and cost one attempt.
			a.limits.refundPair(normalizedEmail, clientKey(ctx))
			return "", ErrTOTPRequired
		}
		valid, err := a.validSecondFactor(ctx, user, totpCode, now)
		if errors.Is(err, ErrTOTPSecretUnreadable) { // a wrong recovery code ends here too
			a.auditLoginFailure(user.ID, auditClientKey(ctx))
		}
		if err != nil {
			return "", err
		}
		if !valid {
			a.auditLoginFailure(user.ID, auditClientKey(ctx))
			return "", ErrInvalid
		}
	}

	var plain string
	err = a.store.Tx(ctx, func(tx pgx.Tx) error {
		// The password was checked against what the account was before. A new
		// password or signing out everywhere since then ends this sign-in too.
		allowed, err := store.LockForSignIn(ctx, tx, user.ID, user.SignInEpoch)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrInvalid
		}
		plain, err = a.createPasswordSession(ctx, tx, user.ID, deviceLabel, now)
		if err != nil {
			return err
		}
		return writeUserAudits(ctx, tx, user.ID, "auth.login")
	})
	if err != nil {
		return "", err
	}
	return plain, nil
}

func (a *Auth) auditLoginFailure(userID int64, client string) {
	clientHash := hashLoginClient(a.auditSecret, client)
	a.auditAsync("write failed-login audit", func(ctx context.Context) error {
		return a.writeLoginFailureAudit(ctx, userID, clientHash)
	})
}

func (a *Auth) auditTOTPLockout(userID int64) {
	a.auditAsync("write TOTP-lockout audit", func(ctx context.Context) error {
		return a.writeTOTPLockoutAudit(ctx, userID)
	})
}

func (a *Auth) auditAsync(logMessage string, write func(context.Context) error) {
	a.auditMu.Lock()
	if a.auditClosed {
		a.auditMu.Unlock()
		return
	}
	a.auditWG.Add(1)
	a.auditMu.Unlock()
	go func() {
		defer a.auditWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := write(ctx)
		if err != nil {
			slog.ErrorContext(ctx, logMessage, "error", err)
		}
	}()
}

func hashLoginClient(secret []byte, client string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(loginClientHashPurpose + "\x00" + client))
	return hex.EncodeToString(mac.Sum(nil))
}

// Shutdown stops accepting new asynchronous audit writes and waits until all
// in-flight writes finish or ctx expires. StopMail does the same for emails.
func (a *Auth) Shutdown(ctx context.Context) error {
	a.auditMu.Lock()
	a.auditClosed = true
	a.auditMu.Unlock()
	done := make(chan struct{})
	go func() {
		a.auditWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// StopMail takes no more emails. Each waiting one gets a last try, until ctx ends.
func (a *Auth) StopMail(ctx context.Context) { a.mailQueue.close(ctx) }

// createPasswordSession opens a session after a password sign-in. While password
// sign-in is off it ends when one opened through the provider would, because it
// is only a way in for the time without a connected administrator.
func (a *Auth) createPasswordSession(ctx context.Context, db store.DBTX, userID int64, deviceLabel string, now time.Time) (string, error) {
	session := store.UserSession{
		UserID:      userID,
		CreatedAt:   now,
		ExpiresAt:   now.Add(90 * 24 * time.Hour),
		DeviceLabel: sanitizeDeviceLabel(deviceLabel),
	}
	if a.passwordOff() {
		session.ExpiresAt = now.Add(a.sso.SessionLifetime)
		session.HardExpiresAt = &session.ExpiresAt
	}
	return openSession(ctx, db, session)
}

// openSession stores a session with a new token, which it returns, and what is
// known about the client. It takes the place of the session of WithSession, the
// one this browser had: nobody could end that one any more once its cookie is
// replaced, and a page that still shows the person before must not get an answer
// with it. Sessions of other browsers stay.
func openSession(ctx context.Context, db store.DBTX, session store.UserSession) (string, error) {
	plain, hash := platformcrypto.NewToken("")
	metadata, _ := ctx.Value(sessionMetadataKey{}).(SessionMetadata)
	session.IDHash = hash
	session.IPAddress, session.CountryCode, session.Browser = metadata.IPAddress, metadata.CountryCode, metadata.Browser
	if err := store.CreateSession(ctx, db, session); err != nil {
		return "", err
	}
	if previous := sessionFrom(ctx); previous != "" {
		if _, err := db.Exec(ctx, `delete from user_sessions where id_hash=$1`, platformcrypto.HashToken(previous)); err != nil {
			return "", err
		}
	}
	if _, err := db.Exec(ctx, `update users set last_login_at=$2 where id=$1`, session.UserID, session.CreatedAt); err != nil {
		return "", err
	}
	return plain, nil
}

func sanitizeDeviceLabel(label string) string {
	label = strings.ToValidUTF8(strings.TrimSpace(label), "")
	if len(label) > 200 {
		label = label[:200]
		for !utf8.ValidString(label) {
			label = label[:len(label)-1]
		}
	}
	return label
}
