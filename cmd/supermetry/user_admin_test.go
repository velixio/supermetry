package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"net/url"
	"os"
	"strings"
	"testing"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// A server that has accounts but no administrator gets one from the command
// line, whether or not its operator already has an account.
func TestUserCommandGivesServerWithoutAdministratorOne(t *testing.T) {
	pool, schema := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(os.Getenv("SUPERMETRY_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err := pool.QueryRow(ctx, `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	dsn.Path = "/" + database
	values := dsn.Query()
	values.Set("options", "-csearch_path="+schema)
	dsn.RawQuery = values.Encode()
	t.Setenv("SUPERMETRY_DATABASE_URL", dsn.String())
	t.Setenv("SUPERMETRY_BASE_URL", "https://supermetry.example")
	t.Setenv("SUPERMETRY_SECRET_KEY", strings.Repeat("ab", 32))

	if _, err := pool.Exec(ctx, `insert into users(email,name,password_hash) values ('first@example.test','First','x')`); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var output bytes.Buffer
		if err := userCommand(ctx, args, &output); err != nil {
			t.Fatalf("user %s: %v", strings.Join(args, " "), err)
		}
		return output.String()
	}
	admins := func() string {
		t.Helper()
		var emails string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(email,',' order by email),'') from users where is_admin and not is_system`).Scan(&emails); err != nil {
			t.Fatal(err)
		}
		return emails
	}

	if got := admins(); got != "" {
		t.Fatalf("administrators before = %q", got)
	}
	run("make-admin", "--email", "first@example.test")
	if got := admins(); got != "first@example.test" {
		t.Fatalf("administrators = %q", got)
	}
	if link := run("create", "--email", "operator@example.test", "--org", "Operator"); !strings.Contains(link, "https://supermetry.example/reset/") {
		t.Fatalf("create printed %q, want a link to set the password", link)
	}
	run("make-admin", "--email", "operator@example.test")
	if got := admins(); got != "first@example.test,operator@example.test" {
		t.Fatalf("administrators = %q", got)
	}

	// The operator sees why an email was not sent.
	t.Setenv("SUPERMETRY_SMTP_HOST", "127.0.0.1")
	t.Setenv("SUPERMETRY_SMTP_PORT", "1")
	t.Setenv("SUPERMETRY_SMTP_FROM", "supermetry@example.test")
	for _, args := range [][]string{{"create", "--email", "mail@example.test", "--org", "Mail"}, {"reset-password", "--email", "first@example.test"}} {
		if err := userCommand(ctx, args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "connect SMTP: dial tcp 127.0.0.1:1") {
			t.Errorf("user %s: %v", args[0], err)
		}
	}

	// The way back when neither the provider nor the mail server works.
	t.Setenv("SUPERMETRY_SMTP_TLS", "none")
	t.Setenv("SUPERMETRY_OIDC_ISSUER", "https://id.example.test")
	t.Setenv("SUPERMETRY_OIDC_CLIENT_ID", "supermetry")
	t.Setenv("SUPERMETRY_OIDC_CLIENT_SECRET", "secret")
	t.Setenv("SUPERMETRY_PASSWORD_SIGNIN", "false")
	if link := run("reset-password", "--print", "--email", "operator@example.test"); !strings.Contains(link, "https://supermetry.example/reset/") {
		t.Fatalf("reset-password printed %q, want a link", link)
	}
	var output bytes.Buffer
	if err := userCommand(ctx, []string{"reset-password", "--email", "operator@example.test"}, &output); err == nil {
		t.Fatal("the mail server was not asked")
	}
	if err := userCommand(ctx, []string{"reset-password", "--print", "--email", "nobody@example.test"}, &output); err == nil {
		t.Fatal("no error for an unknown address")
	}
	// Each link is recorded, but not what it is.
	var links, secrets int
	if err := pool.QueryRow(ctx, `select count(*),count(*) filter (where a::text ~ 'reset/|@') from audit_log a
		where org_id is null and action='instance.user.password_reset_started' and metadata->>'method'='command_line'
		  and actor_user_id is null and target_id=(select id from users where email='operator@example.test')`).Scan(&links, &secrets); err != nil {
		t.Fatal(err)
	}
	if links != 3 || secrets != 0 { // from create, --print and the failed email
		t.Errorf("%d entries, %d with a link or an address", links, secrets)
	}
	var help bytes.Buffer
	if err := userCommand(ctx, []string{"reset-password", "-h"}, &help); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("help: %v", err)
	}
	for _, part := range []string{"after 1 hour", "24\nhours for an account that has never signed in", "CI job", "-print"} {
		if !strings.Contains(help.String(), part) {
			t.Errorf("help lacks %q: %s", part, &help)
		}
	}
	// Nobody could sign in to such an account.
	if err := userCommand(ctx, []string{"create", "--email", "new@example.test", "--org", "New"}, &output); err == nil {
		t.Fatal("created an account without a way to sign in")
	}
	if output.Len() != 0 {
		t.Fatalf("output %q", &output)
	}
}
