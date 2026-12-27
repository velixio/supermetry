// Package pgclient supplies PostgreSQL command-line clients with the server's connection settings.
package pgclient

import (
	"cmp"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jackc/pgservicefile"
)

// Only translate known options. pgx pool settings and arbitrary startup parameters
// are not libpq connection options.
var variables = map[string]string{
	"host": "PGHOST", "port": "PGPORT", "user": "PGUSER", "password": "PGPASSWORD",
	"dbname": "PGDATABASE", "database": "PGDATABASE", "passfile": "PGPASSFILE",
	"sslmode": "PGSSLMODE", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY", "sslrootcert": "PGSSLROOTCERT",
	"sslsni": "PGSSLSNI", "sslnegotiation": "PGSSLNEGOTIATION", "sslpassword": "PGSSLPASSWORD",
	"connect_timeout": "PGCONNECT_TIMEOUT", "application_name": "PGAPPNAME", "options": "PGOPTIONS",
	"target_session_attrs": "PGTARGETSESSIONATTRS", "channel_binding": "PGCHANNELBINDING",
	"service": "PGSERVICE", "servicefile": "PGSERVICEFILE", "krbsrvname": "PGKRBSRVNAME",
	"min_protocol_version": "PGMINPROTOCOLVERSION", "max_protocol_version": "PGMAXPROTOCOLVERSION",
	"require_auth": "PGREQUIREAUTH", "client_encoding": "PGCLIENTENCODING", "timezone": "PGTZ",
	"datestyle": "PGDATESTYLE", "geqo": "PGGEQO",
}

var invalidURL = errors.New("invalid PostgreSQL URL")

func Environment(dsn string) (map[string]string, error) {
	// Parse each endpoint separately: net/url treats a multi-host authority as one host.
	scheme, rest, ok := strings.Cut(dsn, "://")
	if !ok || (scheme != "postgres" && scheme != "postgresql") {
		return nil, invalidURL
	}
	base, query, _ := strings.Cut(rest, "?")
	authority, path, _ := strings.Cut(base, "/")
	credentials, endpoints, hasUser := strings.Cut(authority, "@")
	if !hasUser {
		endpoints = authority
		credentials = ""
	}
	user, password, hasPassword := strings.Cut(credentials, ":")
	env := map[string]string{"PGUSER": user, "PGDATABASE": path}
	if hasPassword {
		env["PGPASSWORD"] = password
	}
	for key, raw := range env {
		value, err := url.PathUnescape(raw)
		if err != nil || strings.ContainsRune(value, 0) {
			return nil, invalidURL
		}
		env[key] = value
	}
	var hosts, ports []string
	for endpoint := range strings.SplitSeq(endpoints, ",") {
		parsed, err := url.Parse("postgres://" + endpoint)
		if err != nil {
			return nil, invalidURL
		}
		hosts = append(hosts, parsed.Hostname())
		ports = append(ports, parsed.Port())
	}
	env["PGHOST"] = strings.Join(hosts, ",")
	env["PGPORT"] = strings.Join(ports, ",")
	// PostgreSQL URIs use percent escapes, and a literal '+' stays a plus.
	for pair := range strings.SplitSeq(query, "&") {
		key, raw, _ := strings.Cut(pair, "=")
		name, err := url.PathUnescape(key)
		if err != nil {
			return nil, invalidURL
		}
		value, err := url.PathUnescape(raw)
		if err != nil || strings.ContainsRune(value, 0) {
			return nil, invalidURL
		}
		if name == "ssl" && value == "true" {
			env["PGSSLMODE"] = "require"
		}
		if variable := variables[name]; variable != "" {
			env[variable] = value
		}
	}
	if service := cmp.Or(env["PGSERVICE"], os.Getenv("PGSERVICE")); service != "" {
		if err := mergeService(env, service); err != nil {
			return nil, err
		}
	}
	if env["PGHOST"] == "" || env["PGUSER"] == "" {
		return nil, errors.New("PostgreSQL URL must include a host and user")
	}
	if env["PGDATABASE"] == "" || strings.Contains(env["PGDATABASE"], "/") {
		return nil, errors.New("PostgreSQL URL must include one database name")
	}
	env["PGPORT"] = cmp.Or(env["PGPORT"], os.Getenv("PGPORT"), "5432")
	if _, ok := env["PGSSLMODE"]; !ok && os.Getenv("PGSSLMODE") == "" {
		env["PGSSLMODE"] = "prefer"
	}
	if _, ok := env["PGSSLPASSWORD"]; !ok && os.Getenv("PGSSLPASSWORD") != "" {
		env["PGSSLPASSWORD"] = os.Getenv("PGSSLPASSWORD")
	}
	if strings.ContainsAny(env["PGSSLPASSWORD"], "\r\n") {
		return nil, invalidURL
	}
	return env, nil
}

// pgx gives URL parameters precedence over the service, but libpq gives
// the service precedence over environment variables. Resolve it once here.
func mergeService(env map[string]string, name string) error {
	path := cmp.Or(env["PGSERVICEFILE"], os.Getenv("PGSERVICEFILE"))
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, ".pg_service.conf")
	}
	file, err := pgservicefile.ReadServicefile(path)
	if err != nil {
		return errors.New("cannot read PostgreSQL service file")
	}
	service, err := file.GetService(name)
	if err != nil {
		return errors.New("PostgreSQL service not found")
	}
	for key, value := range service.Settings {
		if variable := variables[key]; variable != "" && env[variable] == "" {
			env[variable] = value
		}
	}
	delete(env, "PGSERVICE")
	return nil
}

func Apply(cmd *exec.Cmd, env map[string]string) {
	base := cmd.Environ()
	cmd.Env = make([]string, 0, len(base)+len(env))
	for _, item := range base {
		key, _, _ := strings.Cut(item, "=")
		if _, replaced := env[key]; !replaced && key != "PGSERVICE" && !(key == "PGSERVICEFILE" && env["PGSSLPASSWORD"] != "") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	for key, value := range env {
		if key != "PGSSLPASSWORD" && !(key == "PGSERVICEFILE" && env["PGSSLPASSWORD"] != "") {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	// libpq only accepts sslpassword in conninfo or a service file. Supply
	// the service through a pipe so the key password never reaches argv or disk.
	if password := env["PGSSLPASSWORD"]; password != "" {
		cmd.Stdin = strings.NewReader("[supermetry]\nsslpassword=" + password + "\n")
		cmd.Env = append(cmd.Env, "PGSERVICE=supermetry", "PGSERVICEFILE=/dev/stdin")
	}
}

func Secrets(dsn string, env map[string]string) []string {
	secrets := []string{dsn}
	for _, key := range []string{"PGPASSWORD", "PGSSLPASSWORD"} {
		for _, value := range []string{env[key], os.Getenv(key)} {
			if value != "" {
				secrets = append(secrets, value, url.QueryEscape(value), url.PathEscape(value))
			}
		}
	}
	return secrets
}
