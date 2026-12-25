package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const migrationCleanupTimeout = 5 * time.Second

// migrationLockTimeout is how long one statement of a migration waits for a table
// that others use. Everything that needs the table later waits behind it, so the wait
// must end. It must also end well before the 30 seconds of the updater. It does not
// limit how long a statement runs. A migration can set another one for itself.
const migrationLockTimeout = 15 * time.Second

// migrationSilence is how long the connection that migrates may be silent between two
// statements. PostgreSQL then ends it, and with it the lock for which every other server waits
// at its start. Without this limit, a server that vanished behind a dead network path keeps
// the lock for as long as TCP takes to notice: hours. It is below the 30 seconds of the
// updater.
//
// It does not end a migration that takes long: PostgreSQL counts only the time in which no
// statement runs, and here there is none between two statements but a round trip. Only if the
// network is away for all of that time just as a statement ends, the migration ends too, and
// the next start does it again. Limits of the
// connection itself, as in SilenceSettings, would break a long migration when the network is
// away for a moment, so they are not used here. If the server vanishes while a statement runs,
// the statement ends first; then the time begins.
const migrationSilence = 20 * time.Second

const lockNotAvailable = "55P03"

type migration struct {
	version int
	name    string
	sql     string
}

// LatestMigrationVersion returns the highest migration version embedded in this
// binary. Callers that gate compatibility should use this instead of maintaining
// a second version constant alongside the migration files.
func LatestMigrationVersion() (int, error) {
	migrations, err := loadMigrations()
	if err != nil {
		return 0, err
	}
	if len(migrations) == 0 {
		return 0, nil
	}
	return migrations[len(migrations)-1].version, nil
}

// Migrate applies each embedded migration once, in numeric order.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	return migrate(ctx, pool, migrations)
}

func migrate(ctx context.Context, pool *pgxpool.Pool, migrations []migration) (resultErr error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Release()

	// The pool keeps the connection, with the limits that it had before.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), migrationCleanupTimeout)
		defer cancel()
		if _, err := conn.Exec(cleanupCtx, `reset idle_in_transaction_session_timeout; reset idle_session_timeout`); err != nil {
			_ = conn.Conn().Close(cleanupCtx)
		}
	}()
	// Before the lock, so that there is no moment with the lock and without the limits.
	if _, err := conn.Exec(ctx, `select set_config('idle_in_transaction_session_timeout', $1, false), set_config('idle_session_timeout', $1, false)`, strconv.FormatInt(migrationSilence.Milliseconds(), 10)); err != nil {
		return fmt.Errorf("limit the silence of the migration connection: %w", err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext('supermetry:migrate:' || current_schema()))`); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), migrationCleanupTimeout)
		defer cancel()

		var unlocked bool
		unlockErr := conn.QueryRow(cleanupCtx, `select pg_advisory_unlock(hashtext('supermetry:migrate:' || current_schema()))`).Scan(&unlocked)
		if unlockErr == nil && unlocked {
			return
		}
		if unlockErr == nil {
			unlockErr = errors.New("advisory lock was not held")
		}
		closeErr := conn.Conn().Close(cleanupCtx)
		resultErr = errors.Join(resultErr, fmt.Errorf("unlock migrations: %w", unlockErr), closeErr)
	}()

	for _, migration := range migrations {
		applied, err := migrationApplied(ctx, conn, migration.version)
		if err != nil {
			return fmt.Errorf("check migration %04d: %w", migration.version, err)
		}
		if applied {
			continue
		}
		if err := applyMigration(ctx, conn, migration); err != nil {
			return err
		}
	}
	return nil
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}

	migrations := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			return nil, fmt.Errorf("migration %q has no numeric prefix", entry.Name())
		}
		version, err := strconv.Atoi(prefix)
		if err != nil || version < 1 {
			return nil, fmt.Errorf("migration %q has invalid numeric prefix", entry.Name())
		}
		contents, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		migrations = append(migrations, migration{version: version, name: entry.Name(), sql: string(contents)})
	}

	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })
	for i := 1; i < len(migrations); i++ {
		if migrations[i-1].version == migrations[i].version {
			return nil, fmt.Errorf("duplicate migration version %04d", migrations[i].version)
		}
	}
	return migrations, nil
}

func migrationApplied(ctx context.Context, conn *pgxpool.Conn, version int) (bool, error) {
	var exists bool
	if err := conn.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&exists); err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	var applied bool
	if err := conn.QueryRow(ctx, `select exists(select 1 from schema_migrations where version = $1)`, version).Scan(&applied); err != nil {
		return false, err
	}
	return applied, nil
}

func applyMigration(ctx context.Context, conn *pgxpool.Conn, migration migration) error {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin migration %04d (%s): %w", migration.version, migration.name, err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), migrationCleanupTimeout)
		defer cancel()
		_ = tx.Rollback(cleanupCtx)
	}()

	slog.InfoContext(ctx, "applying migration; large installs may take a while", "version", migration.version, "name", migration.name)
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, strconv.FormatInt(migrationLockTimeout.Milliseconds(), 10)); err != nil {
		return fmt.Errorf("limit the wait of migration %04d (%s): %w", migration.version, migration.name, err)
	}
	if _, err := tx.Exec(ctx, migration.sql); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable {
			return fmt.Errorf("migration %04d (%s) stopped because another connection uses a table that it changes, probably a backup or a long query; the migrations before it are done; when the other connection has finished, start the new version again, never the previous one: %w", migration.version, migration.name, err)
		}
		return fmt.Errorf("apply migration %04d (%s): %w", migration.version, migration.name, err)
	}
	if _, err := tx.Exec(ctx, `insert into schema_migrations(version) values ($1)`, migration.version); err != nil {
		return fmt.Errorf("record migration %04d (%s): %w", migration.version, migration.name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit migration %04d (%s): %w", migration.version, migration.name, err)
	}
	return nil
}
