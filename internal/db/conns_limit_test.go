package db

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

// limitedRole creates a role that is not a superuser and returns the connection
// string with which it opens the database of the test.
func limitedRole(t *testing.T, admin *pgxpool.Pool, limit int) string {
	t.Helper()
	ctx := context.Background()
	config := admin.Config().ConnConfig
	name := config.Database + "_role"
	quoted := pgx.Identifier{name}.Sanitize()
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(fmt.Sprintf("create role %s login password 'limited' connection limit %d", quoted, limit))
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "drop role "+quoted); err != nil {
			t.Error(err)
		}
	})
	dsn, err := url.Parse(os.Getenv("SUPERMETRY_TEST_DSN"))
	if err != nil || dsn.Host == "" {
		t.Skip("SUPERMETRY_TEST_DSN is not a URL")
	}
	dsn.User = url.UserPassword(name, "limited")
	dsn.Path = "/" + config.Database
	return dsn.String()
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &out
}

func openSize(t *testing.T, dsn string, cpus int) int32 {
	t.Helper()
	pool, err := openForServer(context.Background(), dsn, cpus)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	return pool.Config().MaxConns
}

// With 8 CPUs and 17 connections, as with max_connections = 20, the pool, the
// scheduler's seven and a command beside the server all get a connection.
func TestServerPoolFitsInTheLimitOfTheRole(t *testing.T) {
	admin, _ := testpg.New(t)
	dsn := limitedRole(t, admin, 17)
	log := captureLog(t)
	ctx := context.Background()
	pool, err := openForServer(ctx, dsn, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for i := range pool.Config().MaxConns {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("connection %d of the pool: %v", i+1, err)
		}
		defer conn.Release()
	}
	for i := range 7 + 1 {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connection %d beside the pool: %v", i+1, err)
		}
		defer conn.Close(ctx)
	}
	if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=INFO") || !strings.Contains(got, "connections=8 usual=16 allowed=17") {
		t.Errorf("log: %s", got)
	}
}

func TestServerPoolSizeFollowsTheLimits(t *testing.T) {
	admin, _ := testpg.New(t)
	dsn := limitedRole(t, admin, -1)
	ctx := context.Background()
	log := captureLog(t)
	if got := openSize(t, dsn, 8); got != 16 || log.Len() != 0 {
		t.Errorf("without a limit: %d connections, log %q", got, log)
	}
	database := pgx.Identifier{admin.Config().ConnConfig.Database}.Sanitize()
	if _, err := admin.Exec(ctx, "alter database "+database+" connection limit 22"); err != nil {
		t.Fatal(err)
	}
	if got := openSize(t, dsn, 8); got != 11 {
		t.Errorf("limit of the database: %d connections, want 11", got)
	}
	log.Reset()
	if got := openSize(t, dsn+"&pool_max_conns=20", 8); got != 20 || log.Len() != 0 {
		t.Errorf("a chosen size: %d connections, log %q", got, log)
	}
}

// PostgreSQL before version 16 does not know reserved_connections.
func TestUsableConnsWithoutReservedConnections(t *testing.T) {
	admin, _ := testpg.New(t)
	var with, without, reserved int
	ctx := context.Background()
	if err := admin.QueryRow(ctx, usableConnsSQL).Scan(&with); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, "select current_setting('reserved_connections')::int").Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(usableConnsSQL, "'reserved_connections'", "'no_such_setting'", 1)
	if err := admin.QueryRow(ctx, old).Scan(&without); err != nil {
		t.Fatal(err)
	}
	if with <= 0 || without != with+reserved {
		t.Errorf("%d usable with the setting (%d), %d without", with, reserved, without)
	}
}

func TestServerStartsWhenTheLimitsCannotBeRead(t *testing.T) {
	admin, _ := testpg.New(t)
	dsn := limitedRole(t, admin, -1)
	if _, err := admin.Exec(context.Background(), "revoke execute on function current_setting(text) from public"); err != nil {
		t.Fatal(err)
	}
	log := captureLog(t)
	if got := openSize(t, dsn, 8); got != 8 {
		t.Errorf("%d connections, want 8", got)
	}
	if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=WARN") {
		t.Errorf("log: %s", got)
	}
}
