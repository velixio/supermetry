package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
)

// disconnecting runs call n times. Each call's context ends while its first
// password computation runs. It returns how many computations ran.
func disconnecting(n int, call func(ctx context.Context)) int {
	hashes, cancel := 0, func() {}
	restore := platformcrypto.HookPasswordHashing(func() { hashes++; cancel() })
	defer restore()
	for range n {
		var attempt context.Context
		attempt, cancel = context.WithCancel(ctx)
		call(attempt)
		cancel()
	}
	return hashes
}

func TestDisconnectDuringPasswordChangeIsCharged(t *testing.T) {
	env := newAuth(t)
	userID := createUser(t, env, "change@example.test", "pw-123456789")
	change := func(ctx context.Context) error {
		return env.a.ChangePassword(auth.WithClientKey(ctx, "client"), userID, "pw-123456789", "new-password-1", "cookie")
	}
	if got := disconnecting(20, func(ctx context.Context) { _ = change(ctx) }); got != 3 {
		t.Errorf("hashes from 20 disconnected attempts = %d, want the budget of 3", got)
	}
	if err := change(ctx); !errors.Is(err, auth.ErrRateLimited) {
		t.Errorf("next attempt error = %v, want ErrRateLimited", err)
	}
	env.clock.Advance(20 * time.Second)
	if err := change(ctx); err != nil {
		t.Errorf("attempt after a refill = %v", err)
	}
}

func resetToken(t *testing.T, env authEnv, email string) string {
	t.Helper()
	link, err := env.a.StartReset(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	token, _, _ := strings.Cut(link[strings.LastIndex(link, "/")+1:], "?")
	return token
}

func TestResetConfirmationIsLimitedPerUser(t *testing.T) {
	env := newAuth(t)
	createUser(t, env, "reset@example.test", "pw-123456789")
	// Two links as from the sign-in page, where a new one does not end the others.
	second, hash := platformcrypto.NewToken("")
	tokens := []string{resetToken(t, env, "reset@example.test"), second}
	if _, err := env.store.Pool.Exec(ctx, `insert into password_resets(token_hash,user_id,expires_at) select $1,id,$2 from users where email='reset@example.test'`, hash, env.clock.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	calls := 0
	got := disconnecting(20, func(ctx context.Context) {
		calls++
		client := auth.WithClientKey(ctx, "client-"+string(rune('a'+calls)))
		_ = env.a.FinishReset(client, tokens[calls%2], "new-password-1")
	})
	if got != 5 {
		t.Errorf("hashes from 20 disconnected confirmations over two links = %d, want the budget of 5", got)
	}
	env.clock.Advance(12 * time.Second)
	if err := env.a.FinishReset(ctx, tokens[0], "new-password-1"); err != nil {
		t.Errorf("confirmation after a refill = %v", err)
	}
}
