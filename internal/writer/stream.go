package writer

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/health"
	"supermetry/internal/retention"
)

const (
	problemLogEvery = time.Minute
	// problemPatience is how long other errors than a missing permission or
	// partition stay out of the log: most of them end with the next try.
	problemPatience = 5 * time.Second
	// partitionEvery is how long the writer leaves a partition alone after it has
	// tried to make it: each try can hold up the readers of the table.
	partitionEvery = time.Minute
	// partitionLimit bounds one round of making partitions, with the wait for a
	// connection.
	partitionLimit = 30 * time.Second
)

// partition is a place that rows need: a UTC day of a retention class for events
// and sessions, or a month of the heatmaps.
type partition struct {
	class   db.RetentionClass
	day     time.Time
	table   string // "sessions" for visits; both tables get theirs together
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
	return db.RawPartitionName(cmp.Or(p.table, "events"), p.class, p.day)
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

// stream stores the rows of one of the three batch loops. Only its loop uses it.
//
// A row whose partition is missing does not hold up the others: it waits in held
// while the partition is made next to the loop.
type stream[T any] struct {
	what   string
	place  func(*T) partition
	key    func(*T) any        // rows with the same key are one row; nil if none are
	merge  func(old *T, new T) // makes them one
	limit  int                 // how many rows may wait for their partition
	now    func() time.Time
	create func(context.Context, partition) error

	held    []T // the oldest first
	ready   []T // those of held that are being stored
	rows    []T // the other rows that are being stored
	absent  map[partition]bool
	tried   map[partition]time.Time // when a partition was made or turned out to be impossible
	changed bool                    // some of the held rows can be tried again
	pause   time.Time               // they are not tried before, because a day was being closed
	round   *round
	next    time.Time // no round starts before
	last    string    // the partition that failed last; the next round starts after it

	invalid  int
	unclear  int            // rows whose commit got no answer until a stop had no time left
	crowded  int            // rows left out because too many wait
	untold   int            // those that are not in the log yet
	told     time.Time      // when the log named the last ones
	unplaced map[string]int // rows left out because of their partition

	storing, making trouble
	waiting         context.Context // of try while it runs
	tries           *dbretry.Tries  // set when the stop begins
	unmade          error           // why the last round did not make all partitions
	retry           time.Duration   // the pause after errDayClosing for the held rows
	overflow        func() int      // limits what collects elsewhere while nothing can be stored
}

// round is one attempt to make partitions.
type round struct {
	done   chan struct{}
	cancel context.CancelFunc
	// These are complete when done is closed.
	made, impossible []partition
	err              error // the first reason to try again later
	failed           partition
}

func newStream[T any](w *Writer, what string, limit int, place func(*T) partition) *stream[T] {
	return &stream[T]{
		what: what, place: place, limit: limit, now: w.now, retry: lateRetryPause,
		absent: map[partition]bool{}, tried: map[partition]time.Time{}, unplaced: map[string]int{},
		storing: trouble{key: what, texts: [3]string{"writer cannot store rows and keeps trying", "writer still cannot store rows", "writer can store rows again"}},
		making: trouble{key: what + " without a partition", texts: [3]string{"writer cannot make a partition for now; its rows wait",
			"writer still cannot make a partition; its rows wait", "writer has no rows left that wait for a partition"}},
		create: func(ctx context.Context, p partition) error {
			pool := w.currentPool()
			if pool == nil {
				return errors.New("writer: database pool is nil")
			}
			return p.create(ctx, pool)
		},
	}
}

// flush stores the held rows that can be stored now, and then rows. The first
// done rows are written, left out, or held; after an error, the caller must not
// pass those again. Held rows that need the lock of a day close do not stop it.
func (s *stream[T]) flush(waitCtx, attemptCtx context.Context, rows []T, write func(context.Context, []T) error) (done int, err error) {
	defer s.report()
	s.rows = rows
	defer func() { s.rows = nil }()
	s.advance()
	if !time.Now().Before(s.pause) {
		if err := s.flushHeld(waitCtx, attemptCtx, write); errors.Is(err, errDayClosing) {
			s.pause = time.Now().Add(s.retry)
		} else if err != nil {
			return 0, err
		}
	}
	done, err = s.store(waitCtx, attemptCtx, rows, write)
	s.advance()
	return done, err
}

func (s *stream[T]) flushHeld(waitCtx, attemptCtx context.Context, write func(context.Context, []T) error) error {
	if !s.changed {
		return nil
	}
	s.changed = false
	s.join()
	var ready, held []T
	for _, row := range s.held {
		if s.absent[s.place(&row)] {
			held = append(held, row)
		} else {
			ready = append(ready, row)
		}
	}
	s.held = held
	defer func() { s.ready = nil }()
	for len(ready) > 0 {
		s.ready = ready
		part := ready[:min(len(ready), batchSize)]
		done, err := s.store(waitCtx, attemptCtx, part, write)
		ready = ready[done:]
		if err != nil {
			s.held, s.changed = append(ready, s.held...), true
			return err
		}
	}
	return nil
}

// finish is the last flush of the held rows at a stop. It gives their partitions one more
// chance, and others until ctx ends while the database is away or busy. Rows that are still
// held afterwards are lost.
func (s *stream[T]) finish(ctx context.Context, write func(context.Context, []T) error) error {
	s.next = time.Time{}
	for len(s.held) > 0 {
		s.advance()
		if r := s.round; r != nil {
			select {
			case <-r.done:
			case <-ctx.Done():
				r.cancel()
				<-r.done
			}
			s.advance()
		}
		if !s.changed {
			if s.unmade == nil || missingAccess(s.unmade) || dbretry.Blame(s.unmade) != dbretry.Database || waitBackoff(ctx, dbretry.StopPause) != nil {
				break
			}
			s.next = time.Time{}
			continue
		}
		err := s.flushHeld(ctx, ctx, write)
		if errors.Is(err, errDayClosing) {
			err = waitBackoff(ctx, initialBackoff)
		}
		if err != nil {
			return err
		}
	}
	s.report()
	if len(s.held) > 0 {
		return errors.New("writer: rows wait for a partition that cannot be made")
	}
	return nil
}

// store writes rows in one piece, and in ever smaller parts if one of them is
// invalid, which it leaves out. It may change their order. The rows are done from
// the start: after an error, the first done rows are written, left out or held,
// and none of the others is.
func (s *stream[T]) store(waitCtx, attemptCtx context.Context, rows []T, write func(context.Context, []T) error) (done int, err error) {
	if len(s.absent) > 0 {
		slices.SortStableFunc(rows, func(a, b T) int { return cmp.Compare(s.rank(&a), s.rank(&b)) })
		for done < len(rows) && s.absent[s.place(&rows[done])] {
			done++
		}
		s.hold(rows[:done])
		rows = rows[done:]
	}
	if len(rows) == 0 {
		return done, nil
	}
	err = s.try(waitCtx, attemptCtx, func(ctx context.Context) error { return write(ctx, rows) })
	var parts [][]T
	switch {
	case err == nil:
		return done + len(rows), nil
	case dbretry.Unanswered(err): // they may be stored, and nobody may store them twice
		s.unclear += len(rows)
		return done + len(rows), err
	case missingPartition(err):
		if parts = s.byPartition(rows); len(parts) == 1 {
			s.misses(rows)
			return done + len(rows), nil
		}
	case !isPermanentWriteError(err):
		return done, err
	case len(rows) == 1:
		s.invalid++
		return done + 1, nil
	default:
		parts = [][]T{rows[:len(rows)/2], rows[len(rows)/2:]}
	}
	for _, part := range parts {
		// Many invalid rows take long. After a stop, the caller goes on with a limit.
		if err := waitCtx.Err(); err != nil {
			return done, err
		}
		partDone, err := s.store(waitCtx, attemptCtx, part, write)
		done += partDone
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

// rank puts the rows without a partition first.
func (s *stream[T]) rank(row *T) int {
	if s.absent[s.place(row)] {
		return 0
	}
	return 1
}

// byPartition sorts the rows by partition and returns those of each.
func (s *stream[T]) byPartition(rows []T) (parts [][]T) {
	order := map[partition]int{}
	for i := range rows {
		if p := s.place(&rows[i]); order[p] == 0 {
			order[p] = len(order) + 1
		}
	}
	slices.SortStableFunc(rows, func(a, b T) int { return cmp.Compare(order[s.place(&a)], order[s.place(&b)]) })
	start := 0
	for i := range rows {
		if i+1 == len(rows) || s.place(&rows[i]) != s.place(&rows[i+1]) {
			parts, start = append(parts, rows[start:i+1]), i+1
		}
	}
	return parts
}

// misses handles rows whose partition is missing. They wait for it, or are left
// out if it cannot exist.
func (s *stream[T]) misses(rows []T) {
	p := s.place(&rows[0])
	if at, ok := s.tried[p]; p.expired(s.now()) || ok && time.Since(at) < partitionEvery {
		s.invalid += len(rows)
		s.unplaced[p.String()] += len(rows)
		return
	}
	s.absent[p] = true
	s.hold(rows)
}

// hold keeps copies of the rows. When too many wait, the oldest are left out, so
// that new rows always find a place.
func (s *stream[T]) hold(rows []T) {
	s.held = append(s.held, rows...)
	if len(s.held) > s.limit {
		s.join()
	}
	if over := len(s.held) - s.limit; over > 0 {
		s.held = slices.Delete(s.held, 0, over)
		s.crowded += over
	}
}

// join makes one row of the held rows with the same key.
func (s *stream[T]) join() {
	s.held = s.joined(s.held)
}

func (s *stream[T]) joined(rows []T) []T {
	if s.key == nil {
		return rows
	}
	at := make(map[any]int, len(rows))
	joined := rows[:0]
	for _, row := range rows {
		key := s.key(&row)
		if i, ok := at[key]; ok {
			s.merge(&joined[i], row)
			continue
		}
		at[key] = len(joined)
		joined = append(joined, row)
	}
	clear(rows[len(joined):])
	return joined
}

// advance takes the result of a round of making partitions and starts the next.
func (s *stream[T]) advance() {
	if r := s.round; r != nil {
		select {
		case <-r.done:
			s.round = nil
			s.take(r)
		default:
			return
		}
	}
	now := s.now()
	for p := range s.absent {
		if p.expired(now) {
			delete(s.absent, p)
			s.changed = true
		}
	}
	if len(s.absent) == 0 {
		s.making.ends()
		return
	}
	if time.Now().Before(s.next) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), partitionLimit)
	s.round = &round{done: make(chan struct{}), cancel: cancel}
	go s.round.run(ctx, s.needed(), s.what, s.create)
}

// needed lists the missing partitions, those after the one that failed last first,
// so that a lock on one class does not hold up the others.
func (s *stream[T]) needed() []partition {
	return slices.SortedFunc(maps.Keys(s.absent), func(a, b partition) int {
		x, y := a.String(), b.String()
		if (x > s.last) != (y > s.last) {
			return cmp.Compare(y, s.last) - cmp.Compare(x, s.last)
		}
		return cmp.Compare(x, y)
	})
}

func (r *round) run(ctx context.Context, needed []partition, what string, create func(context.Context, partition) error) {
	defer close(r.done)
	defer r.cancel()
	for _, p := range needed {
		switch err := create(ctx, p); {
		case err == nil:
			slog.Warn("a partition was missing and exists now", "partition", p.String(), "rows", what)
			r.made = append(r.made, p)
		case isPermanentWriteError(err):
			slog.Error("writer cannot make a missing partition", "partition", p.String(), "rows", what, "error", problemText(err))
			r.impossible = append(r.impossible, p)
		default:
			if r.err == nil {
				r.err, r.failed = err, p
			}
			if ctx.Err() != nil || pgCode(err) == "55P03" {
				return // the next would wait for the same lock, and readers with it
			}
		}
	}
}

func (s *stream[T]) take(r *round) {
	now := time.Now()
	for _, p := range append(r.made, r.impossible...) {
		delete(s.absent, p)
		s.tried[p] = now
		s.changed = true
	}
	maps.DeleteFunc(s.tried, func(_ partition, at time.Time) bool { return now.Sub(at) >= partitionEvery })
	s.next, s.unmade = time.Time{}, r.err
	if r.err == nil {
		return
	}
	s.next, s.last = now.Add(partitionEvery), r.failed.String()
	problem := health.WriterPartition
	if missingAccess(r.err) {
		problem = health.WriterPermission
	}
	s.making.goesOn(problem, r.err, "partition", r.failed.String(), "waiting", len(s.held))
}

// attempt runs operation once. During a stop it has its own limit.
func (s *stream[T]) attempt(ctx context.Context, operation func(context.Context) error) error {
	if s.tries == nil {
		return operation(ctx)
	}
	one, end := s.tries.Begin(ctx, stopAttempt)
	defer end()
	return operation(one)
}

// try repeats operation until it works, the rows are at fault, or waitCtx ends. A
// day that is being closed is no trouble: that is left to the caller, which goes on
// with other rows.
func (s *stream[T]) try(waitCtx, attemptCtx context.Context, operation func(context.Context) error) error {
	s.waiting = waitCtx
	defer func() { s.waiting = nil }()
	backoff := initialBackoff
	for {
		err := s.attempt(attemptCtx, operation)
		if err == nil || isPermanentWriteError(err) {
			s.storing.ends() // the database answers
			return err
		}
		if errors.Is(err, errDayClosing) {
			s.storing.ends()
			return err
		}
		if attemptCtx.Err() != nil || dbretry.Unanswered(err) {
			return err
		}
		if waitCtx.Err() == nil {
			s.fails(err)
		}
		if err := waitBackoff(waitCtx, backoff); err != nil {
			return err
		}
		longest := maximumBackoff
		if s.tries != nil {
			longest = dbretry.StopPause
		}
		backoff = min(backoff*2, longest)
	}
}

func (s *stream[T]) fails(err error) {
	if s.overflow != nil {
		s.crowded += s.overflow()
		s.report()
	}
	if missingAccess(err) {
		s.storing.goesOn(health.WriterPermission, err)
	} else if s.storing.lasts() >= problemPatience {
		s.storing.goesOn(health.WriterDatabase, err)
	}
}

// asks is fails for an attempt that goes on, because the outcome of its commit is not known
// yet. See dbretry.Once.
func (s *stream[T]) asks(err error) {
	if s.waiting != nil && s.waiting.Err() == nil {
		s.fails(err)
	}
}

// trouble is a problem that goes on, for the log and for Data health.
type trouble struct {
	key    string
	texts  [3]string // at its start, about once a minute, and at its end
	since  time.Time
	logged time.Time
}

// lasts is the time since the first call.
func (t *trouble) lasts() time.Duration {
	if t.since.IsZero() {
		t.since = time.Now()
	}
	return time.Since(t.since)
}

func (t *trouble) goesOn(state health.WriterState, err error, more ...any) {
	lasted := t.lasts()
	health.SetWriterProblem(t.key, state)
	attributes := append([]any{"rows", t.key, "error", problemText(err)}, more...)
	switch {
	case t.logged.IsZero():
		slog.Error(t.texts[0], attributes...)
	case time.Since(t.logged) >= problemLogEvery:
		slog.Error(t.texts[1], append(attributes, "for", lasted.Round(time.Second))...)
	default:
		return
	}
	t.logged = time.Now()
}

func (t *trouble) ends() {
	if !t.logged.IsZero() {
		slog.Info(t.texts[2], "rows", t.key, "after", time.Since(t.since).Round(time.Second))
		health.SetWriterProblem(t.key, health.WriterFine)
	}
	t.since, t.logged = time.Time{}, time.Time{}
}

// report counts the rows that were left out.
func (s *stream[T]) report() {
	if count := s.invalid; count > 0 {
		PoisonDropped.Add(int64(count))
		health.WriterPoisonDropped.Add(uint64(count))
		attributes := []any{"count", count}
		if len(s.unplaced) > 0 {
			names := slices.Sorted(maps.Keys(s.unplaced))
			without := 0
			for _, rows := range s.unplaced {
				without += rows
			}
			attributes = append(attributes, "without_partition", without, "partitions", names[:min(len(names), 10)])
			clear(s.unplaced)
		}
		slog.Warn("dropped permanently invalid "+s.what, attributes...)
	}
	if count := s.crowded; count > 0 {
		PoisonDropped.Add(int64(count))
		health.WriterPoisonDropped.Add(uint64(count))
		s.untold += count
	}
	if s.untold > 0 && time.Since(s.told) >= problemLogEvery {
		slog.Error("writer left out the oldest "+s.what+", because too many wait", "count", s.untold)
		s.untold, s.told = 0, time.Now()
	}
	if count := s.unclear; count > 0 {
		ShutdownAbandoned.Add(int64(count))
		health.WriterShutdownAbandoned.Add(uint64(count))
		slog.Error("the database did not say whether it has stored the last "+s.what+" before the stop", "count", count)
	}
	s.invalid, s.crowded, s.unclear = 0, 0, 0
}

// stop ends a round of making partitions that still runs.
func (s *stream[T]) stop() {
	if s.round != nil {
		s.round.cancel()
		<-s.round.done
	}
	s.told = time.Time{}
	s.report()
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
