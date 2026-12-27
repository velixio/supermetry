package db

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"regexp"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const pingTimeout = 3 * time.Second

// Knows is a number for what this version understands in the database, for other servers that
// use it at the same time:
//
//	1: a closed day can have only its totals, see day_close.detail_removed_at.
//
// ApplicationName is the name of all connections, and has the number. Versions without a number
// call themselves "supermetry".
const (
	Knows           = 1
	ApplicationName = "supermetry/1"
)

// connectTimeout is for a new connection of the server, unless the database URL sets
// connect_timeout. A connection that gets no answer keeps its place in the pool, also when
// nobody waits for it any more, and the default of the pool is two minutes.
const connectTimeout = 10 * time.Second

// noConnectTimeout is for a connect_timeout of 0, which means no limit, as in libpq. The pool
// would take 0 as its default.
const noConnectTimeout = 100 * 365 * 24 * time.Hour

// choosesConnectTimeout finds the setting in a URL and in a list of keywords and values.
var choosesConnectTimeout = regexp.MustCompile(`(^|[?&\s])connect_timeout\s*=`)

// Open creates and verifies a PostgreSQL connection pool. When nobody chose its
// size, it has one connection for each CPU, but at least 4.
func Open(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := poolConfig(dsn, runtime.NumCPU())
	if err != nil {
		return nil, err
	}
	return openPool(ctx, config)
}

// OpenForServer is Open for the server, which also needs connections for reports.
// When nobody chose the size, the pool is larger, as far as the database allows.
func OpenForServer(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return openForServer(ctx, dsn, runtime.NumCPU())
}

func openForServer(ctx context.Context, dsn string, cpus int) (*pgxpool.Pool, error) {
	config, err := serverConfig(dsn, cpus)
	if err != nil {
		return nil, err
	}
	if wanted := defaultMaxConns(cpus); !chosenMaxConns(dsn) && wanted > config.MaxConns {
		conn, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
		if err != nil {
			return nil, pingError(config, err)
		}
		usable, err := usableConns(ctx, conn)
		if err != nil {
			slog.WarnContext(ctx, "could not read how many connections the database allows; using a small pool",
				"connections", config.MaxConns, "error", err)
		} else if config.MaxConns = limitedMaxConns(cpus, usable); config.MaxConns < wanted {
			slog.InfoContext(ctx, "the database allows few connections; using a smaller pool than usual",
				"connections", config.MaxConns, "usual", wanted, "allowed", usable)
		}
	}
	return openPool(ctx, config)
}

func serverConfig(dsn string, cpus int) (*pgxpool.Config, error) {
	config, err := poolConfig(dsn, cpus)
	if err != nil {
		return nil, err
	}
	if config.ConnConfig.ConnectTimeout == 0 {
		config.ConnConfig.ConnectTimeout = connectTimeout
		if choosesConnectTimeout.MatchString(dsn) || os.Getenv("PGCONNECT_TIMEOUT") != "" {
			config.ConnConfig.ConnectTimeout = noConnectTimeout
		}
	}
	return config, nil
}

func openPool(ctx context.Context, config *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, pingError(config, err)
	}
	return pool, nil
}

func pingError(config *pgxpool.Config, err error) error {
	return fmt.Errorf("ping database: %w%s", err, connectionHint(config.ConnConfig.Host, err))
}

func poolConfig(dsn string, cpus int) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	if !chosenMaxConns(dsn) {
		config.MaxConns = smallMaxConns(cpus)
	}
	config.ConnConfig.RuntimeParams["application_name"] = ApplicationName
	// The pool asks a connection that was idle for a second whether it still works. Without
	// a limit, one that has gone silent uses up all the time of the caller.
	if config.PingTimeout == 0 {
		config.PingTimeout = pingTimeout
	}
	// pgx reserves a 512-entry description cache for each connection, but uses it
	// only in the cache_describe mode, which a DSN may select.
	if config.ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeCacheDescribe {
		config.ConnConfig.DescriptionCacheCapacity = 0
	}
	return config, nil
}

// connectionHint explains the one failure the Docker Compose setup produces on
// its own: the app points at the bundled database's host name, but that
// container was not started.
func connectionHint(host string, err error) string {
	var dnsErr *net.DNSError
	if host == "postgres" && errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return "\nhint: the host \"postgres\" is the bundled database. Start it with `docker compose --profile bundled-db up -d`, or set SUPERMETRY_DATABASE_URL to your own database"
	}
	return ""
}
