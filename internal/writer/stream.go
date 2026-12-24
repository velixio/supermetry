package writer

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/health"
	"supermetry/internal/retention"
)

const (
	problemLogEvery = time.Minute
	// problemPatience is how long other errors than a missing permission or
	// partition stay out of the log: most of them end with the next try.
	problemPatience = 5 * time.Second
	// partitionMemory is how long a partition counts as made, so that rows that do
	// not fit into it either are not a reason to make it again for each of them.
	partitionMemory = time.Minute
)

// partition is a place that rows need: a UTC day of a retention class for events
// and sessions, or a month of the heatmaps.
type partition struct {
	class   db.RetentionClass
	day     time.Time
	heatmap bool
}

func rawPartition(class db.RetentionClass, at time.Time) partition {
	at = at.UTC()
	return partition{class: class, day: time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)}
}

func heatmapPartition(day time.Time) partition {
	return partition{day: time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC), heatmap: true}
}

func (p partition) String() string {
	if p.heatmap {
		return "heatmap_cells " + p.day.Format("2006-01")
	}
	return db.RawPartitionName("events", p.class, p.day)
}

// expired says that the retention job would drop the partition at once.
func (p partition) expired(now time.Time) bool {
	if p.heatmap {
		return p.day.Before(retention.HeatmapStart(now))
	}
	return p.class != db.RetForever && retention.RawExpired(p.class, p.day.AddDate(0, 0, 1), now)
}

func (p partition) create(ctx context.Context, pool *pgxpool.Pool) error {
	if p.heatmap {
		return db.EnsureHeatmapPartition(ctx, pool, p.day)
	}
	return db.EnsureRawPartition(ctx, pool, p.class, p.day)
}

// stream is the state of one of the three batch loops. Only its loop uses it.
type stream struct {
	what   string
	now    func() time.Time
	create func(context.Context, partition) error

	made     map[partition]time.Time // when, also if that is impossible
	unplaced map[string]int          // rows left out because of their partition
	since    time.Time               // the first failure in a row
	logged   time.Time
}

func (w *Writer) newStream(what string) *stream {
	return &stream{
		what: what, now: w.now, made: map[partition]time.Time{}, unplaced: map[string]int{},
		create: func(ctx context.Context, p partition) error {
			pool := w.currentPool()
			if pool == nil {
				return errors.New("writer: database pool is nil")
			}
			return p.create(ctx, pool)
		},
	}
}

// try repeats operation until it works, the rows are invalid, or waitCtx ends. It
// makes the partitions that are missing.
func (s *stream) try(waitCtx, attemptCtx context.Context, needs func() []partition, operation func(context.Context) error) error {
	backoff := initialBackoff
	for {
		err := operation(attemptCtx)
		if err == nil {
			s.works()
			return nil
		}
		if missingPartition(err) {
			made, createErr := s.makePartitions(waitCtx, needs())
			switch {
			case createErr != nil:
				err = createErr
			case made:
				continue
			}
		}
		if isPermanentWriteError(err) {
			s.works() // the database answers; the rows are at fault
			return err
		}
		if attemptCtx.Err() != nil {
			return err
		}
		if waitCtx.Err() == nil {
			s.fails(err)
		}
		if err := waitBackoff(waitCtx, backoff); err != nil {
			return err
		}
		backoff = min(backoff*2, maximumBackoff)
	}
}

// makePartitions reports whether it made one. It does not try those that have
// expired or cannot exist. An error is a reason to try again later.
func (s *stream) makePartitions(ctx context.Context, needed []partition) (made bool, err error) {
	now := s.now()
	for _, p := range needed {
		if at, ok := s.made[p]; ok && now.Sub(at) < partitionMemory || p.expired(now) {
			continue
		}
		err := s.create(ctx, p)
		if err != nil && !isPermanentWriteError(err) {
			return made, errPartition{p, err}
		}
		s.made[p] = now
		if err != nil {
			slog.Error("writer cannot make a missing partition", "partition", p.String(), "error", problemText(err))
			continue
		}
		slog.Warn("writer made a missing partition", "partition", p.String())
		made = true
	}
	return made, nil
}

type errPartition struct {
	partition partition
	error
}

func (e errPartition) Error() string {
	return "make partition " + e.partition.String() + ": " + e.error.Error()
}
func (e errPartition) Unwrap() error { return e.error }

func (s *stream) fails(err error) {
	now := time.Now()
	if s.since.IsZero() {
		s.since = now
	}
	var inPartition errPartition
	problem := health.WriterDatabase
	switch {
	case missingAccess(err):
		problem = health.WriterPermission
	case errors.As(err, &inPartition):
		problem = health.WriterPartition
	}
	lasted := now.Sub(s.since)
	if problem == health.WriterDatabase && lasted < problemPatience {
		return
	}
	health.SetWriterProblem(s.what, problem)
	switch {
	case s.logged.IsZero():
		slog.Error("writer cannot store rows and keeps trying", "rows", s.what, "error", problemText(err))
	case now.Sub(s.logged) >= problemLogEvery:
		slog.Error("writer still cannot store rows", "rows", s.what, "for", lasted.Round(time.Second), "error", problemText(err))
	default:
		return
	}
	s.logged = now
}

func (s *stream) works() {
	if !s.logged.IsZero() {
		slog.Info("writer can store rows again", "rows", s.what, "after", time.Since(s.since).Round(time.Second))
	}
	if !s.since.IsZero() {
		health.SetWriterProblem(s.what, health.WriterFine)
	}
	s.since, s.logged = time.Time{}, time.Time{}
}

// leaveOut notes why a row is not written.
func (s *stream) leaveOut(err error, needs []partition) {
	if missingPartition(err) {
		for _, p := range needs {
			s.unplaced[p.String()]++
		}
	}
}

func (s *stream) countInvalid(count int) {
	if count == 0 {
		return
	}
	PoisonDropped.Add(int64(count))
	health.WriterPoisonDropped.Add(uint64(count))
	attributes := []any{"count", count}
	if len(s.unplaced) > 0 {
		names := make([]string, 0, len(s.unplaced))
		without := 0
		for name, rows := range s.unplaced {
			names, without = append(names, name), without+rows
		}
		slices.Sort(names)
		attributes = append(attributes, "without_partition", without, "partitions", names[:min(len(names), 10)])
		clear(s.unplaced)
	}
	slog.Warn("dropped permanently invalid "+s.what, attributes...)
}

func isPermanentWriteError(err error) bool {
	if missingAccess(err) { // an administrator can give it
		return false
	}
	code := pgCode(err)
	return len(code) >= 2 && (code[:2] == "22" || code[:2] == "23" || code[:2] == "42")
}

// missingAccess is a missing permission. Without the one to use the schema,
// PostgreSQL says that the table does not exist, or that there is no schema.
func missingAccess(err error) bool {
	switch pgCode(err) {
	case "42501", "42P01", "3F000":
		return true
	}
	return false
}

// missingPartition recognizes the error by the function that raises it. Its code
// is also the one of a check constraint, and its message depends on the language.
func missingPartition(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.Routine == "ExecFindPartition"
}

func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return ""
	}
	return pgErr.Code
}

// problemText leaves out the details of PostgreSQL, which can quote a row.
func problemText(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		text := pgErr.Message + " (SQLSTATE " + pgErr.Code + ")"
		if pgErr.Code == "42P01" || pgErr.Code == "3F000" {
			text += "; the role of the server may lack USAGE on the schema"
		}
		return text
	}
	return err.Error()
}
