package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

func TestBackupHelpDocumentsReplayExclusion(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if err := backupCommandWithRuntime(context.Background(), []string{"--help"}, &output, testGetenv, defaultBackupRuntime()); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); !strings.Contains(got, "Replay files are excluded") || !strings.Contains(got, "back them up separately") {
		t.Fatalf("backup help = %q", got)
	}
}

func TestPostgresEnvironment(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dsn  string
		want map[string]string
	}{
		{
			name: "escaped credentials and explicit port",
			dsn:  "postgres://supermetry:p%40ss%3Aword%2F%25@db.example:5544/analytics?sslmode=require",
			want: map[string]string{"PGHOST": "db.example", "PGPORT": "5544", "PGUSER": "supermetry", "PGPASSWORD": "p@ss:word/%", "PGDATABASE": "analytics", "PGSSLMODE": "require"},
		},
		{
			name: "missing port uses PostgreSQL default",
			dsn:  "postgresql://supermetry:secret@localhost/supermetry?sslmode=disable",
			want: map[string]string{"PGHOST": "localhost", "PGPORT": "5432", "PGUSER": "supermetry", "PGPASSWORD": "secret", "PGDATABASE": "supermetry", "PGSSLMODE": "disable"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := postgresEnvironment(tt.dsn)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("postgresEnvironment() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestPostgresCommandDoesNotPutPasswordInArgv(t *testing.T) {
	t.Parallel()
	env, err := postgresEnvironment("postgres://supermetry:very-secret@localhost/supermetry?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cmd := postgresCommand(context.Background(), "/usr/bin/pg_dump", []string{"--format=custom", "--no-owner"}, env)
	if strings.Contains(strings.Join(cmd.Args, " "), "very-secret") {
		t.Fatalf("password leaked into argv: %q", cmd.Args)
	}
	if !containsEnv(cmd.Env, "PGPASSWORD=very-secret") {
		t.Fatal("password missing from child environment")
	}
}

func TestBackupArchiveLayoutAndManifest(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "backup.tar.gz")
	rt := fakeRuntime(t, dir)
	rt.now = func() time.Time { return time.Date(2026, 10, 8, 1, 2, 3, 0, time.FixedZone("test", 3600)) }
	rt.schemaVersion = func(context.Context, string) (int, error) { return 14, nil }

	if err := backupCommandWithRuntime(context.Background(), []string{"--out", out}, io.Discard, testGetenv, rt); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode = %o, want 600", info.Mode().Perm())
	}
	files := readArchive(t, out)
	if got := string(files["database.dump"]); got != "fake database dump\n" {
		t.Fatalf("database.dump = %q", got)
	}
	if len(files) != 2 {
		t.Fatalf("archive contains %v, want exactly database.dump and manifest.json", mapKeys(files))
	}
	var got backupManifest
	if err := json.Unmarshal(files["manifest.json"], &got); err != nil {
		t.Fatal(err)
	}
	if got.CreatedAt != "2026-10-08T00:02:03Z" || got.SupermetryVersion != "" || got.SchemaVersion != 14 || got.PGDumpVersion != "pg_dump (PostgreSQL) 17.2" {
		t.Fatalf("manifest = %#v", got)
	}
}

func TestBackupUsesSplitDockerDatabaseSettings(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "docker-backup.tar.gz")
	rt := fakeRuntime(t, dir)
	env := map[string]string{
		"SUPERMETRY_DATABASE_HOST":     "postgres",
		"SUPERMETRY_DATABASE_USER":     "supermetry",
		"SUPERMETRY_DATABASE_PASSWORD": "docker-secret",
		"SUPERMETRY_DATABASE_NAME":     "supermetry",
		"SUPERMETRY_DATABASE_SSLMODE":  "disable",
	}
	if err := backupCommandWithRuntime(context.Background(), []string{"--out", out}, io.Discard, func(key string) string { return env[key] }, rt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	latestMigrationVersion := latestEmbeddedMigrationVersion(t)
	valid := filepath.Join(dir, "valid.tar.gz")
	writeTestArchive(t, valid, backupManifest{CreatedAt: time.Now().UTC().Format(time.RFC3339), SchemaVersion: latestMigrationVersion, PGDumpVersion: "pg_dump 17"}, []byte("dump"))
	newer := filepath.Join(dir, "newer.tar.gz")
	writeTestArchive(t, newer, backupManifest{CreatedAt: time.Now().UTC().Format(time.RFC3339), SchemaVersion: latestMigrationVersion + 1, PGDumpVersion: "pg_dump 17"}, []byte("dump"))
	unreadable := filepath.Join(dir, "bad.tar.gz")
	if err := os.WriteFile(unreadable, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := fakeRuntime(t, dir)

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "confirmation required", args: []string{valid}, want: "--yes"},
		{name: "newer schema", args: []string{newer, "--yes"}, want: "newer than this binary"},
		{name: "missing archive", args: []string{filepath.Join(dir, "missing.tar.gz"), "--yes"}, want: "open backup archive"},
		{name: "unreadable archive", args: []string{unreadable, "--yes"}, want: "read backup archive"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := restoreCommandWithRuntime(context.Background(), tt.args, io.Discard, testGetenv, rt)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestRestoreValidatesDumpBeforePrepare(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "backup.tar.gz")
	writeTestArchive(t, archive, backupManifest{
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		SchemaVersion: latestEmbeddedMigrationVersion(t),
		PGDumpVersion: "pg_dump 17",
	}, []byte("not a custom archive"))

	tests := []struct {
		name       string
		listScript string
		dryScript  string
		want       string
	}{
		{
			name:       "pg_restore rejects dump",
			listScript: "printf 'pg_restore: invalid archive\\n' >&2; exit 1",
			want:       "validate database dump",
		},
		{
			name:       "archive has no entries",
			listScript: "printf '; empty archive\\n'",
			want:       "contains no entries",
		},
		{
			name:       "complete archive read fails",
			listScript: "printf '1; 1259 1 TABLE public schema_migrations owner\\n'",
			dryScript:  "printf 'pg_restore: unexpected end of file\\n' >&2; exit 1",
			want:       "validate complete database dump",
		},
		{
			name:       "foreign database dump",
			listScript: "printf '1; 1259 1 TABLE public unrelated owner\\n'",
			want:       "not a Supermetry database",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			replaced := false
			rt := fakeRuntime(t, dir)
			rt.command = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
				if len(args) >= 1 && args[0] == "--list" {
					return exec.CommandContext(ctx, "sh", "-c", tt.listScript)
				}
				if len(args) == 3 && args[0] == "--file" && args[1] == "-" {
					return exec.CommandContext(ctx, "sh", "-c", tt.dryScript)
				}
				return exec.CommandContext(ctx, "sh", "-c", "exit 0")
			}
			rt.replace = func(context.Context, string, restorePlan, io.Writer) error {
				replaced = true
				return nil
			}

			err := restoreCommandWithRuntime(context.Background(), []string{archive, "--yes"}, io.Discard, testGetenv, rt)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
			if replaced {
				t.Fatal("the restore began before dump validation succeeded")
			}
		})
	}
}

func TestRestoreMalformedDumpPreservesPartitions(t *testing.T) {
	if _, err := exec.LookPath("pg_restore"); err != nil {
		t.Skip("pg_restore is not installed")
	}
	pool, schema := testpg.New(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
create table retained_parent (id bigint, occurred_at timestamptz) partition by range (occurred_at);
create table retained_partition partition of retained_parent
for values from ('2026-01-01') to ('2026-02-01')`); err != nil {
		t.Fatal(err)
	}
	dsn := testSchemaDSN(t, schema)
	dir := t.TempDir()
	archive := filepath.Join(dir, "malformed.tar.gz")
	writeTestArchive(t, archive, backupManifest{
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		SchemaVersion: latestEmbeddedMigrationVersion(t),
		PGDumpVersion: "pg_dump 17",
	}, []byte("not a PostgreSQL custom archive"))
	getenv := func(key string) string {
		if key == "SUPERMETRY_DATABASE_URL" {
			return dsn
		}
		return os.Getenv(key)
	}

	err := restoreCommand(context.Background(), []string{archive, "--yes"}, io.Discard, getenv)
	if err == nil || !strings.Contains(err.Error(), "validate database dump") {
		t.Fatalf("error = %v, want malformed dump validation error", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('retained_partition') is not null`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		t.Fatal("existing partition was dropped for a malformed dump")
	}
}

func TestBackupRemovesPartialOutputOnFailure(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "partial.tar.gz")
	rt := fakeRuntime(t, dir)
	rt.command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if len(args) == 1 && args[0] == "--version" {
			return exec.CommandContext(ctx, "sh", "-c", "printf 'pg_dump 17\\n'")
		}
		return exec.CommandContext(ctx, "sh", "-c", "printf partial; exit 7")
	}
	err := backupCommandWithRuntime(context.Background(), []string{"--out", out}, io.Discard, testGetenv, rt)
	if err == nil {
		t.Fatal("backup unexpectedly succeeded")
	}
	if _, statErr := os.Stat(out); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("partial output remains: %v", statErr)
	}
}

func TestFakePostgresClientsExerciseBackupAndRestore(t *testing.T) {
	dir := t.TempDir()
	latestMigrationVersion := latestEmbeddedMigrationVersion(t)
	logFile := filepath.Join(dir, "client.log")
	writeFakeClient(t, dir, "pg_dump", `
if [ "$1" = "--version" ]; then echo 'pg_dump (PostgreSQL) 17.2'; exit 0; fi
printf 'dump from fake client\n'
[ "$PGSSLROOTCERT" = "/private/ca cert.pem" ] && [ "$PGSSLMODE" = verify-full ] && [ "$PGPASSWORD" = "s@fe password" ] || exit 9
printf 'dump argv=%s database=%s\n' "$*" "$PGDATABASE" >> "$SUPERMETRY_CLIENT_LOG"
`)
	writeFakeClient(t, dir, "pg_restore", `
if [ "$1" = "--list" ]; then printf '1; 1259 1 TABLE public schema_migrations owner\n'; exit 0; fi
if [ "$#" -eq 1 ]; then echo 'pg_restore: error: one of -d/--dbname and -f/--file must be specified' >&2; exit 1; fi
if [ "$1" = "--file" ] && [ "$2" = "-" ]; then exit 0; fi
if [ "$1" = "--data-only" ]; then printf 'COPY public.schema_migrations (version) FROM stdin;\n1\n\\.\n'; fi
[ "$PGSSLROOTCERT" = "/private/ca cert.pem" ] && [ "$PGSSLMODE" = verify-full ] || exit 9
printf 'restore argv=%s database=%s\n' "$*" "$PGDATABASE" >> "$SUPERMETRY_CLIENT_LOG"
`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SUPERMETRY_CLIENT_LOG", logFile)
	t.Setenv("PGSSLROOTCERT", "wrong")
	dsn := "postgres://supermetry:s%40fe%20password@localhost/supermetry?sslmode=verify-full&sslrootcert=%2Fprivate%2Fca%20cert.pem"
	getenv := func(key string) string {
		if key == "SUPERMETRY_DATABASE_URL" {
			return dsn
		}
		return os.Getenv(key)
	}
	rt := defaultBackupRuntime()
	rt.schemaVersion = func(context.Context, string) (int, error) { return latestMigrationVersion, nil }
	rt.databaseSize = func(context.Context, string) (int64, error) { return 1024, nil }
	rt.reachable = func(context.Context, string) error { return nil }
	rt.targetSchema = func(context.Context, string) (string, error) { return "public", nil }
	rt.replace = func(context.Context, string, restorePlan, io.Writer) error { return nil }
	out := filepath.Join(dir, "full.tar.gz")
	if err := backupCommandWithRuntime(context.Background(), []string{"--out", out}, io.Discard, getenv, rt); err != nil {
		t.Fatal(err)
	}
	var restoreOutput strings.Builder
	if err := restoreCommandWithRuntime(context.Background(), []string{out, "--yes"}, &restoreOutput, getenv, rt); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(restoreOutput.String(), "WARNING") || !strings.Contains(restoreOutput.String(), "replaces existing data") {
		t.Fatalf("restore warning missing: %q", restoreOutput.String())
	}
	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logBytes)
	if strings.Contains(logText, "s@fe password") || strings.Contains(logText, "s%40fe") || strings.Contains(logText, "postgres://") {
		t.Fatalf("connection URL leaked: %q", logText)
	}
	if !strings.Contains(logText, "restore argv=--data-only --schema public") || strings.Contains(logText, "--clean") || strings.Contains(logText, "--dbname") {
		t.Fatalf("restore argv missing: %q", logText)
	}
}

func fakeRuntime(t *testing.T, dir string) backupRuntime {
	t.Helper()
	latestMigrationVersion := latestEmbeddedMigrationVersion(t)
	client := filepath.Join(dir, "fake-client")
	writeFakeClient(t, dir, "fake-client", `
if [ "$1" = "--version" ]; then echo 'pg_dump (PostgreSQL) 17.2'; exit 0; fi
if [ "$1" = "--list" ]; then echo '1; 1259 1 TABLE public schema_migrations owner'; exit 0; fi
if [ "$1" = "--file" ]; then exit 0; fi
echo 'fake database dump'
`)
	rt := defaultBackupRuntime()
	rt.lookupPath = func(string) (string, error) { return client, nil }
	rt.schemaVersion = func(context.Context, string) (int, error) { return latestMigrationVersion, nil }
	rt.databaseSize = func(context.Context, string) (int64, error) { return 1024, nil }
	rt.reachable = func(context.Context, string) error { return nil }
	rt.targetSchema = func(context.Context, string) (string, error) { return "public", nil }
	rt.replace = func(context.Context, string, restorePlan, io.Writer) error { return nil }
	return rt
}

func latestEmbeddedMigrationVersion(t *testing.T) int {
	t.Helper()
	version, err := db.LatestMigrationVersion()
	if err != nil {
		t.Fatal(err)
	}
	return version
}

func testGetenv(key string) string {
	if key == "SUPERMETRY_DATABASE_URL" {
		return "postgres://supermetry:secret@localhost/supermetry?sslmode=disable"
	}
	return os.Getenv(key)
}

func testSchemaDSN(t *testing.T, schema string) string {
	t.Helper()
	dsn := os.Getenv("SUPERMETRY_TEST_DSN")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	return u.String()
}

func containsEnv(env []string, want string) bool {
	for _, item := range env {
		if item == want {
			return true
		}
	}
	return false
}

func readArchive(t *testing.T, name string) map[string][]byte {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := make(map[string][]byte)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name], err = io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func writeTestArchive(t *testing.T, name string, manifest backupManifest, dump []byte) {
	t.Helper()
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for entryName, contents := range map[string][]byte{"database.dump": dump, "manifest.json": manifestBytes} {
		if err := tw.WriteHeader(&tar.Header{Name: entryName, Mode: 0o600, Size: int64(len(contents))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
}

func writeFakeClient(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func mapKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

func TestPostgresClientErrorRedactsPasswords(t *testing.T) {
	env, err := postgresEnvironment("postgres://user@host/db?password=first%40one&sslpassword=second%2Btwo")
	if err != nil {
		t.Fatal(err)
	}
	err = postgresClientError("pg_restore", errors.New("failed"), "first@one second+two first%40one second%2Btwo", env)
	if strings.Contains(err.Error(), "first") || strings.Contains(err.Error(), "second") {
		t.Fatal("credentials in PostgreSQL client error")
	}
}
