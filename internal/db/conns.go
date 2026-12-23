package db

import (
	"context"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// spareConns stay free for other programs, such as a command or a backup that
// runs beside the server.
const spareConns = 3

// smallMaxConns is the size of a pool that does not serve reports.
func smallMaxConns(cpus int) int32 { return int32(max(4, cpus)) }

// defaultMaxConns is the size of the server's pool when nobody chose one. Reports may use
// half of it. That half is what they could use of the whole pool when it had one
// connection for each CPU, but at least 4. PostgreSQL allows 100 connections by
// default, so with many CPUs the pool stays at one for each of them.
func defaultMaxConns(cpus int) int32 {
	return int32(max(8, cpus, min(2*cpus, 32)))
}

// limitedMaxConns is defaultMaxConns for a database that lets this role open only
// usable connections: the pool, the second pool and the spare connections fit in
// them. It is never less than smallMaxConns.
func limitedMaxConns(cpus, usable int) int32 {
	small := smallMaxConns(cpus)
	return max(small, min(defaultMaxConns(cpus), int32(usable-spareConns)-small))
}

// usableConns reads how many connections the database lets this role open, and
// closes conn. PostgreSQL has reserved_connections since version 16.
func usableConns(ctx context.Context, conn *pgx.Conn) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer conn.Close(ctx)
	var usable int
	err := conn.QueryRow(ctx, usableConnsSQL).Scan(&usable)
	return usable, err
}

// A limit of -1 means none. least ignores null.
const usableConnsSQL = `
select least(
	current_setting('max_connections')::int
		- current_setting('superuser_reserved_connections')::int
		- coalesce(current_setting('reserved_connections', true)::int, 0),
	(select rolconnlimit from pg_roles where rolname = session_user and rolconnlimit >= 0),
	(select datconnlimit from pg_database where datname = current_database() and datconnlimit >= 0))`

// chosenMaxConns reports whether the connection string sets the size of the pool.
// SUPERMETRY_DATABASE_MAX_CONNS is in it too (see the config package).
func chosenMaxConns(dsn string) bool {
	config, err := pgx.ParseConfig(dsn) // leaves the pool's options with the others
	return err == nil && config.RuntimeParams["pool_max_conns"] != ""
}

// SecondPoolConns is the size of another pool that a part of the server opens
// beside the one of config: the same when it was chosen, and otherwise one for
// each CPU, but at least 4, because only reports need the larger default.
func SecondPoolConns(config *pgxpool.Config) int32 {
	if chosenMaxConns(config.ConnString()) {
		return config.MaxConns
	}
	return min(config.MaxConns, smallMaxConns(runtime.NumCPU()))
}
