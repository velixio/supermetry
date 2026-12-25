package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

// passwordlessSession creates an account without a password and a session for
// it, as a sign-in through a provider would. confirmed is when the person last
// signed in at the provider for this session; zero for never.
func passwordlessSession(t *testing.T, env accountEnv, email string, confirmed time.Time) (int64, string) {
	t.Helper()
	userID := createPasswordless(t, env, email)
	return userID, openSession(t, env, store.UserSession{UserID: userID, AuthMethod: store.AuthMethodOIDC}, confirmed)
}

func openSession(t *testing.T, env accountEnv, session store.UserSession, confirmed time.Time) string {
	t.Helper()
	cookie, hash := platformcrypto.NewToken("")
	session.IDHash, session.CreatedAt, session.ExpiresAt = hash, env.clock.Now(), env.clock.Now().Add(time.Hour)
	if session.ImpersonatedBy != 0 {
		session.HardExpiresAt = &session.ExpiresAt
	}
	if err := store.CreateSession(ctx, env.store.Pool, session); err != nil {
		t.Fatal(err)
	}
	if !confirmed.IsZero() {
		stampAt(t, env, cookie, confirmed)
	}
	return cookie
}

// stampAt writes any time, also one that the service would refuse.
func stampAt(t *testing.T, env accountEnv, cookie string, at time.Time) {
	t.Helper()
	if _, err := env.store.Pool.Exec(ctx, `update user_sessions set reauth_at=$2 where id_hash=$1`, platformcrypto.HashToken(cookie), at); err != nil {
		t.Fatal(err)
	}
}

func TestPasswordlessConfirmationNeedsAFreshSignInOnThisSession(t *testing.T) {
	env := newAccountEnv(t)
	now := env.clock.Now()
	userID, unconfirmed := passwordlessSession(t, env, "sso@example.test", time.Time{})
	session := func(s store.UserSession, confirmed time.Time) string {
		s.UserID, s.AuthMethod = max(s.UserID, 0), store.AuthMethodOIDC
		if s.UserID == 0 {
			s.UserID = userID
		}
		return openSession(t, env, s, confirmed)
	}
	other := createPasswordless(t, env, "other@example.test")
	for i, tt := range []struct {
		name, cookie string
		want         error
	}{
		{"no session", "", auth.ErrReauthRequired},
		{"unknown session", "no-such-session", auth.ErrReauthRequired},
		// Signing in is not a confirmation: created_at does not count.
		{"new session, never confirmed", unconfirmed, auth.ErrReauthRequired},
		{"confirmed just now", session(store.UserSession{}, now), nil},
		{"at the end of the window", session(store.UserSession{}, now.Add(time.Second-auth.StepUpWindow)), nil},
		{"after the window", session(store.UserSession{}, now.Add(-auth.StepUpWindow)), auth.ErrReauthRequired},
		{"session of another account", session(store.UserSession{UserID: other}, now), auth.ErrReauthRequired},
		{"session of an administrator", session(store.UserSession{ImpersonatedBy: other}, now), auth.ErrReauthRequired},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Each case is its own client, so that no budget runs out.
			ctx := auth.WithSession(auth.WithClientKey(ctx, string(rune('a'+i))), tt.cookie)
			for _, password := range []string{"", "pw-123456789"} {
				if err := env.a.VerifySensitiveAction(ctx, userID, password, ""); !errors.Is(err, tt.want) {
					t.Errorf("password %q: %v, want %v", password, err, tt.want)
				}
			}
		})
	}
}

// A confirmed session must not stand in for the password of an account that
// has one.
func TestConfirmedSessionDoesNotReplaceAPassword(t *testing.T) {
	env := newAccountEnv(t)
	userID, err := env.users.Create(ctx, "user@example.test", "User", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	cookie := openSession(t, env, store.UserSession{UserID: userID}, env.clock.Now())
	confirmed := auth.WithSession(ctx, cookie)
	for name, call := range map[string]func(context.Context) error{
		"sensitive action": func(ctx context.Context) error { return env.a.VerifySensitiveAction(ctx, userID, "", "") },
		"email change":     func(ctx context.Context) error { return env.a.StartEmailChange(ctx, userID, "new@example.test", "") },
		"password change": func(ctx context.Context) error {
			return env.a.ChangePassword(ctx, userID, "", "pw-987654321", cookie)
		},
		"deletion": func(ctx context.Context) error { return env.a.DeleteAccount(ctx, userID, "", "") },
		"reauth":   func(ctx context.Context) error { return env.a.Reauthenticate(ctx, userID, cookie, "", "") },
	} {
		if err := call(auth.WithClientKey(confirmed, name)); !errors.Is(err, auth.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

// enrollPasswordless turns two-factor authentication on for a passwordless
// account with a confirmed session, and returns the setup URL.
func enrollPasswordless(t *testing.T, env accountEnv, userID int64, cookie string) string {
	t.Helper()
	setupURL, _, err := env.a.EnrollTOTP(auth.WithSession(ctx, cookie), userID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.ConfirmTOTP(auth.WithSession(ctx, cookie), userID, codeFor(t, setupURL, env.clock.Now())); err != nil {
		t.Fatal(err)
	}
	return setupURL
}

// The second factor is asked for once, when the provider's confirmation is
// recorded, and then covers everything that needs a recent confirmation.
func TestProviderConfirmationNeedsTheSecondFactor(t *testing.T) {
	env := newAccountEnv(t)
	userID, cookie := passwordlessSession(t, env, "sso@example.test", env.clock.Now())
	session := auth.WithSession(ctx, cookie)
	setupURL := enrollPasswordless(t, env, userID, cookie)
	env.clock.Advance(auth.StepUpWindow)
	expectClosed := func(step string) {
		t.Helper()
		if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
			t.Fatalf("%s: recent authentication: %v", step, err)
		}
		// A code alone, per action, is not a confirmation either.
		if err := env.a.VerifySensitiveAction(auth.WithClientKey(session, step), userID, "", codeFor(t, setupURL, env.clock.Now())); !errors.Is(err, auth.ErrReauthRequired) {
			t.Fatalf("%s: sensitive action: %v", step, err)
		}
	}
	expectClosed("expired")
	for code, want := range map[string]error{"": auth.ErrTOTPRequired, "000000": auth.ErrInvalid} {
		if err := env.a.ConfirmByProvider(auth.WithClientKey(ctx, "code"+code), userID, cookie, env.clock.Now(), code); !errors.Is(err, want) {
			t.Fatalf("code %q: %v, want %v", code, err, want)
		}
		expectClosed("code " + code)
	}
	session = auth.WithClientKey(session, "home")
	if err := env.a.ConfirmByProvider(session, userID, cookie, env.clock.Now(), codeFor(t, setupURL, env.clock.Now())); err != nil {
		t.Fatal(err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	if err := env.a.VerifySensitiveAction(session, userID, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := env.a.DeleteAccount(session, userID, "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestProviderConfirmationTimeAndSession(t *testing.T) {
	env := newAccountEnv(t)
	now := env.clock.Now()
	userID, own := passwordlessSession(t, env, "sso@example.test", time.Time{})
	other := createPasswordless(t, env, "other@example.test")
	oidc := func(s store.UserSession) string {
		s.AuthMethod = store.AuthMethodOIDC
		return openSession(t, env, s, time.Time{})
	}
	for i, tt := range []struct {
		name, cookie string
		at, stamped  time.Time // zero stamped: refused
	}{
		{"now", own, now, now},
		{"earlier", own, now.Add(-time.Minute), now.Add(-time.Minute)},
		{"a little ahead", own, now.Add(time.Minute), now},
		{"far ahead", own, now.Add(time.Minute + time.Second), time.Time{}},
		{"too old", own, now.Add(-auth.StepUpWindow), time.Time{}},
		{"no session", "", now, time.Time{}},
		{"session of another account", oidc(store.UserSession{UserID: other}), now, time.Time{}},
		{"session of an administrator", oidc(store.UserSession{UserID: userID, ImpersonatedBy: other}), now, time.Time{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hash := platformcrypto.HashToken(tt.cookie)
			if _, err := env.store.Pool.Exec(ctx, `update user_sessions set reauth_at=null`); err != nil {
				t.Fatal(err)
			}
			err := env.a.ConfirmByProvider(auth.WithClientKey(ctx, string(rune('a'+i))), userID, tt.cookie, tt.at, "")
			if tt.stamped.IsZero() {
				if !errors.Is(err, auth.ErrReauthRequired) {
					t.Fatalf("err = %v, want ErrReauthRequired", err)
				}
				var stamped int
				if err := env.store.Pool.QueryRow(ctx, `select count(*) from user_sessions where reauth_at is not null`).Scan(&stamped); err != nil || stamped != 0 {
					t.Fatalf("%d sessions stamped, err=%v", stamped, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if at, err := env.store.SessionReauthAt(ctx, hash); err != nil || !at.Equal(tt.stamped) {
				t.Fatalf("stamped %v, err=%v, want %v", at, err, tt.stamped)
			}
		})
	}
}

// A provider may sign someone in without asking for anything, so opening a
// session that way is no recent authentication.
func TestOnlyAPasswordSignInCountsAsRecent(t *testing.T) {
	env := newAccountEnv(t)
	userID := createPasswordless(t, env, "sso@example.test")
	for method, want := range map[string]error{store.AuthMethodPassword: nil, store.AuthMethodOIDC: auth.ErrReauthRequired} {
		cookie := openSession(t, env, store.UserSession{UserID: userID, AuthMethod: method}, time.Time{})
		if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", method, err, want)
		}
	}
}

func TestStampFromTheFutureIsNotRecent(t *testing.T) {
	env := newAccountEnv(t)
	now := env.clock.Now()
	for ahead, want := range map[time.Duration]error{time.Minute: nil, time.Minute + time.Second: auth.ErrReauthRequired} {
		userID, cookie := passwordlessSession(t, env, ahead.String()+"@example.test", now.Add(ahead))
		if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, want) {
			t.Errorf("recent authentication, %v ahead: %v, want %v", ahead, err, want)
		}
		if err := env.a.VerifySensitiveAction(auth.WithSession(ctx, cookie), userID, "", ""); !errors.Is(err, want) {
			t.Errorf("sensitive action, %v ahead: %v, want %v", ahead, err, want)
		}
	}
}

// Only the provider can extend the window. If a request could, one sign-in
// there would last for as long as the browser keeps asking.
func TestPasswordlessReauthenticateNeverExtendsTheWindow(t *testing.T) {
	env := newAccountEnv(t)
	userID, cookie := passwordlessSession(t, env, "sso@example.test", env.clock.Now())
	confirmed := auth.WithSession(ctx, cookie)
	env.clock.Advance(auth.StepUpWindow - time.Second)
	if err := env.a.Reauthenticate(confirmed, userID, cookie, "", ""); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatalf("reauthenticate: %v, want ErrReauthRequired", err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); err != nil {
		t.Fatalf("inside the window: %v", err)
	}
	env.clock.Advance(time.Second)
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatalf("after the window: %v", err)
	}
}

func TestPasswordlessConfirmationIsRateLimited(t *testing.T) {
	env := newAccountEnv(t)
	userID, cookie := passwordlessSession(t, env, "sso@example.test", env.clock.Now())
	client := auth.WithSession(auth.WithClientKey(ctx, "client"), cookie)
	for range 20 {
		if err := env.a.VerifySensitiveAction(client, userID, "", ""); errors.Is(err, auth.ErrRateLimited) {
			return
		} else if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("never limited")
}

func TestPasswordlessAccountSetsAFirstPassword(t *testing.T) {
	env := newAccountEnv(t)
	userID, cookie := passwordlessSession(t, env, "sso@example.test", time.Time{})
	if err := env.a.ChangePassword(ctx, userID, "", "pw-123456789", cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatalf("without a confirmation: %v", err)
	}
	expectPasswordSet(t, env, userID, false)
	stampAt(t, env, cookie, env.clock.Now())
	// A browser may fill the current-password field; it means nothing here.
	if err := env.a.ChangePassword(ctx, userID, "pw-123456789", "pw-123456789", cookie); err != nil {
		t.Fatal(err)
	}
	expectPasswordSet(t, env, userID, true)
	// From now on the password is needed, confirmed session or not.
	if err := env.a.ChangePassword(ctx, userID, "", "pw-987654321", cookie); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("second change without the password: %v", err)
	}
	if _, err := env.a.Login(ctx, "sso@example.test", "pw-123456789", "", "x"); err != nil {
		t.Fatal(err)
	}
}

// A confirmation from before two-factor authentication was turned on does not
// include it. The session in which the code was given keeps its own.
func TestTurningTwoFactorOnEndsOtherConfirmations(t *testing.T) {
	env := newAccountEnv(t)
	userID, here := passwordlessSession(t, env, "sso@example.test", env.clock.Now())
	there := openSession(t, env, store.UserSession{UserID: userID, AuthMethod: store.AuthMethodOIDC}, env.clock.Now())
	_, stranger := passwordlessSession(t, env, "other@example.test", env.clock.Now())
	enrollPasswordless(t, env, userID, here)
	for name, tt := range map[string]struct {
		cookie string
		want   error
	}{
		"this session": {here, nil}, "other session": {there, auth.ErrReauthRequired}, "other account": {stranger, nil},
	} {
		if err := env.a.RequireRecentAuth(ctx, tt.cookie); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", name, err, tt.want)
		}
	}
}

// The factors can change between the check and the stamp.
func TestStampNeedsTheFactorsThatWereChecked(t *testing.T) {
	env := newAccountEnv(t)
	now := env.clock.Now()
	for name, change := range map[string]string{
		"two-factor on": `update users set totp_enabled=true,totp_secret_enc='x' where id=$1`,
		"password set":  `update users set password_set=true where id=$1`,
		"deleted":       `update users set deleted_at=now() where id=$1`,
	} {
		t.Run(name, func(t *testing.T) {
			userID, cookie := passwordlessSession(t, env, name[:3]+"@example.test", time.Time{})
			checked, err := env.store.UserByID(ctx, userID)
			if err != nil {
				t.Fatal(err)
			}
			// The change is under way, and the stamp has to wait for it.
			tx, err := env.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, change, userID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- env.store.StampSessionReauth(ctx, checked, platformcrypto.HashToken(cookie), now, now)
			}()
			select {
			case err := <-done:
				t.Fatalf("the stamp did not wait: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("stamp: %v, want ErrNotFound", err)
			}
			if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
				t.Fatalf("recent authentication: %v", err)
			}
		})
	}
}

func TestProviderConfirmationIsForAccountsWithoutAPassword(t *testing.T) {
	env := newAccountEnv(t)
	userID, err := env.users.Create(ctx, "user@example.test", "User", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	cookie := openSession(t, env, store.UserSession{UserID: userID, AuthMethod: store.AuthMethodOIDC}, time.Time{})
	if err := env.a.ConfirmByProvider(ctx, userID, cookie, env.clock.Now(), ""); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("confirm: %v, want ErrInvalid", err)
	}
	if err := env.a.RequireRecentAuth(ctx, cookie); !errors.Is(err, auth.ErrReauthRequired) {
		t.Fatalf("recent authentication: %v", err)
	}
}

func TestProviderConfirmationNeverMovesBack(t *testing.T) {
	env := newAccountEnv(t)
	now := env.clock.Now()
	userID, cookie := passwordlessSession(t, env, "sso@example.test", time.Time{})
	for i, tt := range []struct{ before, at, want time.Duration }{
		{-time.Minute, -3 * time.Minute, -time.Minute}, // an older answer arrives later
		{-3 * time.Minute, -time.Minute, -time.Minute},
		{time.Hour, -time.Minute, -time.Minute}, // a stamp from a wrong clock must not stay in the way
	} {
		stampAt(t, env, cookie, now.Add(tt.before))
		if err := env.a.ConfirmByProvider(auth.WithClientKey(ctx, string(rune('a'+i))), userID, cookie, now.Add(tt.at), ""); err != nil {
			t.Fatal(err)
		}
		if at, err := env.store.SessionReauthAt(ctx, platformcrypto.HashToken(cookie)); err != nil || !at.Equal(now.Add(tt.want)) {
			t.Errorf("%+v: stamped %v, err=%v", tt, at.Sub(now), err)
		}
	}
}

func TestProviderConfirmationReportsDatabaseErrors(t *testing.T) {
	env := newAccountEnv(t)
	userID, cookie := passwordlessSession(t, env, "sso@example.test", time.Time{})
	if _, err := env.store.Pool.Exec(ctx, `alter table user_sessions rename to user_sessions_gone`); err != nil {
		t.Fatal(err)
	}
	err := env.a.ConfirmByProvider(ctx, userID, cookie, env.clock.Now(), "")
	if err == nil || errors.Is(err, auth.ErrReauthRequired) || errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("err = %v, want the database error", err)
	}
}

// Asking for the code and giving it is one confirmation, so all three attempts
// of an account and client remain for typing mistakes.
func TestProviderConfirmationWithACodeCostsOneAttempt(t *testing.T) {
	env := newAccountEnv(t)
	userID, cookie := passwordlessSession(t, env, "sso@example.test", env.clock.Now())
	setupURL := enrollPasswordless(t, env, userID, cookie)
	env.clock.Advance(time.Minute)
	client := auth.WithClientKey(ctx, "client")
	for i, code := range []string{"000000", "000001", codeFor(t, setupURL, env.clock.Now())} {
		if err := env.a.ConfirmByProvider(client, userID, cookie, env.clock.Now(), ""); !errors.Is(err, auth.ErrTOTPRequired) {
			t.Fatalf("attempt %d without a code: %v", i, err)
		}
		want := auth.ErrInvalid
		if i == 2 {
			want = nil
		}
		if err := env.a.ConfirmByProvider(client, userID, cookie, env.clock.Now(), code); !errors.Is(err, want) {
			t.Fatalf("attempt %d: %v, want %v", i, err, want)
		}
	}
}
