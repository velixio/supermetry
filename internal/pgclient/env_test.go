package pgclient

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestClientOptions(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSSLPASSWORD", "")
	env, err := Environment("postgres://user@primary:5555,secondary:5556/db?sslmode=verify-full&sslcert=client.crt" +
		"&sslkey=client.key&sslrootcert=ca.crt&sslsni=0&sslnegotiation=direct" +
		"&connect_timeout=4&options=-c%20work_mem%3D4MB&application_name=a+b" +
		"&target_session_attrs=read-write&channel_binding=require&require_auth=scram-sha-256&passfile=pass" +
		"&pool_max_conns=10&search_path=private" +
		"&min_protocol_version=3.0&max_protocol_version=3.2&krbsrvname=pg")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PGHOST": "primary,secondary", "PGPORT": "5555,5556", "PGUSER": "user", "PGDATABASE": "db",
		"PGSSLMODE": "verify-full", "PGSSLCERT": "client.crt", "PGSSLKEY": "client.key", "PGSSLROOTCERT": "ca.crt",
		"PGSSLSNI": "0", "PGSSLNEGOTIATION": "direct",
		"PGCONNECT_TIMEOUT": "4", "PGOPTIONS": "-c work_mem=4MB", "PGAPPNAME": "a+b",
		"PGTARGETSESSIONATTRS": "read-write", "PGCHANNELBINDING": "require", "PGREQUIREAUTH": "scram-sha-256", "PGPASSFILE": "pass",
		"PGMINPROTOCOLVERSION": "3.0", "PGMAXPROTOCOLVERSION": "3.2", "PGKRBSRVNAME": "pg",
	}
	for key, value := range want {
		if env[key] != value {
			t.Errorf("incorrect %s", key)
		}
	}
	if len(env) != len(want) {
		t.Fatal("unexpected client parameters")
	}
}

func TestClientPasswordsStayOutOfArguments(t *testing.T) {
	env, err := Environment("postgres://user@db/name?password=p%40ss&sslpassword=key%2Bpass")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("pg_dump", "--format=custom")
	Apply(cmd, env)
	if env["PGPASSWORD"] != "p@ss" || len(cmd.Args) != 2 || cmd.Stdin == nil {
		t.Fatal("expected passwords in environment and pipe only")
	}
	data, err := io.ReadAll(cmd.Stdin)
	if err != nil || !strings.Contains(string(data), "sslpassword=key+pass\n") {
		t.Fatal("missing TLS key password")
	}
}

func TestServiceFileDoesNotOverrideURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pg_service.conf")
	if err := os.WriteFile(path, []byte("[backup]\nhost=other\nsslrootcert=ca.pem\nport=5433\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env, err := Environment("postgres://user@primary/db?service=backup&servicefile=" + path)
	if err != nil {
		t.Fatal(err)
	}
	if env["PGHOST"] != "primary" || env["PGPORT"] != "5433" || env["PGSSLROOTCERT"] != "ca.pem" {
		t.Fatal("incorrect service or URL precedence")
	}
}

func TestClientInheritsUnspecifiedPort(t *testing.T) {
	t.Setenv("PGPORT", "5438")
	env, err := Environment("postgres://user@host/db")
	if err != nil || env["PGPORT"] != "5438" {
		t.Fatal("server port lost")
	}
}

// The server and its backup must read the same address the same way.
func TestClientReadsTheAddressLikeTheServer(t *testing.T) {
	for _, name := range []string{"PGSERVICE", "PGSSLPASSWORD", "PGPORT", "PGPASSWORD"} {
		t.Setenv(name, "")
	}
	for _, dsn := range []string{
		"postgres://user:p%40ss%2Fword@host:5433/db", "postgres://us%2Ber:a+b@host/my%20db",
		"postgres://user:first@host/db?password=a+b%2Bc", "postgres://user@[::1]:5433/db", "postgres:///db?host=/var/run/postgresql&user=me",
	} {
		env, err := Environment(dsn)
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		server, err := pgconn.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		got := []string{env["PGHOST"], env["PGPORT"], env["PGUSER"], env["PGPASSWORD"], env["PGDATABASE"]}
		if want := []string{server.Host, strconv.Itoa(int(server.Port)), server.User, server.Password, server.Database}; !slices.Equal(got, want) {
			t.Errorf("%s: the backup uses %q, the server %q", dsn, got, want)
		}
	}
}
