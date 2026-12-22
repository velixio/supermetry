package auth_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"supermetry/internal/platform/auth"
	"supermetry/internal/platform/store"
)

// createAdmin gives the server its administrator, as setup does, so that
// signup is available. Calling it again changes nothing.
func createAdmin(t *testing.T, data *store.Store) {
	t.Helper()
	if _, err := data.Pool.Exec(ctx, `insert into users(email,name,password_hash,is_admin) values ('root@admin.test','Root','x',true) on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
}

func countAccounts(t *testing.T, env authEnv) (accounts, admins int) {
	t.Helper()
	if err := env.store.Pool.QueryRow(ctx, `select count(*), count(*) filter (where is_admin) from users where not is_system`).Scan(&accounts, &admins); err != nil {
		t.Fatal(err)
	}
	return accounts, admins
}

func TestSignupWaitsForSetup(t *testing.T) {
	env := newAuth(t)
	setupURL, ok := env.a.SetupURL(ctx)
	if !ok {
		t.Fatal("setup URL missing on empty install")
	}
	signup := func() error {
		_, err := env.a.Signup(auth.WithClientKey(ctx, "early"), "early@example.test", "Early", "pw-123456789", "Early org", "")
		return err
	}
	if err := signup(); !errors.Is(err, auth.ErrSetupRequired) {
		t.Fatalf("signup before setup = %v, want ErrSetupRequired", err)
	}
	if accounts, _ := countAccounts(t, env); accounts != 0 {
		t.Fatalf("refused signup left %d accounts", accounts)
	}
	userID, _, err := env.a.CompleteSetup(ctx, tokenFrom(t, setupURL), "owner@example.test", "Owner", "pw-123456789", "Acme")
	if err != nil {
		t.Fatalf("setup after a refused signup = %v", err)
	}
	if err := signup(); err != nil {
		t.Fatalf("signup after setup = %v", err)
	}
	var adminID int64
	if err := env.store.Pool.QueryRow(ctx, `select id from users where is_admin and not is_system`).Scan(&adminID); err != nil || adminID != userID {
		t.Fatalf("administrator = %d, %v; want %d", adminID, err, userID)
	}
	if accounts, admins := countAccounts(t, env); accounts != 2 || admins != 1 {
		t.Fatalf("accounts=%d admins=%d, want 2 and 1", accounts, admins)
	}
}

func TestSetupRacingSignupAlwaysCreatesTheAdministrator(t *testing.T) {
	for round := range 8 {
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			env := newAuth(t)
			setupURL, ok := env.a.SetupURL(ctx)
			if !ok {
				t.Fatal("setup URL missing on empty install")
			}
			token := tokenFrom(t, setupURL)
			const each = 2
			var setupErrs, signupErrs [each]error
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range each {
				wg.Go(func() {
					<-start
					_, _, setupErrs[i] = env.a.CompleteSetup(ctx, token, fmt.Sprintf("owner%d@example.test", i), "Owner", "pw-123456789", "Acme")
				})
				wg.Go(func() {
					<-start
					_, signupErrs[i] = env.a.Signup(auth.WithClientKey(ctx, fmt.Sprint("race", i)), fmt.Sprintf("race%d@example.test", i), "Race", "pw-123456789", "Race org", "")
				})
			}
			close(start)
			wg.Wait()

			want := 1
			for _, err := range signupErrs {
				if err == nil {
					want++
				} else if !errors.Is(err, auth.ErrSetupRequired) {
					t.Fatalf("signup = %v", err)
				}
			}
			if (setupErrs[0] == nil) == (setupErrs[1] == nil) {
				t.Fatalf("setups = %v, want exactly one to succeed", setupErrs)
			}
			if accounts, admins := countAccounts(t, env); accounts != want || admins != 1 {
				t.Fatalf("accounts=%d admins=%d, want %d and 1", accounts, admins, want)
			}
		})
	}
}

// While setup has the administrator inserted but not committed, a signup is
// refused at once instead of waiting or getting in first.
func TestSignupDuringUncommittedSetupIsRefused(t *testing.T) {
	env := newAuth(t)
	tx, err := env.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into users(email,name,password_hash,is_admin) values ('owner@example.test','Owner','x',true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.a.Signup(auth.WithClientKey(ctx, "during"), "during@example.test", "During", "pw-123456789", "Org", ""); !errors.Is(err, auth.ErrSetupRequired) {
		t.Fatalf("signup during setup = %v, want ErrSetupRequired", err)
	}
}

// Servers that already have accounts but no administrator keep working as
// before; `supermetry user make-admin` gives them one.
func TestServerWithoutAdministratorKeepsSignupAndNoSetup(t *testing.T) {
	env := newAuth(t)
	createUser(t, env, "first@example.test", "pw-123456789")
	if _, err := env.a.Signup(auth.WithClientKey(ctx, "later"), "later@example.test", "Later", "pw-123456789", "Later org", ""); err != nil {
		t.Fatalf("signup = %v", err)
	}
	if _, ok := env.a.SetupURL(ctx); ok {
		t.Fatal("setup reopened on a server with accounts")
	}
	if _, admins := countAccounts(t, env); admins != 0 {
		t.Fatalf("signup created %d administrators", admins)
	}
}
