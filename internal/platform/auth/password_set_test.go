package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

func createPasswordless(t *testing.T, env accountEnv, email string) int64 {
	t.Helper()
	userID, err := env.users.CreateWithoutPassword(ctx, env.store.Pool, email, "User", env.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	return userID
}

func expectPasswordSet(t *testing.T, env accountEnv, userID int64, want bool) {
	t.Helper()
	user, err := env.store.UserByID(ctx, userID)
	if err != nil || user.PasswordSet != want {
		t.Fatalf("password_set=%v err=%v, want %v", user.PasswordSet, err, want)
	}
}

func TestPasswordSetFollowsThePassword(t *testing.T) {
	env := newAccountEnv(t)
	userID := createPasswordless(t, env, "new@example.test")
	expectPasswordSet(t, env, userID, false)
	if _, err := env.a.Login(ctx, "new@example.test", "", "", "x"); err == nil {
		t.Fatal("signed in without a password")
	}
	if _, err := env.a.StartAccountSetup(ctx, "new@example.test"); err != nil {
		t.Fatal(err)
	}
	var token string
	for _, field := range strings.Fields(env.mailer.Sent[len(env.mailer.Sent)-1].Text) {
		if strings.Contains(field, "/reset/") {
			token = tokenFrom(t, field)
		}
	}
	expectPasswordSet(t, env, userID, false)
	if err := env.a.FinishReset(ctx, token, "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	expectPasswordSet(t, env, userID, true)

	cookie, err := env.a.Login(ctx, "new@example.test", "pw-123456789", "", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.ChangePassword(ctx, userID, "pw-123456789", "pw-987654321", cookie); err != nil {
		t.Fatal(err)
	}
	expectPasswordSet(t, env, userID, true)
}

func TestPasswordSetForAccountsCreatedWithAPassword(t *testing.T) {
	env := newAccountEnv(t)
	created, err := env.users.Create(ctx, "created@example.test", "User", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	expectPasswordSet(t, env, created, true)
	createAdmin(t, env.store)
	if _, err := env.a.Signup(ctx, "signup@example.test", "User", "pw-123456789", "Acme", "x"); err != nil {
		t.Fatal(err)
	}
	user, err := env.store.UserByEmail(ctx, "signup@example.test")
	if err != nil || !user.PasswordSet {
		t.Fatalf("signup: password_set=%v err=%v", user.PasswordSet, err)
	}
}

func TestAccountDeletionRemovesIdentities(t *testing.T) {
	env := newAccountEnv(t)
	userID, err := env.users.Create(ctx, "gone@example.test", "User", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	other, err := env.users.Create(ctx, "stays@example.test", "User", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.Tx(ctx, func(tx pgx.Tx) error {
		return errors.Join(
			store.CreateIdentity(ctx, tx, userID, "https://one.example", "gone", env.clock.Now()),
			store.CreateIdentity(ctx, tx, userID, "https://two.example", "gone", env.clock.Now()),
			store.CreateIdentity(ctx, tx, other, "https://one.example", "stays", env.clock.Now()))
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.a.DeleteAccount(ctx, userID, "pw-123456789", ""); err != nil {
		t.Fatal(err)
	}
	var left []string
	if err := env.store.Pool.QueryRow(ctx, `select array_agg(subject) from user_identities`).Scan(&left); err != nil || len(left) != 1 || left[0] != "stays" {
		t.Fatalf("identities left: %v err=%v", left, err)
	}
}

// A provider account that is being connected while the account is deleted must
// not stay behind.
func TestAccountDeletionRemovesIdentityConnectedMeanwhile(t *testing.T) {
	env := newAccountEnv(t)
	userID, err := env.users.Create(ctx, "race@example.test", "User", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	connecting, err := env.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connecting.Rollback(ctx) }()
	if err := store.CreateIdentity(ctx, connecting, userID, "https://one.example", "race", env.clock.Now()); err != nil {
		t.Fatal(err)
	}
	deleting, err := env.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deleting.Rollback(context.WithoutCancel(ctx)) }()
	pid := deleting.Conn().PgConn().PID()
	deleted := make(chan error, 1)
	go func() {
		err := auth.TombstoneUserTx(ctx, deleting, userID, nil, time.Now(), platformcrypto.UnusablePasswordHash())
		if err == nil {
			err = deleting.Commit(ctx)
		}
		deleted <- err
	}()
	waitFor(t, func() (bool, error) {
		var waiting bool
		err := env.store.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1))>0`, int32(pid)).Scan(&waiting)
		return waiting, err
	})
	if err := connecting.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	var left int
	if err := env.store.Pool.QueryRow(ctx, `select count(*) from user_identities`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("identities left: %d err=%v", left, err)
	}
}
