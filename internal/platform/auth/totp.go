package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

const recoveryCodeCount = 10

// ErrTOTPSecretUnreadable means that no authenticator code can be checked,
// whatever the user enters. It is for the server log; it holds no user data.
var ErrTOTPSecretUnreadable = errors.New("the stored two-factor secret cannot be decrypted, SUPERMETRY_SECRET_KEY may have changed")

func (a *Auth) EnrollTOTP(ctx context.Context, userID int64, password, code string) (string, []string, error) {
	if err := a.VerifySensitiveAction(ctx, userID, password, code); err != nil {
		return "", nil, err
	}
	user, err := a.store.UserByID(ctx, userID)
	if err != nil {
		return "", nil, err
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "Supermetry",
		AccountName: user.Email,
		Period:      30,
		SecretSize:  20,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", nil, fmt.Errorf("generate TOTP secret: %w", err)
	}

	recovery := make([]string, recoveryCodeCount)
	hashes := make([][]byte, recoveryCodeCount)
	for i := range recovery {
		recovery[i], hashes[i] = platformcrypto.NewToken("")
	}
	if err := a.store.SetPendingTOTPEnrollment(ctx, userID, a.box.Seal([]byte(key.Secret())), hashes); err != nil {
		return "", nil, err
	}
	return key.URL(), recovery, nil
}

// ConfirmTOTP turns two-factor authentication on. Confirmations in the user's
// other sessions did not include the new factor, so they end; the session of
// WithSession keeps its own, because the code was given there.
func (a *Auth) ConfirmTOTP(ctx context.Context, userID int64, code string) error {
	now := a.clock.Now()
	attempt, allowed := a.enrollmentLimits.begin(userID, now)
	if !allowed {
		return ErrRateLimited
	}
	user, err := a.accountUser(ctx, userID)
	if err != nil {
		a.enrollmentLimits.abandon(attempt)
		return err
	}
	step, valid, err := a.validTOTPStep(user.TOTPPendingSecretEnc, code, now)
	if err != nil || !valid {
		a.enrollmentLimits.failed(attempt, now)
		if errors.Is(err, ErrTOTPSecretUnreadable) {
			return err
		}
		return ErrInvalid
	}
	var enabled bool
	err = a.store.Tx(ctx, func(tx pgx.Tx) error {
		var activateErr error
		enabled, activateErr = store.ActivatePendingTOTP(ctx, tx, userID, step, user.TOTPPendingSecretEnc)
		if activateErr != nil || !enabled {
			return activateErr
		}
		if err := store.ClearOtherReauth(ctx, tx, userID, platformcrypto.HashToken(sessionFrom(ctx))); err != nil {
			return err
		}
		return auditUserOrgs(ctx, tx, userID, "2fa.enabled")
	})
	if err != nil {
		a.enrollmentLimits.abandon(attempt)
		return err
	}
	if !enabled {
		a.enrollmentLimits.failed(attempt, now)
		return ErrInvalid
	}
	a.enrollmentLimits.succeeded(attempt)
	return nil
}

// validSecondFactor checks an authenticator or recovery code. Callers verify
// the password first: the error tells how long a locked factor stays locked.
// With a secret that cannot be decrypted, recovery codes still work and any
// other code is ErrTOTPSecretUnreadable, which counts as a failed attempt.
func (a *Auth) validSecondFactor(ctx context.Context, user store.User, code string, now time.Time) (bool, error) {
	attempt, allowed := a.totpLimits.begin(user.ID, now)
	if !allowed {
		if wait := a.totpLimits.lockedFor(user.ID, now); wait > 0 {
			return false, &SecondFactorLockedError{RetryAfter: wait}
		}
		return false, ErrRateLimited
	}
	step, valid, err := a.validTOTPStep(user.TOTPSecretEnc, code, now)
	if err == nil && valid {
		accepted, acceptErr := store.AcceptTOTPStep(ctx, a.store.Pool, user.ID, step)
		if acceptErr != nil {
			a.totpLimits.abandon(attempt)
			return false, acceptErr
		}
		if accepted {
			a.totpLimits.succeeded(attempt)
			return true, nil
		}
	}

	// Recovery codes hold only capital letters and digits, so case tells nothing.
	hash := platformcrypto.HashToken(strings.ToUpper(code))
	for _, candidate := range user.TOTPRecovery {
		if subtle.ConstantTimeCompare(hash, candidate) == 1 {
			accepted, consumeErr := a.store.ConsumeRecoveryCode(ctx, user.ID, hash)
			if consumeErr != nil {
				a.totpLimits.abandon(attempt)
				return false, consumeErr
			}
			if accepted {
				a.totpLimits.succeeded(attempt)
				return true, nil
			}
			break
		}
	}
	if a.totpLimits.failed(attempt, now) {
		a.auditTOTPLockout(user.ID)
	}
	if errors.Is(err, ErrTOTPSecretUnreadable) {
		return false, err
	}
	return false, nil
}

// VerifySensitiveAction re-authenticates a user for a destructive or
// credential-changing operation. A successful TOTP is consumed, so callers
// cannot replay the same time step for another sensitive action. An account
// without a password is confirmed by the session of WithSession instead, and
// gets ErrReauthRequired when that is not recent enough.
func (a *Auth) VerifySensitiveAction(ctx context.Context, userID int64, password, code string) error {
	_, err := a.verifySensitiveAction(ctx, userID, proof{password: password, session: sessionFrom(ctx)}, code)
	return err
}

// verifySensitiveAction also returns the account as it was checked.
func (a *Auth) verifySensitiveAction(ctx context.Context, userID int64, p proof, code string) (store.User, error) {
	if !a.allowAccountCheck(ctx, userID) {
		return store.User{}, ErrRateLimited
	}
	user, err := a.accountUser(ctx, userID)
	if err != nil {
		return store.User{}, err
	}
	if err := a.confirmIdentity(ctx, user, p); err != nil {
		return store.User{}, err
	}
	if !user.PasswordSet {
		return user, nil // confirmIdentity covered every factor
	}
	return user, a.checkSecondFactor(ctx, user, code)
}

// checkSecondFactor asks for the code of an account that has two-factor
// authentication, and accepts any other account.
func (a *Auth) checkSecondFactor(ctx context.Context, user store.User, code string) error {
	if !user.TOTPEnabled {
		return nil
	}
	if code == "" {
		return ErrTOTPRequired
	}
	valid, err := a.validSecondFactor(ctx, user, code, a.clock.Now())
	if err != nil {
		return err
	}
	if !valid {
		return ErrInvalid
	}
	return nil
}

func (a *Auth) DisableTOTP(ctx context.Context, userID int64, password, code string) error {
	if err := a.VerifySensitiveAction(ctx, userID, password, code); err != nil {
		return err
	}
	return a.store.Tx(ctx, func(tx pgx.Tx) error {
		disabled, err := store.DisableTOTP(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !disabled {
			return ErrInvalid
		}
		return auditUserOrgs(ctx, tx, userID, "2fa.disabled")
	})
}

func (a *Auth) RegenerateTOTPRecoveryCodes(ctx context.Context, userID int64, password, code string) ([]string, error) {
	if err := a.VerifySensitiveAction(ctx, userID, password, code); err != nil {
		return nil, err
	}
	recovery := make([]string, recoveryCodeCount)
	hashes := make([][]byte, recoveryCodeCount)
	for i := range recovery {
		recovery[i], hashes[i] = platformcrypto.NewToken("")
	}
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		replaced, err := store.ReplaceTOTPRecovery(ctx, tx, userID, hashes)
		if err != nil {
			return err
		}
		if !replaced {
			return ErrInvalid
		}
		return auditUserOrgs(ctx, tx, userID, "2fa.recovery_regenerated")
	})
	if err != nil {
		return nil, err
	}
	return recovery, nil
}

func (a *Auth) validTOTPStep(encryptedSecret []byte, code string, now time.Time) (int64, bool, error) {
	if len(encryptedSecret) == 0 {
		return 0, false, errors.New("TOTP is not enrolled")
	}
	secret, err := a.box.Open(encryptedSecret)
	if err != nil {
		return 0, false, fmt.Errorf("%w: %w", ErrTOTPSecretUnreadable, err)
	}
	for _, offset := range []int64{-1, 0, 1} {
		candidate := now.Add(time.Duration(offset) * 30 * time.Second)
		valid, err := totp.ValidateCustom(code, string(secret), candidate, totp.ValidateOpts{
			Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil {
			return 0, false, err
		}
		if valid {
			return candidate.Unix() / 30, true, nil
		}
	}
	return 0, false, nil
}

func (a *Auth) validTOTP(encryptedSecret []byte, code string, now time.Time) (bool, error) {
	_, valid, err := a.validTOTPStep(encryptedSecret, code, now)
	return valid, err
}
