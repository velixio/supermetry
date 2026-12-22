package auth_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
)

const limit2FAEmail = "limit2fa@example.test"

// signIn2FA returns a sign-in function for an account with two-factor
// authentication, and its current code. The clock stands still, so that no
// budget refills.
func signIn2FA(t *testing.T) (env accountEnv, login func(client, password, code string) error, code func() string) {
	t.Helper()
	env = newAccountEnv(t)
	_, setupURL, _ := enrollTestTOTP(t, env, limit2FAEmail)
	env.clock.Advance(5 * time.Minute)
	return env, func(client, password, code string) error {
			_, err := env.a.Login(auth.WithClientKey(ctx, client), limit2FAEmail, password, code, "x")
			return err
		}, func() string {
			return codeFor(t, setupURL, env.clock.Now())
		}
}

func TestTwoFactorSignInIsOneAttempt(t *testing.T) {
	_, login, code := signIn2FA(t)
	const password = "pw-123456789"
	for i, step := range []struct {
		password, code string
		want           error
	}{
		{password, "", auth.ErrTOTPRequired},
		{password, "000000", auth.ErrInvalid}, // mistyped code: 1
		{"pw-12345678", "", auth.ErrInvalid},  // mistyped password: 2
		{password, "", auth.ErrTOTPRequired},
		{password, code(), nil}, // 3
	} {
		if err := login("home", step.password, step.code); !errors.Is(err, step.want) {
			t.Fatalf("step %d: %v, want %v", i+1, err, step.want)
		}
	}
	if err := login("home", password, ""); !errors.Is(err, auth.ErrRateLimited) {
		t.Fatalf("after three attempts: %v, want ErrRateLimited", err)
	}
}

// Password-only requests in between must not buy a single extra guess.
func TestPasswordOnlyRequestsAddNoGuesses(t *testing.T) {
	for _, guess := range []struct{ name, password, code string }{
		{"password", "wrong-password", ""},
		{"password with a code", "wrong-password", "000000"},
		{"code", "pw-123456789", "000000"},
	} {
		t.Run(guess.name, func(t *testing.T) {
			_, login, _ := signIn2FA(t)
			guesses := 0
			for range 6 {
				_ = login("attacker", "pw-123456789", "")
				err := login("attacker", guess.password, guess.code)
				if errors.Is(err, auth.ErrInvalid) {
					guesses++
				} else if !errors.Is(err, auth.ErrRateLimited) {
					t.Fatal(err)
				}
			}
			if guesses != 3 {
				t.Fatalf("%d guesses, want 3", guesses)
			}
			// With no attempt left, a right password looks like a wrong one.
			for _, password := range []string{"pw-123456789", "wrong-password"} {
				if err := login("attacker", password, ""); !errors.Is(err, auth.ErrRateLimited) {
					t.Errorf("%q with no attempt left: %v", password, err)
				}
			}
		})
	}
}

// Someone who knows the password but not the code still cannot repeat the
// request without limit: each one costs a password hash.
func TestPasswordOnlyRequestsKeepTheOuterLimits(t *testing.T) {
	t.Run("client", func(t *testing.T) {
		_, login, _ := signIn2FA(t)
		hashed := 0
		defer platformcrypto.HookPasswordHashing(func() { hashed++ })()
		for range 40 {
			_ = login("attacker", "pw-123456789", "")
		}
		if hashed != 20 {
			t.Fatalf("%d password hashes from one client, want 20", hashed)
		}
	})
	t.Run("account", func(t *testing.T) {
		_, login, _ := signIn2FA(t)
		hashed := 0
		defer platformcrypto.HookPasswordHashing(func() { hashed++ })()
		for i := range 60 {
			_ = login(fmt.Sprintf("attacker-%d", i%6), "pw-123456789", "")
		}
		if hashed != 30 {
			t.Fatalf("%d password hashes for one account, want 30", hashed)
		}
	})
	t.Run("no client key", func(t *testing.T) {
		_, login, _ := signIn2FA(t)
		allowed := 0
		for range 10 {
			if errors.Is(login("", "pw-123456789", ""), auth.ErrTOTPRequired) {
				allowed++
			}
		}
		if allowed != 5 {
			t.Fatalf("%d attempts without a client key, want 5", allowed)
		}
	})
}

func TestPasswordOnlyRequestsDoNotResetTheSecondFactorLock(t *testing.T) {
	_, login, code := signIn2FA(t)
	const password = "pw-123456789"
	for i := range 5 {
		client := fmt.Sprintf("attacker-%d", i)
		if err := login(client, password, ""); !errors.Is(err, auth.ErrTOTPRequired) {
			t.Fatal(err)
		}
		if err := login(client, password, "000000"); !errors.Is(err, auth.ErrInvalid) {
			t.Fatal(err)
		}
	}
	var locked *auth.SecondFactorLockedError
	if err := login("fresh", password, code()); !errors.As(err, &locked) {
		t.Fatalf("after five wrong codes: %v, want the second factor locked", err)
	}
}
