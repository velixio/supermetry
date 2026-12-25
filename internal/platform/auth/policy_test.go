package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"supermetry/internal/platform/admin"
	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
)

func TestLoginAndSessionRefreshEnforceAccountStateAndTwoFactorPolicy(t *testing.T) {
	env := newAuth(t)
	actorID := createUser(t, env, "admin@example.test", "pw-123456789")
	memberID := createUser(t, env, "member@example.test", "pw-123456789")
	if _, err := env.store.Pool.Exec(ctx, `update users set is_admin=true,totp_secret_enc='x',totp_enabled=true where id=$1`, actorID); err != nil {
		t.Fatal(err)
	}
	adminService := admin.New(env.store)
	if err := adminService.UpdateTwoFactorPolicy(ctx, actorID, admin.TwoFactorPolicy{Scope: admin.ScopeEveryone, GraceDays: 0}); err != nil {
		t.Fatal(err)
	}
	box, err := platformcrypto.NewSecretBox(testSecretKey, "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	service := auth.New(env.store, disabledMail{}, box, "https://supermetry.example", auth.WithClock(env.clock), auth.WithPolicySource(adminService))

	token, err := service.Login(ctx, "member@example.test", "pw-123456789", "", "browser")
	if err != nil {
		t.Fatal(err)
	}
	normal := httptest.NewRequest(http.MethodGet, "/api/private/sites", nil)
	if _, ok, _ := service.SessionForRequest(normal, token); ok {
		t.Fatal("unenrolled policy user received a normal session")
	}
	enrollment := httptest.NewRequest(http.MethodPost, "/api/private/me/totp", nil)
	if _, ok, _ := service.SessionForRequest(enrollment, token); !ok {
		t.Fatal("unenrolled policy user could not reach the enrollment recovery path")
	}
	if err := adminService.SetExemption(ctx, actorID, memberID, "temporary recovery", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := service.SessionForRequest(normal, token); !ok {
		t.Fatal("exempt user remained blocked on session refresh")
	}

	disabled := true
	if err := adminService.UpdateUser(ctx, actorID, memberID, admin.UserPatch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := service.SessionForRequest(enrollment, token); ok {
		t.Fatal("disabled user retained a session")
	}
	if _, err := service.Login(ctx, "member@example.test", "pw-123456789", "", "browser"); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("disabled login error = %v, want ErrInvalid", err)
	}
}

func TestForcedPasswordResetBlocksLogin(t *testing.T) {
	env := newAuth(t)
	userID := createUser(t, env, "reset-required@example.test", "pw-123456789")
	if _, err := env.store.Pool.Exec(ctx, `update users set password_reset_required=true where id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.a.Login(ctx, "reset-required@example.test", "pw-123456789", "", "browser"); !errors.Is(err, auth.ErrPasswordResetRequired) {
		t.Fatalf("login error = %v, want ErrPasswordResetRequired", err)
	}
}

// A user the two-factor policy requires to set up a second factor signs in the
// normal way after a reset: no session is issued from the link alone.
func TestFinishResetSignInSkipsUsersWhoMustSetUpTwoFactor(t *testing.T) {
	env := newAuth(t)
	actorID := createUser(t, env, "admin@example.test", "pw-123456789")
	memberID := createUser(t, env, "member@example.test", "pw-123456789")
	if _, err := env.store.Pool.Exec(ctx, `update users set is_admin=true,totp_secret_enc='x',totp_enabled=true where id=$1`, actorID); err != nil {
		t.Fatal(err)
	}
	adminService := admin.New(env.store)
	if err := adminService.UpdateTwoFactorPolicy(ctx, actorID, admin.TwoFactorPolicy{Scope: admin.ScopeEveryone, GraceDays: 7}); err != nil {
		t.Fatal(err)
	}
	box, err := platformcrypto.NewSecretBox(testSecretKey, "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	service := auth.New(env.store, disabledMail{}, box, "https://supermetry.example", auth.WithClock(env.clock), auth.WithPolicySource(adminService))
	link, err := service.StartReset(ctx, "member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	session, err := service.FinishResetSignIn(ctx, tokenFrom(t, link), "new-password-1", "browser")
	if err != nil {
		t.Fatal(err)
	}
	if session != "" {
		t.Fatal("a session was issued to a user who must set up two-factor")
	}
	sessions, err := service.Sessions(ctx, memberID)
	if err != nil || len(sessions) != 0 {
		t.Fatalf("sessions = %v, %v", sessions, err)
	}
	if _, err := service.Login(ctx, "member@example.test", "new-password-1", "", "browser"); err != nil {
		t.Fatalf("normal login after the reset: %v", err)
	}
}

// policyFunc runs between the check of the password and the new session.
type policyFunc func()

func (f policyFunc) RequiresTwoFactorSetup(context.Context, int64, time.Time) (bool, bool, error) {
	f()
	return false, false, nil
}

func TestLoginEndsWithTheSessions(t *testing.T) {
	const email, password = "person@example.test", "pw-123456789"
	for name, change := range map[string]func(*testing.T, authEnv, int64, string){
		"nothing": nil,
		"sign out everywhere": func(t *testing.T, env authEnv, userID int64, current string) {
			if err := env.a.RevokeOthers(ctx, userID, current); err != nil {
				t.Error(err)
			}
		},
		"new password": func(t *testing.T, env authEnv, userID int64, current string) {
			if err := env.a.ChangePassword(ctx, userID, password, "pw-987654321", current); err != nil {
				t.Error(err)
			}
		},
		"disabled": func(t *testing.T, env authEnv, userID int64, current string) {
			if _, err := env.store.Pool.Exec(ctx, `update users set disabled_at=now() where id=$1`, userID); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newAuth(t)
			userID := createUser(t, env, email, password)
			current, err := env.a.Login(ctx, email, password, "", "another browser")
			if err != nil {
				t.Fatal(err)
			}
			service := auth.New(env.store, disabledMail{}, nil, "https://supermetry.example", auth.WithClock(env.clock), auth.WithPolicySource(policyFunc(func() {
				if change != nil {
					change(t, env, userID, current)
				}
			})))
			session, err := service.Login(ctx, email, password, "", "browser")
			var sessions int
			if err := env.store.Pool.QueryRow(ctx, `select count(*) from user_sessions where user_id=$1`, userID).Scan(&sessions); err != nil {
				t.Fatal(err)
			}
			if change == nil {
				if err != nil || session == "" || sessions != 2 {
					t.Fatalf("error %v, %d sessions", err, sessions)
				}
				return
			}
			if !errors.Is(err, auth.ErrInvalid) || session != "" || sessions != 1 {
				t.Fatalf("error %v, %d sessions; want ErrInvalid and only the other one", err, sessions)
			}
		})
	}
}
