package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// partitionExec is what the partition helpers need: run one statement and read
// the catalogue. A pgx.Tx satisfies it, and so does stepwise.
type partitionExec interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// partitionLockTimeout bounds how long one CREATE ... PARTITION OF waits for
// its parent. A waiting AccessExclusiveLock queues every later reader of that
// parent behind it, so it gives up quickly and retries instead.
const partitionLockTimeout = "2s"

const partitionAttempts = 6

// partitionTry is how long one attempt may take in all. An attempt waits for each lock for
// partitionLockTimeout at most and then creates empty tables, so only a connection that has
// fallen silent needs this long. PostgreSQL ends its transaction earlier, see SilenceSettings.
const partitionTry = time.Minute

// stepwise runs each statement in its own transaction under the partition
// advisory lock, so partition creation never holds a lock on one parent while
// waiting for another. Lock timeouts and deadlocks are retried with backoff;
// every statement is idempotent (IF NOT EXISTS).
type stepwise struct {
	pool     *pgxpool.Pool
	attempts int // partitionAttempts if 0
}

func (s stepwise) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.pool.QueryRow(ctx, sql, args...)
}

func (s stepwise) Exec(ctx context.Context, sql string, args ...any) (tag pgconn.CommandTag, err error) {
	err = underPartitionLock(ctx, s.pool, cmp.Or(s.attempts, partitionAttempts), func(ctx context.Context, tx pgx.Tx) error {
		tag, err = tx.Exec(ctx, sql, args...)
		return err
	})
	return tag, err
}

// createPartitions runs create in one transaction under the partition advisory
// lock.
func createPartitions(ctx context.Context, pool *pgxpool.Pool, create func(context.Context, pgx.Tx) error) error {
	return underPartitionLock(ctx, pool, partitionAttempts, create)
}

// underPartitionLock runs create in a transaction. Every creation of a partition outside the
// migrations goes through it. It tries again after a lock timeout, a deadlock, a connection
// that has fallen silent, or one that the database ended because this server was silent. Then
// nothing is committed, and what create does can be done again.
//
// The transaction holds locks that stop every reader and writer of the parent tables, so it
// must not outlive its client: the database ends it 10 seconds after the last statement. The
// first statement also limits the wait for a lock, the partition lock included. Who waits for
// that one has no lock on a table yet. Who waits for a parent table makes others queue behind
// it, for the 2 seconds of partitionLockTimeout, and then gives up all its locks.
func underPartitionLock(ctx context.Context, pool *pgxpool.Pool, attempts int, create func(context.Context, pgx.Tx) error) error {
	for attempt := 1; ; attempt++ {
		try, cancel := context.WithTimeout(ctx, partitionTry)
		err := pgx.BeginFunc(try, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(try, `select set_config('lock_timeout', $1, true), `+SilenceSettings, partitionLockTimeout); err != nil {
				return fmt.Errorf("limit partition creation: %w", err)
			}
			if _, err := tx.Exec(try, `select pg_advisory_xact_lock(hashtext('supermetry:partitions:' || current_schema()))`); err != nil {
				return fmt.Errorf("lock partition creation: %w", err)
			}
			return create(try, tx)
		})
		silent := try.Err() != nil && ctx.Err() == nil
		cancel()
		if err == nil || !IsLockError(err) && !endedForSilence(err) && !silent || attempt >= attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(min(attempt, 20)) * 100 * time.Millisecond):
		}
	}
}

// IsLockError reports a deadlock (40P01) or lock timeout (55P03).
func IsLockError(err error) bool {
	return hasCode(err, "40P01", "55P03")
}

// endedForSilence reports that the database ended the connection because no statement came
// for the time of idle_in_transaction_session_timeout.
func endedForSilence(err error) bool {
	return hasCode(err, "25P03")
}

// IsUndefinedTable reports that a table is not there, such as a partition that was dropped.
func IsUndefinedTable(err error) bool { return hasCode(err, "42P01") }

func hasCode(err error, codes ...string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && slices.Contains(codes, pgErr.Code)
}

// IsPassing reports that a partition could not be created for a reason that passes by itself:
// a lock, a timeout or a connection that fell silent.
func IsPassing(err error) bool {
	return IsLockError(err) || endedForSilence(err) || errors.Is(err, context.DeadlineExceeded)
}

// RetentionClass is the number of days hot analytics data is retained.
// RetForever has no expiry and uses monthly rather than daily partitions.
type RetentionClass int16

const (
	RetForever RetentionClass = 0
	Ret7       RetentionClass = 7
	Ret30      RetentionClass = 30
	Ret90      RetentionClass = 90
	Ret365     RetentionClass = 365
)

var retentionClasses = []RetentionClass{Ret7, Ret30, Ret90, Ret365, RetForever}

// RetentionClasses returns every retention class.
func RetentionClasses() []RetentionClass { return slices.Clone(retentionClasses) }

var monthlyDayTables = []string{
	"heatmap_cells",
	"replay_sessions",
	"sessions_closed",
	"verified_page_sessions",
	"verified_page_day",
	"custom_closed",
	"cube_day",
	"visitor_day",
	"rollup_day",
	"rollup_day_dim",
}

// Partition describes a leaf partition below a retention-class partition.
type Partition struct {
	Name   string
	Parent string // only from ListMonthlyPartitions
	Class  RetentionClass
	From   time.Time
	To     time.Time
}

// EnsurePartitions creates every hot-tier partition needed to cover [from, to).
func EnsurePartitions(ctx context.Context, pool *pgxpool.Pool, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}

	// One short transaction per partition: a single transaction across every
	// parent held AccessExclusiveLock on each until commit and deadlocked with
	// readers that touch two parents (rollup backfill, demo seeding).
	tx := stepwise{pool: pool}
	for _, table := range []string{"events", "sessions"} {
		for _, class := range retentionClasses {
			if err := ensureTablePartitions(ctx, tx, table, class, from, to); err != nil {
				return err
			}
		}
	}
	if err := EnsureClosedPartitions(ctx, pool, from, to); err != nil {
		return err
	}
	// Migration tests build partitions on schemas older than app_events.
	var hasAppEvents bool
	if err := tx.QueryRow(ctx, `select to_regclass('app_events') is not null`).Scan(&hasAppEvents); err != nil {
		return fmt.Errorf("check app_events: %w", err)
	}
	if hasAppEvents {
		if err := ensureMonthlyTimestampPartitions(ctx, tx, "app_events", from, to); err != nil {
			return err
		}
	}
	var hasActiveDay bool
	if err := tx.QueryRow(ctx, `select to_regclass('app_active_day') is not null`).Scan(&hasActiveDay); err != nil {
		return fmt.Errorf("check app_active_day: %w", err)
	}
	if hasActiveDay {
		if err := ensureMonthlyDayPartitions(ctx, tx, "app_active_day", from, to); err != nil {
			return err
		}
	}
	if err := ensureAppEventBodyPartitions(ctx, tx, from, to); err != nil {
		return err
	}
	if err := ensureAppSessionPartitions(ctx, tx, from, to); err != nil {
		return err
	}
	if err := ensureDailyIfTable(ctx, tx, "spans", from, to); err != nil {
		return err
	}
	if err := ensureDailyIfTable(ctx, tx, "logs", from, to); err != nil {
		return err
	}
	return nil
}

// EnsureClassPartitions creates the events and sessions partitions of one class
// covering [from, to).
func EnsureClassPartitions(ctx context.Context, pool *pgxpool.Pool, class RetentionClass, from, to time.Time) error {
	return ensureClassPartitions(ctx, stepwise{pool: pool}, class, from, to)
}

func ensureClassPartitions(ctx context.Context, tx stepwise, class RetentionClass, from, to time.Time) error {
	for _, table := range []string{"events", "sessions"} {
		if err := ensureTablePartitions(ctx, tx, table, class, from, to); err != nil {
			return err
		}
	}
	return nil
}

// EnsureRawPartition creates the events and sessions partitions of one class that
// hold the UTC day. It tries once: the writer comes back later, so that readers
// do not wait behind it again and again.
func EnsureRawPartition(ctx context.Context, pool *pgxpool.Pool, class RetentionClass, day time.Time) error {
	return ensureClassPartitions(ctx, stepwise{pool: pool, attempts: 1}, class, day, day.Add(time.Nanosecond))
}

// RawPartitionName is the name of the partition of table that holds the UTC day.
func RawPartitionName(table string, class RetentionClass, day time.Time) string {
	layout := "20060102"
	if class == RetForever {
		layout = "200601"
	}
	return table + retentionSuffix(class) + "_" + day.UTC().Format(layout)
}

// HasTables says whether all the tables exist.
func HasTables(ctx context.Context, pool *pgxpool.Pool, names ...string) (bool, error) {
	var all bool
	err := pool.QueryRow(ctx, `select bool_and(to_regclass(name) is not null) from unnest($1::text[]) name`, names).Scan(&all)
	return all, err
}

// EnsureHeatmapPartition creates the heatmap_cells partition of the day's month.
// It tries once.
func EnsureHeatmapPartition(ctx context.Context, pool *pgxpool.Pool, day time.Time) error {
	return ensureMonthlyDayPartitions(ctx, stepwise{pool: pool, attempts: 1}, "heatmap_cells", day, day.Add(time.Nanosecond))
}

// EnsureClosedPartitions creates the monthly partitions of the closed tier
// covering [from, to). Rebuilding a closed day needs only these: creating the
// hot-tier partitions of a day past its retention would leave empty tables for
// the retention job to drop again.
func EnsureClosedPartitions(ctx context.Context, pool *pgxpool.Pool, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}
	tx := stepwise{pool: pool}
	for _, table := range monthlyDayTables {
		if err := ensureMonthlyDayPartitions(ctx, tx, table, from, to); err != nil {
			return err
		}
	}
	return nil
}

// FillRawPartitionGap creates the events and sessions partitions that were never
// made because the server stood still for longer than the lookahead. Late events
// can still belong to those days. It fills each class from its newest partition
// before to on, at most days back and at most the class's own retention before
// to. A day at that edge can have expired already; the retention job drops it
// again. A new database has no gap.
func FillRawPartitionGap(ctx context.Context, pool *pgxpool.Pool, to time.Time, days int) error {
	to = utcDay(to)
	for _, table := range []string{"events", "sessions"} {
		partitions, err := ListPartitions(ctx, pool, table)
		if err != nil {
			return err
		}
		newest := make(map[RetentionClass]time.Time)
		for _, partition := range partitions {
			if partition.From.Before(to) && partition.To.After(newest[partition.Class]) {
				newest[partition.Class] = partition.To
			}
		}
		for class, from := range newest {
			back := days
			if class != RetForever {
				back = min(back, int(class))
			}
			if oldest := to.AddDate(0, 0, -back); from.Before(oldest) {
				from = oldest
			}
			if err := ensureTablePartitions(ctx, stepwise{pool: pool}, table, class, from, to); err != nil {
				return err
			}
		}
	}
	return nil
}

// EnsureDailyPartitions creates the UTC-day partitions (<table>_YYYYMMDD) of a
// table partitioned by a timestamptz column and covering [from, to). Writers
// never call it: a scheduler job and startup pre-create the days ahead.
func EnsureDailyPartitions(ctx context.Context, pool *pgxpool.Pool, table string, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}
	return createPartitions(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return ensureDailyTimestampPartitions(ctx, tx, table, from, to)
	})
}

// EnsureMonthlyPartitions creates the monthly partitions (<table>_YYYYMM) of a
// table partitioned by a timestamp or date column, covering [from, to). The
// metric rollup calls it before writing an hour, which can lie in a month the
// regular lookahead never covered.
func EnsureMonthlyPartitions(ctx context.Context, pool *pgxpool.Pool, table string, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}
	return createPartitions(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return ensureMonthlyDayPartitions(ctx, tx, table, from, to)
	})
}

// ensureDailyIfTable skips tables that older migration-test schemas lack.
func ensureDailyIfTable(ctx context.Context, tx partitionExec, table string, from, to time.Time) error {
	var has bool
	if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&has); err != nil {
		return fmt.Errorf("check %s: %w", table, err)
	}
	if !has {
		return nil
	}
	return ensureDailyTimestampPartitions(ctx, tx, table, from, to)
}

func ensureDailyTimestampPartitions(ctx context.Context, tx partitionExec, table string, from, to time.Time) error {
	for lower := utcDay(from); lower.Before(to); lower = lower.AddDate(0, 0, 1) {
		name := table + "_" + lower.Format("20060102")
		sql := fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')",
			pgx.Identifier{name}.Sanitize(),
			pgx.Identifier{table}.Sanitize(),
			lower.Format(time.RFC3339),
			lower.AddDate(0, 0, 1).Format(time.RFC3339),
		)
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("create %s partition for %s: %w", name, lower.Format(time.DateOnly), err)
		}
	}
	return nil
}

// EnsureAppEventPartitions creates the monthly app_events partitions covering
// [from, to). The app event writer calls it for late reports, whose month the
// regular lookahead may not have created. While another session holds a lock, it
// tries until ctx ends, because the writer gives up a batch after two errors.
func EnsureAppEventPartitions(ctx context.Context, pool *pgxpool.Pool, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}
	return underPartitionLock(ctx, pool, math.MaxInt, func(ctx context.Context, tx pgx.Tx) error {
		if err := ensureMonthlyTimestampPartitions(ctx, tx, "app_events", from, to); err != nil {
			return err
		}
		if err := ensureAppEventBodyPartitions(ctx, tx, from, to); err != nil {
			return err
		}
		return ensureAppSessionPartitions(ctx, tx, from, to)
	})
}

// EnsureAppActiveDayPartitions creates the monthly app_active_day partitions
// covering the days in [from, to). The app rollup calls it before writing a
// day, which can lie in a month the regular lookahead never covered.
func EnsureAppActiveDayPartitions(ctx context.Context, pool *pgxpool.Pool, from, to time.Time) error {
	if !from.Before(to) {
		return nil
	}
	return createPartitions(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return ensureMonthlyDayPartitions(ctx, tx, "app_active_day", from, to)
	})
}

// ensureAppSessionPartitions creates the partitions of app_sessions and
// app_checkins when the tables exist (migration tests build older schemas).
func ensureAppSessionPartitions(ctx context.Context, tx partitionExec, from, to time.Time) error {
	for _, table := range []string{"app_sessions", "app_checkins"} {
		var has bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&has); err != nil {
			return fmt.Errorf("check %s: %w", table, err)
		}
		if !has {
			continue
		}
		if err := ensureMonthlyTimestampPartitions(ctx, tx, table, from, to); err != nil {
			return err
		}
	}
	return nil
}

// ensureAppEventBodyPartitions creates the partitions of app_event_bodies and
// app_event_attachments when the tables exist (migration tests build older
// schemas).
func ensureAppEventBodyPartitions(ctx context.Context, tx partitionExec, from, to time.Time) error {
	for _, table := range []string{"app_event_bodies", "app_event_attachments"} {
		var has bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&has); err != nil {
			return fmt.Errorf("check %s: %w", table, err)
		}
		if !has {
			continue
		}
		if err := ensureMonthlyTimestampPartitions(ctx, tx, table, from, to); err != nil {
			return err
		}
	}
	return nil
}

// ensureMonthlyTimestampPartitions creates UTC-month partitions of a table
// partitioned by a timestamptz column.
func ensureMonthlyTimestampPartitions(ctx context.Context, tx partitionExec, table string, from, to time.Time) error {
	start := time.Date(from.UTC().Year(), from.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for lower := start; lower.Before(to); lower = lower.AddDate(0, 1, 0) {
		upper := lower.AddDate(0, 1, 0)
		name := table + "_" + lower.Format("200601")
		sql := fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')",
			pgx.Identifier{name}.Sanitize(),
			pgx.Identifier{table}.Sanitize(),
			lower.Format(time.RFC3339),
			upper.Format(time.RFC3339),
		)
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("create %s partition for %s: %w", name, lower.Format("2006-01"), err)
		}
	}
	return nil
}

func ensureMonthlyDayPartitions(ctx context.Context, tx partitionExec, table string, from, to time.Time) error {
	start := time.Date(from.UTC().Year(), from.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for lower := start; lower.Before(to); lower = lower.AddDate(0, 1, 0) {
		upper := lower.AddDate(0, 1, 0)
		name := table + "_" + lower.Format("200601")
		sql := fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')",
			pgx.Identifier{name}.Sanitize(),
			pgx.Identifier{table}.Sanitize(),
			lower.Format(time.DateOnly),
			upper.Format(time.DateOnly),
		)
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("create %s partition for %s: %w", name, lower.Format("2006-01"), err)
		}
	}
	return nil
}

func ensureTablePartitions(ctx context.Context, tx partitionExec, table string, class RetentionClass, from, to time.Time) error {
	column := "ts"
	if table == "sessions" {
		column = "start"
	}
	parent := table + retentionSuffix(class)
	start := utcDay(from)
	step := func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }
	nameLayout := "20060102"
	if class == RetForever {
		start = time.Date(from.UTC().Year(), from.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
		step = func(t time.Time) time.Time { return t.AddDate(0, 1, 0) }
		nameLayout = "200601"
	}

	for lower := start; lower.Before(to); lower = step(lower) {
		upper := step(lower)
		name := parent + "_" + lower.Format(nameLayout)
		sql := fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')",
			pgx.Identifier{name}.Sanitize(),
			pgx.Identifier{parent}.Sanitize(),
			lower.Format(time.RFC3339),
			upper.Format(time.RFC3339),
		)
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("create %s partition on %s for %s: %w", name, column, lower.Format(time.DateOnly), err)
		}
	}
	return nil
}

// RawParentName is the table that holds the partitions of a retention class;
// table is events or sessions.
func RawParentName(table string, class RetentionClass) string { return table + retentionSuffix(class) }

func retentionSuffix(class RetentionClass) string {
	if class == RetForever {
		return "_rf"
	}
	return "_r" + strconv.Itoa(int(class))
}

func utcDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

var rangeBoundPattern = regexp.MustCompile(`FROM \('([^']+)'\) TO \('([^']+)'\)`)

// ListPartitions returns the leaf retention partitions below table.
func ListPartitions(ctx context.Context, pool *pgxpool.Pool, table string) ([]Partition, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin listing %s partitions: %w", table, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	// pg_get_expr renders timestamps using the session's TimeZone and
	// DateStyle, so pin both before parsing its catalog output.
	if _, err := tx.Exec(ctx, `set local time zone 'UTC'`); err != nil {
		return nil, fmt.Errorf("set partition listing time zone: %w", err)
	}
	if _, err := tx.Exec(ctx, `set local datestyle = 'ISO, YMD'`); err != nil {
		return nil, fmt.Errorf("set partition listing date style: %w", err)
	}

	partitions, err := listPartitions(ctx, tx, table)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit listing %s partitions: %w", table, err)
	}
	return partitions, nil
}

// listPartitions skips a partition that is dropped while the query runs: its
// name is still visible then, but pg_get_expr already returns NULL.
func listPartitions(ctx context.Context, tx pgx.Tx, table string) ([]Partition, error) {
	rows, err := tx.Query(ctx, `
SELECT leaf.relname,
       pg_get_expr(class.relpartbound, class.oid),
       pg_get_expr(leaf.relpartbound, leaf.oid)
FROM pg_class AS root
JOIN pg_inherits AS class_inherit ON class_inherit.inhparent = root.oid
JOIN pg_class AS class ON class.oid = class_inherit.inhrelid
JOIN pg_inherits AS leaf_inherit ON leaf_inherit.inhparent = class.oid
JOIN pg_class AS leaf ON leaf.oid = leaf_inherit.inhrelid
WHERE root.oid = to_regclass($1)
ORDER BY leaf.relname`, table)
	if err != nil {
		return nil, fmt.Errorf("list %s partitions: %w", table, err)
	}
	defer rows.Close()

	partitions := make([]Partition, 0)
	for rows.Next() {
		var name string
		var classBound, rangeBound *string
		if err := rows.Scan(&name, &classBound, &rangeBound); err != nil {
			return nil, fmt.Errorf("scan %s partition: %w", table, err)
		}
		if classBound == nil || rangeBound == nil {
			continue
		}
		class, err := parseRetentionClass(*classBound)
		if err != nil {
			return nil, fmt.Errorf("partition %s: %w", name, err)
		}
		from, to, err := ParseRangeBound(*rangeBound)
		if err != nil {
			return nil, fmt.Errorf("partition %s: %w", name, err)
		}
		partitions = append(partitions, Partition{Name: name, Class: class, From: from, To: to})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s partitions: %w", table, err)
	}
	return partitions, nil
}

func parseRetentionClass(bound string) (RetentionClass, error) {
	for _, class := range retentionClasses {
		if bound == fmt.Sprintf("FOR VALUES IN ('%d')", class) || bound == fmt.Sprintf("FOR VALUES IN (%d)", class) {
			return class, nil
		}
	}
	return 0, fmt.Errorf("unrecognized retention bound %q", bound)
}

// ParseRangeBound reads a range partition bound rendered by pg_get_expr in ISO date style.
func ParseRangeBound(bound string) (time.Time, time.Time, error) {
	matches := rangeBoundPattern.FindStringSubmatch(bound)
	if len(matches) != 3 {
		return time.Time{}, time.Time{}, fmt.Errorf("unrecognized range bound %q", bound)
	}
	from, err := parsePartitionTime(matches[1])
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse lower bound: %w", err)
	}
	to, err := parsePartitionTime(matches[2])
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse upper bound: %w", err)
	}
	return from, to, nil
}

func parsePartitionTime(value string) (time.Time, error) {
	for _, layout := range []string{time.DateOnly, time.RFC3339, "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05Z07", "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp %q", value)
}
