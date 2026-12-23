package main

import (
	"bytes"
	"context"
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
}
