package store_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/testpg"
)

const testIssuer = "https://idp.example"

func newIdentityStore(t *testing.T) (*store.Store, func(email string) int64) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	return data, func(email string) int64 {
		t.Helper()
		id, err := store.CreateUser(ctx, pool, email, "U", "hash", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
}

func connect(data *store.Store, userID int64, issuer, subject string) error {
	return data.Tx(context.Background(), func(tx pgx.Tx) error {
		return store.CreateIdentity(context.Background(), tx, userID, issuer, subject, time.Now())
	})
}

func TestIdentityConnectFindAndDisconnect(t *testing.T) {
	data, newUser := newIdentityStore(t)
	ctx := context.Background()
	anna, ben := newUser("anna@example.test"), newUser("ben@example.test")
	if err := connect(data, anna, testIssuer, "subject-a"); err != nil {
		t.Fatal(err)
	}
	user, err := data.UserByIdentity(ctx, testIssuer, "subject-a")
	if err != nil || user.ID != anna || user.Email != "anna@example.test" {
		t.Fatalf("user=%d err=%v", user.ID, err)
	}
	for _, miss := range [][2]string{{testIssuer, "SUBJECT-A"}, {testIssuer + "/", "subject-a"}, {testIssuer, "anna@example.test"}} {
		if _, err := data.UserByIdentity(ctx, miss[0], miss[1]); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%v found an account: %v", miss, err)
		}
	}

	if err := connect(data, ben, testIssuer, "subject-a"); !errors.Is(err, store.ErrIdentityTaken) {
		t.Errorf("identity of another account: %v", err)
	}
	if err := connect(data, anna, testIssuer, "subject-b"); !errors.Is(err, store.ErrIdentityExists) {
		t.Errorf("second identity at one provider: %v", err)
	}
	if err := connect(data, anna, testIssuer, "subject-a"); !errors.Is(err, store.ErrIdentityExists) {
		t.Errorf("same identity again: %v", err)
	}
	if err := connect(data, anna, "https://other.example", "subject-a"); err != nil {
		t.Errorf("same subject at another provider: %v", err)
	}
	if err := connect(data, 1<<40, testIssuer, "subject-c"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing account: %v", err)
	}

	identity, err := data.IdentityForUser(ctx, anna, testIssuer)
	if err != nil || identity.UserID != anna || identity.LastUsedAt != nil {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}
	used := time.Now().Truncate(time.Second)
	if err := store.TouchIdentity(ctx, data.Pool, anna, testIssuer, used); err != nil {
		t.Fatal(err)
	}
	if identity, err = data.IdentityForUser(ctx, anna, testIssuer); err != nil || identity.LastUsedAt == nil || !identity.LastUsedAt.Equal(used) {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}

	for _, want := range []bool{true, false} {
		if removed, err := store.DeleteIdentity(ctx, data.Pool, anna, testIssuer); err != nil || removed != want {
			t.Fatalf("removed=%v err=%v, want %v", removed, err, want)
		}
	}
	if _, err := data.IdentityForUser(ctx, anna, testIssuer); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after disconnecting: %v", err)
	}
	if _, err := data.IdentityForUser(ctx, anna, "https://other.example"); err != nil {
		t.Fatalf("the other provider was disconnected too: %v", err)
	}
	if err := connect(data, ben, testIssuer, "subject-a"); err != nil {
		t.Fatalf("a free identity: %v", err)
	}
}

// A server of an earlier version blanks the account but leaves the identity.
func TestIdentityOfDeletedAccountIsUnusableAndReplaced(t *testing.T) {
	data, newUser := newIdentityStore(t)
	ctx := context.Background()
	gone, fresh := newUser("gone@example.test"), newUser("fresh@example.test")
	if err := connect(data, gone, testIssuer, "subject"); err != nil {
		t.Fatal(err)
	}
	if _, err := data.Pool.Exec(ctx, `update users set deleted_at=now() where id=$1`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := data.UserByIdentity(ctx, testIssuer, "subject"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a deleted account was found: %v", err)
	}
	if err := connect(data, gone, "https://other.example", "subject"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a deleted account was connected: %v", err)
	}
	if err := connect(data, fresh, testIssuer, "subject"); err != nil {
		t.Fatal(err)
	}
	if user, err := data.UserByIdentity(ctx, testIssuer, "subject"); err != nil || user.ID != fresh {
		t.Fatalf("user=%d err=%v", user.ID, err)
	}
}

// afterInsert runs a function after the first insert of an identity.
type afterInsert struct {
	pgx.Tx
	run func()
}

func (tx *afterInsert) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if strings.Contains(sql, "insert into user_identities") && tx.run != nil {
		tx.run()
		tx.run = nil
	}
	return tag, err
}

// Another account disconnects the identity just after it was found in the way.
func TestIdentityConnectsWhenItBecomesFreeMeanwhile(t *testing.T) {
	data, newUser := newIdentityStore(t)
	ctx := context.Background()
	anna, ben := newUser("anna@example.test"), newUser("ben@example.test")
	if err := connect(data, anna, testIssuer, "subject"); err != nil {
		t.Fatal(err)
	}
	if err := data.Tx(ctx, func(tx pgx.Tx) error {
		return store.CreateIdentity(ctx, &afterInsert{Tx: tx, run: func() {
			if _, err := store.DeleteIdentity(ctx, data.Pool, anna, testIssuer); err != nil {
				t.Error(err)
			}
		}}, ben, testIssuer, "subject", time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if user, err := data.UserByIdentity(ctx, testIssuer, "subject"); err != nil || user.ID != ben {
		t.Fatalf("user=%d err=%v", user.ID, err)
	}
}

func TestIdentitySubjectLength(t *testing.T) {
	data, newUser := newIdentityStore(t)
	userID := newUser("anna@example.test")
	for subject, want := range map[string]error{"": store.ErrIdentityInvalid, strings.Repeat("s", 256): store.ErrIdentityInvalid, strings.Repeat("s", 255): nil} {
		if err := connect(data, userID, testIssuer, subject); !errors.Is(err, want) {
			t.Errorf("%d bytes: %v, want %v", len(subject), err, want)
		}
	}
}

func TestDeleteIdentitiesOfDeletedUsers(t *testing.T) {
	data, newUser := newIdentityStore(t)
	ctx := context.Background()
	gone, stays := newUser("gone@example.test"), newUser("stays@example.test")
	if err := errors.Join(connect(data, gone, testIssuer, "gone"), connect(data, stays, testIssuer, "stays")); err != nil {
		t.Fatal(err)
	}
	if _, err := data.Pool.Exec(ctx, `update users set deleted_at=now() where id=$1`, gone); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteIdentitiesOfDeletedUsers(ctx, data.Pool); err != nil {
		t.Fatal(err)
	}
	var left []string
	if err := data.Pool.QueryRow(ctx, `select array_agg(subject) from user_identities`).Scan(&left); err != nil || len(left) != 1 || left[0] != "stays" {
		t.Fatalf("left %v err=%v", left, err)
	}
}

func TestIdentityErrorsDoNotContainTheSubject(t *testing.T) {
	data, newUser := newIdentityStore(t)
	const subject = "private-subject-value"
	anna, ben := newUser("anna@example.test"), newUser("ben@example.test")
	if err := connect(data, anna, testIssuer, subject); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		connect(data, ben, testIssuer, subject),
		connect(data, anna, testIssuer, subject),
		connect(data, ben, testIssuer, strings.Repeat(subject, 20)),
	} {
		if err == nil || strings.Contains(err.Error(), subject) {
			t.Errorf("error = %v", err)
		}
	}
}

func TestSessionAuthMethod(t *testing.T) {
	data, newUser := newIdentityStore(t)
	ctx := context.Background()
	userID, adminID := newUser("user@example.test"), newUser("admin@example.test")
	now := time.Now()
	for i, tt := range []struct {
		session store.UserSession
		want    string
	}{
		{store.UserSession{}, store.AuthMethodPassword},
		{store.UserSession{AuthMethod: store.AuthMethodOIDC}, store.AuthMethodOIDC},
		{store.UserSession{ImpersonatedBy: adminID}, store.AuthMethodImpersonation},
		{store.UserSession{ImpersonatedBy: adminID, AuthMethod: store.AuthMethodOIDC}, store.AuthMethodImpersonation},
	} {
		session := tt.session
		session.IDHash, session.UserID, session.CreatedAt, session.ExpiresAt = bytes.Repeat([]byte{byte(i)}, 32), userID, now, now.Add(time.Hour)
		if session.ImpersonatedBy != 0 {
			session.HardExpiresAt = &session.ExpiresAt
		}
		if err := store.CreateSession(ctx, data.Pool, session); err != nil {
			t.Fatal(err)
		}
		got, err := data.SessionByHash(ctx, session.IDHash)
		if err != nil || got.AuthMethod != tt.want {
			t.Errorf("session %d: auth_method=%q err=%v, want %q", i, got.AuthMethod, err, tt.want)
		}
	}
}
