package auth_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/auth"
)

func TestStepUpWindowAndReauthenticate(t *testing.T) {
	env := newAuth(t)
	userID := createUser(t, env, "step@example.test", "pw-123456789")
	cookie, err := env.a.Login(ctx, "step@example.test", "pw-123456789", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); err != nil {
		t.Fatalf("a fresh sign-in counts as recent: %v", err)
	}
	if err := env.a.RequireRecentAuth(ctx, ""); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatalf("no session: %v", err)
	}
	env.clock.Advance(auth.StepUpWindow - time.Second)
	if err := env.a.RequireRecentAuth(ctx, cookie); err != nil {
		t.Fatalf("inside the window: %v", err)
	}
	env.clock.Advance(2 * time.Second)
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatalf("stale session: %v", err)
	}
	if err := env.a.Reauthenticate(ctx, userID, cookie, "wrong-password-1", ""); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("wrong password: %v", err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatal("a failed re-authentication must not stamp the session")
	}
	if err := env.a.Reauthenticate(ctx, userID, cookie, "pw-123456789", ""); err != nil {
		t.Fatal(err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); err != nil {
		t.Fatalf("after re-authentication: %v", err)
	}
	env.clock.Advance(auth.StepUpWindow + time.Second)
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatal("the stamp must expire")
	}
	// A different session of the same user is not affected by the stamp.
	other, err := env.a.Login(ctx, "step@example.test", "pw-123456789", "", "y")
	if err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(auth.StepUpWindow + time.Second)
	if err := env.a.Reauthenticate(ctx, userID, other, "pw-123456789", ""); err != nil {
		t.Fatal(err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatal("re-authentication is per session")
	}
}

func TestReauthenticateNeedsSecondFactor(t *testing.T) {
	env := newAuth(t)
	userID := createUser(t, env, "tf@example.test", "pw-123456789")
	cookie, err := env.a.Login(ctx, "tf@example.test", "pw-123456789", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	setupURL, _, err := env.a.EnrollTOTP(ctx, userID, "pw-123456789", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.ConfirmTOTP(ctx, userID, codeFor(t, setupURL, env.clock.Now())); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(auth.StepUpWindow + time.Minute)
	if err := env.a.Reauthenticate(ctx, userID, cookie, "pw-123456789", ""); !errors.Is(err, auth.ErrTOTPRequired) {
		t.Fatalf("missing code: %v", err)
	}
	if err := env.a.Reauthenticate(ctx, userID, cookie, "pw-123456789", "000000"); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("wrong code: %v", err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatal("not stamped without a valid code")
	}
	if err := env.a.Reauthenticate(ctx, userID, cookie, "pw-123456789", codeFor(t, setupURL, env.clock.Now())); err != nil {
		t.Fatal(err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); err != nil {
		t.Fatal(err)
	}
}

// A check that could not be made is neither a wrong entry nor a stale session.
func TestAccountChecksKeepLookupErrors(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "pw-123456789")
	checks := func(userID int64) map[string]error {
		return map[string]error{
			"confirm":  env.a.ConfirmTOTP(ctx, userID, "123456"),
			"verify":   env.a.VerifySensitiveAction(ctx, userID, "pw-123456789", ""),
			"email":    env.a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"),
			"password": env.a.ChangePassword(ctx, userID, "pw-123456789", "pw-987654321", "session"),
			"delete":   env.a.DeleteAccount(ctx, userID, "pw-123456789", ""),
		}
	}
	for name, err := range checks(userID + 1) {
		if !errors.Is(err, auth.ErrInvalid) {
			t.Errorf("%s for a user that does not exist: %v", name, err)
		}
	}
	env.store.Pool.Close()
	failed := checks(userID)
	failed["step-up"] = env.a.RequireRecentAuth(ctx, "cookie")
	for name, err := range failed {
		if err == nil || !strings.Contains(err.Error(), "closed pool") {
			t.Errorf("%s with a failed lookup: %v", name, err)
		}
	}
}
