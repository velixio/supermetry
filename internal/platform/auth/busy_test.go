package auth_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

// whileBusy runs fn with every password hash and check failing as busy.
func whileBusy(fn func()) {
	restore := platformcrypto.SaturatePasswordHashing()
	defer restore()
	fn()
}

func wantBusy(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, platformcrypto.ErrPasswordBusy) {
		t.Fatalf("%s error = %v, want ErrPasswordBusy", what, err)
	}
}

func auditCount(t *testing.T, data *store.Store, action string) int {
	t.Helper()
	var count int
	if err := data.Pool.QueryRow(ctx, `select count(*) from audit_log where action=$1`, action).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestBusyLoginIsNotAFailedLogin(t *testing.T) {
	env := newAuth(t)
	userID := createUser(t, env, "known@example.test", "pw-123456789")
	addOwnerMembership(t, env, userID)
	client := auth.WithClientKey(ctx, "client")

	whileBusy(func() {
		for range 2 {
			_, known := env.a.Login(client, "known@example.test", "wrong", "", "")
			_, unknown := env.a.Login(client, "unknown@example.test", "wrong", "", "")
			wantBusy(t, "known email", known)
			wantBusy(t, "unknown email", unknown)
			if known.Error() != unknown.Error() {
				t.Fatalf("known=%q unknown=%q, want the same", known, unknown)
			}
		}
	})
	if _, err := env.a.Login(client, "known@example.test", "pw-123456789", "", ""); err != nil {
		t.Fatalf("login after busy attempts = %v", err)
	}
	if err := env.a.Shutdown(ctx); err != nil { // Waits for audit writes.
		t.Fatal(err)
	}
	if got := auditCount(t, env.store, "auth.login_failed"); got != 0 {
		t.Fatalf("failed-login audit entries = %d, want 0", got)
	}
}

func TestBusyAccountChecksDoNotTouchTheSecondFactor(t *testing.T) {
	env := newAccountEnv(t)
	userID, setupURL, recovery := enrollTestTOTP(t, env, "totp-busy@example.test")
	env.clock.Advance(time.Minute) // Refill the budget spent by enrollment.
	const email, password = "totp-busy@example.test", "pw-123456789"

	whileBusy(func() {
		// Second factors lock after 5 failures. A minute passes between rounds, so
		// that only a wrongly recorded failure could refuse the later checks.
		for i := range 6 {
			calls := 0
			client := func() context.Context {
				calls++
				return auth.WithClientKey(ctx, fmt.Sprintf("client-%d-%d", i, calls))
			}
			env.clock.Advance(time.Minute)
			code := codeFor(t, setupURL, env.clock.Now())
			_, err := env.a.Login(client(), email, password, "000000", "")
			wantBusy(t, "login", err)
			wantBusy(t, "sensitive action", env.a.VerifySensitiveAction(client(), userID, password, code))
			_, _, err = env.a.EnrollTOTP(client(), userID, password, code)
			wantBusy(t, "enroll TOTP", err)
			wantBusy(t, "disable TOTP", env.a.DisableTOTP(client(), userID, password, code))
			_, err = env.a.RegenerateTOTPRecoveryCodes(client(), userID, password, code)
			wantBusy(t, "recovery codes", err)
			wantBusy(t, "reauthenticate", env.a.Reauthenticate(client(), userID, "cookie", password, code))
			wantBusy(t, "change password", env.a.ChangePassword(client(), userID, password, "new-password-1", "cookie"))
			wantBusy(t, "delete account", env.a.DeleteAccount(client(), userID, password, recovery[0]))
		}
	})

	// The last code is still unused and nothing is locked.
	client, code := auth.WithClientKey(ctx, "client"), codeFor(t, setupURL, env.clock.Now())
	if err := env.a.VerifySensitiveAction(client, userID, password, code); err != nil {
		t.Fatalf("check after busy attempts = %v", err)
	}
	if _, err := env.a.Login(client, email, password, recovery[0], ""); err != nil {
		t.Fatalf("recovery code after busy attempts = %v", err)
	}
	if err := env.a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"auth.login_failed", "auth.totp_locked", "account.password_changed", "account.deleted", "2fa.disabled"} {
		if got := auditCount(t, env.store, action); got != 0 {
			t.Fatalf("%s audit entries = %d, want 0", action, got)
		}
	}
}

func TestBusySignupResetAndSetupCanBeRetried(t *testing.T) {
	env := newAuth(t)
	client := auth.WithClientKey(ctx, "client")

	setupURL, ok := env.a.SetupURL(ctx)
	if !ok {
		t.Fatal("no setup URL")
	}
	parsed, err := url.Parse(setupURL)
	if err != nil {
		t.Fatal(err)
	}
	setup := func() error {
		_, _, err := env.a.CompleteSetup(ctx, parsed.Query().Get("token"), "root@example.test", "Root", "pw-123456789", "Acme")
		return err
	}
	whileBusy(func() { wantBusy(t, "setup", setup()) })
	if err := setup(); err != nil {
		t.Fatalf("setup after busy = %v", err)
	}

	link, err := env.a.StartReset(client, "root@example.test")
	if err != nil {
		t.Fatal(err)
	}
	token, _, _ := strings.Cut(link[strings.LastIndex(link, "/")+1:], "?")
	whileBusy(func() { wantBusy(t, "reset", env.a.FinishReset(ctx, token, "new-password-1")) })
	if err := env.a.FinishReset(ctx, token, "new-password-1"); err != nil {
		t.Fatalf("reset after busy = %v", err)
	}

	signup := func() error {
		_, err := env.a.Signup(client, "new@example.test", "New", "pw-123456789", "New org", "")
		return err
	}
	whileBusy(func() {
		wantBusy(t, "signup", signup())
	})
	if err := signup(); err != nil {
		t.Fatalf("signup after busy = %v", err)
	}
}
