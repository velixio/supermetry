package db

import (
	"runtime"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// defaultMaxConns is the size of the pool when nobody chose one. Reports may use
// half of it. That half is what they could use of the whole pool when it had one
// connection for each CPU, but at least 4. PostgreSQL allows 100 connections by
// default, so with many CPUs the pool stays at one for each of them.
func defaultMaxConns(cpus int) int32 {
	return int32(max(8, cpus, min(2*cpus, 32)))
}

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
	return min(config.MaxConns, int32(max(4, runtime.NumCPU())))
}
