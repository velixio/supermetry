package platformhttp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	platformcrypto "supermetry/internal/platform/crypto"
)

// Every route that asks for the password answers an account without one with
// 403 reauth_required, and goes ahead once the session is confirmed.
func TestSensitiveRoutesForAccountsWithoutAPassword(t *testing.T) {
	calls := []struct {
		name, method, path, body string
		confirmed                int // status once the session is confirmed
	}{
		{"reauthenticate", "POST", "/api/private/auth/reauth", `{}`, http.StatusForbidden},
		{"change email", "POST", "/api/private/me/email", `{"new_email":"changed@example.test"}`, http.StatusAccepted},
		{"change password", "POST", "/api/private/me/password", `{"new_password":"new-password-1"}`, http.StatusNoContent},
		{"enroll TOTP", "POST", "/api/private/me/totp", `{}`, http.StatusCreated},
		// The next ones get past the confirmation and stop later: there is no
		// second factor, the owner is the last one, no reset sender is wired.
		{"disable TOTP", "DELETE", "/api/private/me/totp", `{}`, http.StatusUnauthorized},
		{"recovery codes", "POST", "/api/private/me/totp/recovery-codes", `{}`, http.StatusUnauthorized},
		{"delete account", "DELETE", "/api/private/me", `{}`, http.StatusConflict},
		{"admin password reset", "POST", "/api/private/admin/users/{viewer}/password-reset", `{}`, http.StatusBadRequest},
		{"admin impersonate", "POST", "/api/private/admin/users/{viewer}/impersonate", `{}`, http.StatusNoContent},
		{"admin update", "POST", "/api/private/admin/update/apply", `{"target_version":"v1.3.0","idempotency_key":"update-2026-10-14"}`, http.StatusAccepted},
		{"purge data", "POST", "/api/private/sites/{site}/purge-requests", `{"from":"2026-10-01","to":"2026-10-05","source":"spam.test"}`, http.StatusAccepted},
		{"delete organization", "DELETE", "/api/private/orgs/{org}", `{}`, http.StatusOK},
	}
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			e := newAuthLimitsEnv(t)
			ctx := context.Background()
			if _, err := e.data.Pool.Exec(ctx, `update users set password_set=false where id=$1`, e.ownerID); err != nil {
				t.Fatal(err)
			}
			path := strings.NewReplacer("{viewer}", itoa64(e.viewerID), "{site}", itoa32(e.siteID), "{org}", itoa64(e.orgID)).Replace(call.path)
			for _, confirmed := range []bool{false, true} {
				want := http.StatusForbidden
				if confirmed {
					want = call.confirmed
					if err := stampSession(e, e.clock.now); err != nil {
						t.Fatal(err)
					}
				}
				got := e.from("192.0.2.1:1234", call.method, path, call.body)
				var problem struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(got.Body.Bytes(), &problem)
				if got.Code != want || (problem.Code == "reauth_required") != (want == http.StatusForbidden) {
					t.Errorf("confirmed=%v: status=%d body=%s, want %d", confirmed, got.Code, got.Body, want)
				}
			}
		})
	}
}

func stampSession(e *authLimitsEnv, at time.Time) error {
	_, err := e.data.Pool.Exec(context.Background(), `update user_sessions set reauth_at=$2 where id_hash=$1`, platformcrypto.HashToken(e.cookie), at)
	return err
}

func TestMeReportsWhetherThereIsAPassword(t *testing.T) {
	e := newAuthLimitsEnv(t)
	for _, want := range []bool{true, false} {
		if _, err := e.data.Pool.Exec(context.Background(), `update users set password_set=$2 where id=$1`, e.ownerID, want); err != nil {
			t.Fatal(err)
		}
		got := e.from("192.0.2.1:1234", http.MethodGet, "/api/private/me", "")
		var me struct {
			User struct {
				PasswordSet *bool `json:"password_set"`
			} `json:"user"`
		}
		if err := json.Unmarshal(got.Body.Bytes(), &me); err != nil || me.User.PasswordSet == nil || *me.User.PasswordSet != want {
			t.Fatalf("password_set: status=%d body=%s, want %v", got.Code, got.Body, want)
		}
	}
}
