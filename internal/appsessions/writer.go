// Package appsessions keeps one state row per Sentry session. A session sends
// several updates (init, then the final status), possibly out of order after a
// retry, so the writer upserts and keeps the worst status seen.
package appsessions

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/lateerase"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
)

const (
	defaultQueue      = 10_000
	defaultBatchSize  = 500
	defaultFlushEvery = time.Second
	shutdownTimeout   = 15 * time.Second
)

// Stats counts named events (sentryingest.Stats satisfies it).
type Stats interface {
	Add(category string, n uint64)
}

// Update is one session update. The hashes are HMACs under the app's secret;
// the raw sid and did never reach this package.
type Update struct {
	at time.Time // of its arrival, set by Enqueue

	SiteID                         int32
	SessionHash, InstallHash       []byte
	Started                        time.Time
	Release, Environment, Platform string
	Status                         string
	Errors                         int
	DurationMS                     *int64
	Init                           bool
}

// Rank orders statuses by severity: ok < exited < errored < abnormal < crashed.
// An unknown status ranks as ok.
func Rank(status string) int {
	switch status {
	case "exited":
		return 1
	case "errored":
		return 2
	case "abnormal":
		return 3
	case "crashed":
		return 4
	}
	return 0
}

var statusByRank = [...]string{"ok", "exited", "errored", "abnormal", "crashed"}

// WriterConfig tunes a Writer. Zero values use the defaults.
type WriterConfig struct {
	Stored     func(siteID int32)
	QueueSize  int
	BatchSize  int
	FlushEvery time.Duration
	// Drop, when set, counts a session that is not stored in the statistics of its project.
	Drop func(siteID int32, at time.Time, reason dropstats.Reason)
}

// Writer upserts session updates in batches. Enqueue never blocks and never
// touches the database: a full queue drops the update and counts it.
//
// While the database is away, the batch being written is tried again until it is stored.
// Its updates keep their places in the queue, so memory does not grow. Writing a batch again
// is safe, because the upsert is idempotent.
type Writer struct {
	stored     func(siteID int32)
	pool       *pgxpool.Pool
	stats      Stats
	ch         chan *Update
	batchSize  int
	flushEvery time.Duration
	drop       func(siteID int32, at time.Time, reason dropstats.Reason)
	stopLimit  time.Duration
	places     atomic.Int64 // updates that are queued or being written

	closeMu sync.RWMutex
	closed  bool
	done    chan struct{}
	stop    chan struct{}

	work     context.Context // ends when the time for the stop is over
	stopWork context.CancelFunc

	mu         sync.Mutex
	partitions map[time.Time]struct{}
}

// NewWriter builds a writer and starts its flush loop. Close stops it.
func NewWriter(pool *pgxpool.Pool, cfg WriterConfig, stats Stats) *Writer {
	w := newWriter(pool, cfg, stats)
	w.start()
	return w
}

func newWriter(pool *pgxpool.Pool, cfg WriterConfig, stats Stats) *Writer {
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultQueue
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.FlushEvery <= 0 {
		cfg.FlushEvery = defaultFlushEvery
	}
	work, stopWork := context.WithCancel(context.Background())
	return &Writer{
		work: work, stopWork: stopWork,
		stored: cfg.Stored, pool: pool, stats: stats, ch: make(chan *Update, cfg.QueueSize), batchSize: cfg.BatchSize,
		flushEvery: cfg.FlushEvery, drop: cfg.Drop, stopLimit: shutdownTimeout,
		done: make(chan struct{}), stop: make(chan struct{}), partitions: map[time.Time]struct{}{},
	}
}

func (w *Writer) start() { go w.loop() }

// Enqueue queues one update. It reports false when the queue is full (counted
// as session_queue_full) or the writer is closed.
func (w *Writer) Enqueue(u Update) bool {
	u.at = time.Now()
	w.closeMu.RLock()
	defer w.closeMu.RUnlock()
	if w.closed {
		return false
	}
	if w.places.Add(1) > int64(cap(w.ch)) {
		w.places.Add(-1)
		if w.stats != nil {
			w.stats.Add("session_queue_full", 1)
		}
		return false
	}
	w.ch <- &u // there is room: it has a place
	return true
}

// Close is CloseBy with the usual limit.
func (w *Writer) Close() { w.CloseBy(time.Now().Add(w.stopLimit)) }

// CloseBy stops accepting updates, writes what is queued and waits for the flush loop to
// end. When the time is over it gives up what is left. It is safe to call more than once.
func (w *Writer) CloseBy(until time.Time) {
	w.closeMu.Lock()
	if w.closed {
		w.closeMu.Unlock()
		<-w.done
		return
	}
	w.closed = true
	w.closeMu.Unlock()
	defer time.AfterFunc(time.Until(until), w.stopWork).Stop()
	close(w.stop)
	<-w.done
}

func (w *Writer) loop() {
	defer close(w.done)
	defer w.stopWork()
	work := w.work
	keep := &dbretry.Keeper{Stopping: w.stop, Growing: true, Log: outage.Log{
		Start: "app sessions cannot be stored; they wait and are tried again", Still: "app sessions still cannot be stored",
		End: "app sessions can be stored again"}}
	ticker := time.NewTicker(w.flushEvery)
	defer ticker.Stop()
	var batch []Update // grows with traffic, up to batchSize
	flush := func() {
		if len(batch) > 0 {
			w.store(work, keep, batch)
			clear(batch)
			batch = batch[:0]
		} else {
			batch = nil // a quiet interval: give a burst's buffer back
		}
	}
	for {
		select {
		case u := <-w.ch:
			batch = append(batch, *u)
			if len(batch) >= w.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-w.stop:
			for {
				select {
				case u := <-w.ch:
					batch = append(batch, *u)
					if len(batch) >= w.batchSize {
						flush()
					}
					continue
				default:
				}
				break
			}
			flush()
			return
		}
	}
}

// store writes a batch, for as long as it takes while the database is away. Sessions that the
// database refuses are dropped alone. They, and what is left when work ends, are counted.
func (w *Writer) store(work context.Context, keep *dbretry.Keeper, batch []Update) {
	defer w.places.Add(-int64(len(batch)))
	lost, err := rowbatch.Batch[Update]{
		Site: func(u *Update) int32 { return u.SiteID }, Keeper: keep, Write: w.upsert,
		Lost: func(sessions []Update) {
			for _, u := range sessions {
				if w.drop != nil {
					w.drop(u.SiteID, u.at, dropstats.AppNotStored)
				}
			}
		},
	}.Store(work, merge(batch))
	if err != nil {
		health.AppIngestWriteFailed.Add(uint64(lost))
		if w.stats != nil {
			w.stats.Add("session_write_failed", uint64(lost))
		}
		slog.Error("app sessions are lost", "sessions", lost, "error", dbretry.Describe(err))
	}
}

type key struct {
	site    int32
	session string
}

// merge folds updates of the same session into one row (the same rules as the
// upsert), because one INSERT cannot touch a row twice.
func merge(batch []Update) []Update {
	idx := make(map[key]int, len(batch))
	out := make([]Update, 0, len(batch))
	for _, u := range batch {
		k := key{u.SiteID, string(u.SessionHash)}
		i, ok := idx[k]
		if !ok {
			idx[k] = len(out)
			out = append(out, u)
			continue
		}
		cur := &out[i]
		if Rank(u.Status) > Rank(cur.Status) {
			cur.Status = u.Status
		}
		cur.Errors = max(cur.Errors, u.Errors)
		if u.DurationMS != nil {
			cur.DurationMS = u.DurationMS
		}
		if cur.InstallHash == nil {
			cur.InstallHash, cur.at = u.InstallHash, u.at
		}
		if cur.Release == "" {
			cur.Release = u.Release
		}
		if cur.Environment == "" {
			cur.Environment = u.Environment
		}
		if cur.Platform == "" {
			cur.Platform = u.Platform
		}
	}
	return out
}

// Lock in a consistent order even when two servers see different candidate
// starts for the same session. The next statement gets a fresh snapshot after
// waiting, so it can reuse the first writer's start.
const lockSessionsSQL = `select pg_advisory_xact_lock(k)
from (
  select hashtextextended(encode(session_hash, 'hex'), site_id) as k
  from unnest($1::int[], $2::bytea[]) as u(site_id, session_hash)
) keys
order by k`

// upsertSQL writes a batch with one statement. Rows of deleted sites are
// skipped by the join so one gone site cannot fail the batch. Rank is an
// inline case expression, not a SQL function. The rows have one order, because two servers
// that lock the same ones in different orders deadlock.
const upsertSQL = `
insert into app_sessions (site_id, started, session_hash, install_hash, release, environment, platform, status, errors, duration_ms, updated_at)
select u.site_id, coalesce((
  select a.started from app_sessions a
  where a.site_id = u.site_id and a.session_hash = u.session_hash
  order by a.started limit 1
), u.started), u.session_hash, u.install_hash, u.release, u.environment, u.platform, u.status, u.errors, u.duration_ms, $11
from unnest($1::int[], $2::timestamptz[], $3::bytea[], $4::bytea[], $5::text[], $6::text[], $7::text[], $8::text[], $9::int[], $10::bigint[])
  as u(site_id, started, session_hash, install_hash, release, environment, platform, status, errors, duration_ms)
join sites s on s.id = u.site_id and s.deleted_at is null
order by u.site_id, u.session_hash, u.started
on conflict (site_id, session_hash, started) do update set
  status = case
    when (case excluded.status when 'exited' then 1 when 'errored' then 2 when 'abnormal' then 3 when 'crashed' then 4 else 0 end)
       > (case app_sessions.status when 'exited' then 1 when 'errored' then 2 when 'abnormal' then 3 when 'crashed' then 4 else 0 end)
    then excluded.status else app_sessions.status end,
  errors = greatest(app_sessions.errors, excluded.errors),
  duration_ms = coalesce(excluded.duration_ms, app_sessions.duration_ms),
  install_hash = coalesce(app_sessions.install_hash, excluded.install_hash),
  release = case when app_sessions.release = '' then excluded.release else app_sessions.release end,
  environment = case when app_sessions.environment = '' then excluded.environment else app_sessions.environment end,
  platform = case when app_sessions.platform = '' then excluded.platform else app_sessions.platform end,
  updated_at = excluded.updated_at`

func (w *Writer) upsert(ctx context.Context, batch []Update) error {
	if len(batch) == 0 {
		return nil
	}
	if err := w.ensurePartitions(ctx, batch); err != nil {
		return err
	}
	n := len(batch)
	sites := make([]int32, n)
	started := make([]time.Time, n)
	sessions := make([][]byte, n)
	installs := make([][]byte, n)
	releases := make([]string, n)
	envs := make([]string, n)
	platforms := make([]string, n)
	statuses := make([]string, n)
	errs := make([]int32, n)
	durs := make([]*int64, n)
	for i, u := range batch {
		sites[i], started[i], sessions[i], installs[i] = u.SiteID, u.Started, u.SessionHash, u.InstallHash
		releases[i], envs[i], platforms[i] = u.Release, u.Environment, u.Platform
		statuses[i] = statusByRank[Rank(u.Status)]
		errs[i] = int32(min(max(u.Errors, 0), 1<<30))
		durs[i] = u.DurationMS
	}
	err := pgx.BeginTxFunc(ctx, w.pool, lateerase.TxOptions, func(tx pgx.Tx) error {
		if err := db.LimitSilence(ctx, tx); err != nil {
			return err
		}
		if err := lateerase.Lock(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, lockSessionsSQL, sites, sessions); err != nil {
			return err
		}
		installs, err := withoutErased(ctx, tx, batch, installs)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, upsertSQL, sites, started, sessions, installs, releases, envs, platforms, statuses, errs, durs, time.Now().UTC())
		return err
	})
	if err != nil {
		w.mu.Lock()
		clear(w.partitions) // a partition may have been dropped by retention
		w.mu.Unlock()
		return fmt.Errorf("upsert app sessions: %w", err)
	}
	if w.stored != nil {
		for _, id := range sites {
			w.stored(id)
		}
	}
	return nil
}

// withoutErased returns the install hashes of the batch without those of erased people
// that were in the queue for so long that the erasure can have ended.
func withoutErased(ctx context.Context, tx pgx.Tx, batch []Update, installs [][]byte) ([][]byte, error) {
	var index []int
	var rows []lateerase.Row
	for i, u := range batch {
		if len(u.InstallHash) > 0 && lateerase.Late(u.at) {
			index = append(index, i)
			rows = append(rows, lateerase.Row{Site: u.SiteID, Received: u.at, Install: u.InstallHash})
		}
	}
	erased, err := lateerase.Find(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	kept := slices.Clone(installs)
	for n, by := range erased {
		if by.Any() {
			kept[index[n]] = nil
		}
	}
	return kept, nil
}

// ensurePartitions creates the monthly partitions the batch needs; a late
// update can land in a month the regular lookahead never created.
func (w *Writer) ensurePartitions(ctx context.Context, batch []Update) error {
	months := map[time.Time]struct{}{}
	for _, u := range batch {
		t := u.Started.UTC()
		months[time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)] = struct{}{}
	}
	for month := range months {
		w.mu.Lock()
		_, done := w.partitions[month]
		w.mu.Unlock()
		if done {
			continue
		}
		if err := db.EnsureAppEventPartitions(ctx, w.pool, month, month.AddDate(0, 1, 0)); err != nil {
			return err
		}
		w.mu.Lock()
		w.partitions[month] = struct{}{}
		w.mu.Unlock()
	}
	return nil
}
