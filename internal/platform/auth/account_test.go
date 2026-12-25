package auth_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
	"supermetry/internal/testpg"
)

type accountEnv struct {
	a      *auth.Auth
	store  *store.Store
	users  *users.Users
	clock  *fakeClock
	mailer *mail.Fake
}

// withoutWelcome drops the asynchronous welcome email so tests that count or
// index sent messages stay deterministic.
type withoutWelcome struct{ *mail.Fake }

func (w withoutWelcome) Send(ctx context.Context, m mail.Message) error {
	if m.Subject == "Welcome to Supermetry" {
		return nil
	}
	return w.Fake.Send(ctx, m)
}

func newAccountEnv(t *testing.T) accountEnv {
	t.Helper()
	pool, _ := testpg.New(t)
	if err := db.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	sender := &mail.Fake{}
	return accountEnv{
		a:     auth.New(data, withoutWelcome{sender}, box, "https://supermetry.example", auth.WithClock(clock)),
		store: data, users: users.New(data), clock: clock, mailer: sender,
	}
}

func TestUpdateName(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "pw-123456789")
	if err := env.a.UpdateName(ctx, userID, "  Updated User  "); err != nil {
		t.Fatal(err)
	}
	user, err := env.store.UserByID(ctx, userID)
	if err != nil || user.Name != "Updated User" {
		t.Fatalf("user = %+v, %v", user, err)
	}
	if err := env.a.UpdateName(ctx, userID, "  "); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("empty name = %v", err)
	}
}

func TestEmailChangeRequiresSMTPAndConfirmsOnce(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "old@example.test", "pw-123456789")
	disabled := newAuth(t)
	disabledID := createUser(t, disabled, "disabled@example.test", "pw-123456789")
	if err := disabled.a.StartEmailChange(ctx, disabledID, "new@example.test", "pw-123456789"); !errors.Is(err, auth.ErrSMTPRequired) {
		t.Fatalf("disabled SMTP = %v", err)
	}
	if err := env.a.StartEmailChange(ctx, userID, "new@example.test", "wrong"); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("wrong password = %v", err)
	}
	if err := env.a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	if len(env.mailer.Sent) != 1 || env.mailer.Sent[0].To != "new@example.test" {
		t.Fatalf("confirmation messages = %+v", env.mailer.Sent)
	}
	token := messageToken(t, env.mailer.Sent[0].Text)
	if err := env.a.ConfirmEmailChange(ctx, userID, token); err != nil {
		t.Fatal(err)
	}
	if err := env.a.ConfirmEmailChange(ctx, userID, token); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("token reused = %v", err)
	}
	user, err := env.store.UserByID(ctx, userID)
	if err != nil || user.Email != "new@example.test" {
		t.Fatalf("user = %+v, %v", user, err)
	}
	env.a.WaitForMail()
	if len(env.mailer.Sent) != 2 || env.mailer.Sent[1].To != "old@example.test" {
		t.Fatalf("notification messages = %+v", env.mailer.Sent)
	}
}

func TestEmailChangeTokenExpires(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "old@example.test", "pw-123456789")
	if err := env.a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	env.clock.Advance(time.Hour + time.Second)
	if err := env.a.ConfirmEmailChange(ctx, userID, messageToken(t, env.mailer.Sent[0].Text)); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("expired token = %v", err)
	}
}

func TestChangePasswordRevokesOtherSessions(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "old-password-1")
	current, err := env.a.Login(ctx, "u@example.test", "old-password-1", "", "current")
	if err != nil {
		t.Fatal(err)
	}
	other, err := env.a.Login(ctx, "u@example.test", "old-password-1", "", "other")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.ChangePassword(ctx, userID, "wrong", "new-password-1", current); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("wrong password = %v", err)
	}
	if err := env.a.ChangePassword(ctx, userID, "old-password-1", "new-password-1", current); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := env.a.Session(ctx, current); !ok {
		t.Fatal("current session revoked")
	}
	if _, ok, _ := env.a.Session(ctx, other); ok {
		t.Fatal("other session remains")
	}
	if _, err := env.a.Login(ctx, "u@example.test", "new-password-1", "", "new"); err != nil {
		t.Fatal(err)
	}
}

func TestChangePasswordRejectsWeakPassword(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "old-password-1")
	current, err := env.a.Login(ctx, "u@example.test", "old-password-1", "", "current")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.ChangePassword(ctx, userID, "old-password-1", "short", current); !errors.Is(err, platformcrypto.ErrPasswordTooShort) {
		t.Fatalf("weak password error = %v, want ErrPasswordTooShort", err)
	}
	if err := env.a.ChangePassword(ctx, userID, "old-password-1", "sixsix", current); err != nil {
		t.Fatalf("six-character password error = %v", err)
	}
}

func TestChangePasswordRejectsCurrentPassword(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "old-password-1")
	current, err := env.a.Login(ctx, "u@example.test", "old-password-1", "", "current")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.a.ChangePassword(ctx, userID, "old-password-1", "old-password-1", current); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("unchanged password error = %v, want ErrInvalid", err)
	}
}

func TestChangePasswordWeakPasswordDoesNotChangeHashOrRevokeSessions(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "old-password-1")
	current, err := env.a.Login(ctx, "u@example.test", "old-password-1", "", "current")
	if err != nil {
		t.Fatal(err)
	}
	other, err := env.a.Login(ctx, "u@example.test", "old-password-1", "", "other")
	if err != nil {
		t.Fatal(err)
	}
	before, err := env.store.UserByID(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	_ = env.a.ChangePassword(ctx, userID, "old-password-1", "short", current)
	after, err := env.store.UserByID(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if after.PasswordHash != before.PasswordHash {
		t.Fatal("weak password changed the stored hash")
	}
	if _, ok, _ := env.a.Session(ctx, other); !ok {
		t.Fatal("weak password revoked another session")
	}
}

func TestDeleteAccountRequiresSecondFactorAndRefusesLastOwner(t *testing.T) {
	env := newAccountEnv(t)
	createAdmin(t, env.store)
	token, err := env.a.Signup(auth.WithClientKey(ctx, "delete-client"), "owner@example.test", "Owner", "pw-123456789", "Acme", "current")
	if err != nil {
		t.Fatal(err)
	}
	user, err := env.store.UserByEmail(ctx, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	otpauthURL, _, err := env.a.EnrollTOTP(ctx, user.ID, "pw-123456789", "")
	if err != nil {
		t.Fatal(err)
	}
	code := codeFor(t, otpauthURL, env.clock.Now())
	if err := env.a.ConfirmTOTP(ctx, user.ID, code); err != nil {
		t.Fatal(err)
	}
	if err := env.a.DeleteAccount(ctx, user.ID, "pw-123456789", code); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("replayed confirmation TOTP = %v", err)
	}
	if err := env.a.DeleteAccount(ctx, user.ID, "pw-123456789", ""); !errors.Is(err, auth.ErrTOTPRequired) {
		t.Fatalf("missing TOTP = %v", err)
	}
	env.clock.Advance(30 * time.Second)
	code = codeFor(t, otpauthURL, env.clock.Now())
	if err := env.a.DeleteAccount(ctx, user.ID, "pw-123456789", code); !errors.Is(err, auth.ErrLastOwner) {
		t.Fatalf("last owner = %v", err)
	}
	var orgID int64
	if err := env.store.Pool.QueryRow(ctx, `select org_id from memberships where user_id=$1`, user.ID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	secondID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "second@example.test", "pw-123456789")
	if _, err := env.store.Pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner')`, orgID, secondID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Pool.Exec(ctx, `insert into invitations(org_id,email,role,token_hash,invited_by,expires_at) values ($1,'invitee@example.test','viewer',$2,$3,$4)`, orgID, make([]byte, 32), user.ID, env.clock.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(30 * time.Second)
	code = codeFor(t, otpauthURL, env.clock.Now())
	if err := env.a.DeleteAccount(ctx, user.ID, "pw-123456789", code); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := env.a.Session(ctx, token); ok {
		t.Fatal("deleted account session remains")
	}
	var deletedAt *time.Time
	var invitations, memberships int
	if err := env.store.Pool.QueryRow(ctx, `select deleted_at from users where id=$1`, user.ID).Scan(&deletedAt); err != nil || deletedAt == nil {
		t.Fatalf("deleted_at = %v, %v", deletedAt, err)
	}
	_ = env.store.Pool.QueryRow(ctx, `select count(*) from invitations where invited_by=$1`, user.ID).Scan(&invitations)
	_ = env.store.Pool.QueryRow(ctx, `select count(*) from memberships where user_id=$1`, user.ID).Scan(&memberships)
	if invitations != 1 || memberships != 0 {
		t.Fatalf("invitations=%d memberships=%d", invitations, memberships)
	}
}

func messageToken(t *testing.T, text string) string {
	t.Helper()
	for _, field := range strings.Fields(text) {
		parsed, err := url.Parse(field)
		if err == nil && parsed.Query().Get("token") != "" {
			return parsed.Query().Get("token")
		}
	}
	t.Fatalf("message has no token: %q", text)
	return ""
}

func TestEmailChangeToTakenEmailIsSilent(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "old@example.test", "pw-123456789")
	createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "taken@example.test", "pw-123456789")
	if err := env.a.StartEmailChange(ctx, userID, "TAKEN@example.test", "pw-123456789"); err != nil {
		t.Fatalf("taken email must look like success, got %v", err)
	}
	env.a.WaitForMail()
	var pending int
	_ = env.store.Pool.QueryRow(ctx, `select count(*) from email_changes where user_id=$1`, userID).Scan(&pending)
	if len(env.mailer.Sent) != 0 || pending != 0 {
		t.Fatalf("sent=%d pending=%d", len(env.mailer.Sent), pending)
	}
}

func TestEmailChangeConfirmationBindsToRequestingUser(t *testing.T) {
	env := newAccountEnv(t)
	fixture := authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}
	userID := createUser(t, fixture, "old@example.test", "pw-123456789")
	otherID := createUser(t, fixture, "other@example.test", "pw-123456789")
	if err := env.a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	token := messageToken(t, env.mailer.Sent[0].Text)
	if err := env.a.ConfirmEmailChange(ctx, otherID, token); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("other user confirm = %v", err)
	}
	if err := env.a.ConfirmEmailChange(ctx, userID, token); err != nil {
		t.Fatalf("token must survive a foreign attempt: %v", err)
	}
}

func TestAccountChecksAreRateLimited(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "u@example.test", "pw-123456789")
	session, err := env.a.Login(ctx, "u@example.test", "pw-123456789", "", "current")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		_ = env.a.ChangePassword(ctx, userID, "wrong", "new-password-1", session)
	}
	if err := env.a.ChangePassword(ctx, userID, "pw-123456789", "new-password-1", session); !errors.Is(err, auth.ErrRateLimited) {
		t.Fatalf("password change = %v", err)
	}
	if err := env.a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); !errors.Is(err, auth.ErrRateLimited) {
		t.Fatalf("email change = %v", err)
	}
	if err := env.a.DeleteAccount(ctx, userID, "pw-123456789", ""); !errors.Is(err, auth.ErrRateLimited) {
		t.Fatalf("delete = %v", err)
	}
}

func TestAccountChangesAreAuditedAndKeysSurviveDeletion(t *testing.T) {
	env := newAccountEnv(t)
	createAdmin(t, env.store)
	session, err := env.a.Signup(auth.WithClientKey(ctx, "audit-client"), "owner@example.test", "Owner", "pw-123456789", "Acme", "current")
	if err != nil {
		t.Fatal(err)
	}
	user, err := env.store.UserByEmail(ctx, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	var orgID int64
	if err := env.store.Pool.QueryRow(ctx, `select org_id from memberships where user_id=$1`, user.ID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if err := env.a.ChangePassword(ctx, user.ID, "pw-123456789", "new-password-1", session); err != nil {
		t.Fatal(err)
	}
	if err := env.a.StartEmailChange(ctx, user.ID, "new@example.test", "new-password-1"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	if err := env.a.ConfirmEmailChange(ctx, user.ID, messageToken(t, env.mailer.Sent[0].Text)); err != nil {
		t.Fatal(err)
	}
	secondID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "second@example.test", "pw-123456789")
	if _, err := env.store.Pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner')`, orgID, secondID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Pool.Exec(ctx, `insert into api_keys(org_id,name,prefix,hash,scopes,created_by) values ($1,'ci','abcdefgh',$2,'{read}',$3)`, orgID, make([]byte, 32), user.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.a.DeleteAccount(ctx, user.ID, "new-password-1", ""); err != nil {
		t.Fatal(err)
	}
	var actions []string
	rows, err := env.store.Pool.Query(ctx, `select action from audit_log where org_id=$1 and actor_user_id=$2 order by id`, orgID, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var action string
		_ = rows.Scan(&action)
		actions = append(actions, action)
	}
	rows.Close()
	if strings.Join(actions, ",") != "account.created,account.password_changed,account.email_changed,account.deleted" {
		t.Fatalf("audit actions = %v", actions)
	}
	var revoked *time.Time
	if err := env.store.Pool.QueryRow(ctx, `select revoked_at from api_keys where created_by=$1`, user.ID).Scan(&revoked); err != nil || revoked != nil {
		t.Fatalf("org API key revoked_at=%v err=%v", revoked, err)
	}
}

func TestSignupSendsWelcomeOnce(t *testing.T) {
	env := newAccountEnv(t)
	createAdmin(t, env.store)
	fake := &mail.Fake{}
	a := auth.New(env.store, fake, nil, "https://supermetry.example", auth.WithClock(env.clock))
	if _, err := a.Signup(ctx, "fresh@example.test", "Fresh <b>User</b>", "pw-123456789-x", "Fresh Org", "x"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		fake.Mu().Lock()
		n := len(fake.Sent)
		fake.Mu().Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fake.Mu().Lock()
	defer fake.Mu().Unlock()
	if len(fake.Sent) != 1 || fake.Sent[0].To != "fresh@example.test" || fake.Sent[0].Subject != "Welcome to Supermetry" {
		t.Fatalf("sent = %+v", fake.Sent)
	}
	if strings.Contains(fake.Sent[0].HTML, "<b>User</b>") {
		t.Fatal("name was not escaped")
	}
}

// stuckMail is a mail server that does not answer: Send ends with the limit.
// It returns at once, so that the test does not wait for it.
type stuckMail struct{ limits []time.Duration }

func (*stuckMail) Enabled() bool { return true }

func (s *stuckMail) Send(ctx context.Context, _ mail.Message) error {
	end, ok := ctx.Deadline()
	if !ok {
		return errors.New("no limit")
	}
	s.limits = append(s.limits, time.Until(end))
	return context.DeadlineExceeded
}

func TestStuckMailServerDoesNotHoldUpRequests(t *testing.T) {
	env := newAccountEnv(t)
	userID := createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, "old@example.test", "pw-123456789")
	if err := env.a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	token := messageToken(t, env.mailer.Sent[0].Text)

	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	defer auth.SetMailRetryWaits([]time.Duration{0, 0})()
	stuck := &stuckMail{}
	a := auth.New(env.store, stuck, box, "https://supermetry.example", auth.WithClock(env.clock))
	if _, err := a.StartReset(ctx, "old@example.test"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("password reset = %v", err)
	}
	if err := a.StartEmailChange(ctx, userID, "other@example.test", "pw-123456789"); err != nil {
		t.Fatalf("email change = %v", err)
	}
	a.WaitForMail()
	var open int
	if err := env.store.Pool.QueryRow(ctx, `select count(*) from email_changes where new_email='other@example.test'`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("changes left without an email = %d, %v", open, err)
	}
	// The change itself is done; only the notice to the old address is missing.
	if err := a.ConfirmEmailChange(ctx, userID, token); err != nil {
		t.Fatalf("confirm = %v", err)
	}
	a.WaitForMail()
	// One while the caller waits, and three each in the background.
	if len(stuck.limits) != 7 {
		t.Fatalf("emails tried = %d, want 7", len(stuck.limits))
	}
	for i, limit := range stuck.limits {
		if i == 0 && limit > mail.RequestTimeout || limit > 2*time.Minute {
			t.Fatalf("limit = %s", limit)
		}
	}
}
