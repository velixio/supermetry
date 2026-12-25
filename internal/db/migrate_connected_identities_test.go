package db_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// beforeConnectedIdentities returns a database as it was before migration 0348.
func beforeConnectedIdentities(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		drop trigger users_password_set on users;
		drop function users_password_set();
		alter table users drop column password_set;
		alter table users drop column sign_in_epoch;
		alter table user_sessions drop column auth_method;
		drop table user_identities;
		drop table used_sign_in_answers;
		delete from schema_migrations where version=348`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestConnectedIdentitiesMigrationKeepsAccountsAndSessions(t *testing.T) {
	t.Parallel()
	pool := beforeConnectedIdentities(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		insert into users(email,name,password_hash) values ('admin@example.test','A','h1'),('user@example.test','U','h2');
		insert into user_sessions(id_hash,user_id,device_label,created_at,last_seen_at,expires_at,impersonated_by)
		select decode(repeat('aa',32),'hex'),id,'own',now(),now(),now()+interval '1 day',null from users where email='user@example.test';
		insert into user_sessions(id_hash,user_id,device_label,created_at,last_seen_at,expires_at,impersonated_by,hard_expires_at)
		select decode(repeat('bb',32),'hex'),u.id,'admin',now(),now(),now()+interval '1 hour',a.id,now()+interval '1 hour'
		from users u, users a where u.email='user@example.test' and a.email='admin@example.test'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var withoutPassword int
	var own, impersonated string
	if err := pool.QueryRow(ctx, `
		select (select count(*) from users where not password_set),
		       (select auth_method from user_sessions where device_label='own'),
		       (select auth_method from user_sessions where device_label='admin')`).Scan(&withoutPassword, &own, &impersonated); err != nil {
		t.Fatal(err)
	}
	if withoutPassword != 0 || own != "password" || impersonated != "impersonation" {
		t.Fatalf("without password=%d own=%q impersonated=%q", withoutPassword, own, impersonated)
	}
}

// The statements below are the ones the previous version runs. They must work
// on the new schema, and leave a state the new version reads correctly.
func TestPreviousVersionWorksAfterConnectedIdentitiesMigration(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var userID int64
	var passwordSet bool
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,created_at) values ('old@example.test','Old','h1',now()) returning id,password_set`).Scan(&userID, &passwordSet); err != nil || !passwordSet {
		t.Fatalf("created by the previous version: password_set=%v err=%v", passwordSet, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into user_sessions(id_hash,user_id,created_at,last_seen_at,expires_at,device_label,ip_address,country_code,browser,impersonated_by,hard_expires_at)
		values (decode(repeat('aa',32),'hex'),$1,now(),now(),now()+interval '1 day','x',null,null,null,null,null)`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update users set password_set=false where id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	read := func(step, statement string, want bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, userID); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		var got bool
		if err := pool.QueryRow(ctx, `select password_set from users where id=$1`, userID).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: password_set=%v err=%v, want %v", step, got, err, want)
		}
	}
	read("other column", `update users set name='New' where id=$1`, false)
	read("same hash", `update users set password_hash=password_hash where id=$1`, false)
	read("password reset", `update users set password_hash='h2',password_reset_required=false where id=$1`, true)
	read("explicit removal", `update users set password_hash='h3',password_set=false where id=$1`, false)
	read("account deletion", `update users set email='gone@deleted.invalid',password_hash='h4',deleted_at=now() where id=$1`, false)
}

// The migration must not queue for its locks: everything that needs users
// after it would wait too, for as long as the oldest transaction runs.
func TestConnectedIdentitiesMigrationLetsRequestsPass(t *testing.T) {
	pool := beforeConnectedIdentities(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into users(email,name,password_hash) values ('user@example.test','U','h')`); err != nil {
		t.Fatal(err)
	}
	long, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = long.Rollback(ctx) }()
	if _, err := long.Exec(ctx, `update users set name='held' where email='user@example.test'`); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- db.Migrate(ctx, pool) }()
	for start := time.Now(); time.Since(start) < 3*time.Second; time.Sleep(20 * time.Millisecond) {
		requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var count int
		err := pool.QueryRow(requestCtx, `select count(*) from users u left join user_sessions s on s.user_id=u.id`).Scan(&count)
		cancel()
		if err != nil {
			t.Fatalf("a request had to wait for the migration: %v", err)
		}
	}
	select {
	case err := <-migrated:
		t.Fatalf("the migration ended while users was in use: %v", err)
	default:
	}
	if err := long.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-migrated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the migration did not finish after the transaction ended")
	}
}

// It gives up well before the updater's health check does, and leaves the
// database as it was.
func TestConnectedIdentitiesMigrationGivesUpInTime(t *testing.T) {
	t.Parallel()
	pool := beforeConnectedIdentities(t)
	ctx := context.Background()
	long, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = long.Rollback(ctx) }()
	if _, err := long.Exec(ctx, `select count(*) from users`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = db.Migrate(ctx, pool)
	if took := time.Since(start); err == nil || !strings.Contains(err.Error(), "probably a backup or a long query") || took > 20*time.Second {
		t.Fatalf("after %v: %v", took, err)
	}
	if err := long.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("second start: %v", err)
	}
}

func TestUserIdentitiesConstraints(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into users(email,name,password_hash) values ('a@example.test','A','h'),('b@example.test','B','h');
		insert into user_identities(user_id,issuer,subject) select id,'https://idp.example','one' from users where email='a@example.test'`); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, email, issuer, subject string }{
		{"subject of another account", "b@example.test", "'https://idp.example'", "'one'"},
		{"second identity at one provider", "a@example.test", "'https://idp.example'", "'two'"},
		{"empty issuer", "b@example.test", "''", "'x'"},
		{"empty subject", "b@example.test", "'https://idp.example'", "''"},
		{"long issuer", "b@example.test", "repeat('i',2049)", "'x'"},
		{"long subject", "b@example.test", "'https://idp.example'", "repeat('s',256)"},
	} {
		if _, err := pool.Exec(ctx, `insert into user_identities(user_id,issuer,subject) select id,`+tt.issuer+`,`+tt.subject+` from users where email=$1`, tt.email); err == nil {
			t.Errorf("%s was accepted", tt.name)
		}
	}
	if _, err := pool.Exec(ctx, `insert into user_sessions(id_hash,user_id,expires_at,device_label,auth_method) select decode(repeat('aa',32),'hex'),id,now(),'x','magic' from users where email='a@example.test'`); err == nil {
		t.Error("an unknown auth_method was accepted")
	}
}
