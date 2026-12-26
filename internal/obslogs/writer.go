package obslogs

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/lateerase"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
)

const (
	defaultMaxRecords = 100_000
	defaultMaxBytes   = 64 << 20
	defaultBatch      = 2_000
	defaultFlush      = time.Second
	shutdownTimeout   = 20 * time.Second
	partitionRefresh  = 5 * time.Second
)

// WriterConfig tunes a Writer. Zero values use the defaults.
type WriterConfig struct {
	MaxRecords int           // queue capacity in records; 100,000
	MaxBytes   int64         // queue capacity in Record.Size bytes; 64 MiB
	Batch      int           // flush size in records; 2,000
	Flush      time.Duration // flush interval; 1s
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Drop, when set, counts an accepted record that is not stored in the statistics of its
	// project.
	Drop func(siteID int32, at time.Time, reason dropstats.Reason)
}

type queued struct {
	rec  Record
	rid  int64 // the same in each attempt to store it
	size int
	at   time.Time // of its arrival
}

// Writer stores records in the logs table. Enqueue never blocks and never
// touches the database; one goroutine copies batches. The writer never creates
// partitions: a record whose day has no partition (beyond the lookahead, or
// older than retention) is dropped and counted as log_out_of_range.
//
// While the database is away, the batch being written is tried again until it is stored.
// Its records and those behind it keep their places in the queue, so memory does not grow.
type Writer struct {
	pool  *pgxpool.Pool
	cfg   WriterConfig
	stats Stats

	mu     sync.Mutex
	queue  []queued
	held   int   // records that the flusher has taken and not finished
	bytes  int64 // of the queue and of those
	closed bool
	wake   chan struct{}
	stop   chan struct{}
	done   chan struct{}

	work     context.Context // of the flusher; ends when a stop has used up its time
	stopWork context.CancelFunc
	keep     *dbretry.Keeper

	stopLimit time.Duration // how long Close may take

	days        map[string]struct{} // existing partition suffixes (YYYYMMDD); flusher only
	daysChecked time.Time
}

// NewWriter builds a writer and starts its flush goroutine. Close stops it.
func NewWriter(pool *pgxpool.Pool, cfg WriterConfig, stats Stats) *Writer {
	if cfg.MaxRecords <= 0 {
		cfg.MaxRecords = defaultMaxRecords
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = defaultMaxBytes
	}
	if cfg.Batch <= 0 {
		cfg.Batch = defaultBatch
	}
	if cfg.Flush <= 0 {
		cfg.Flush = defaultFlush
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	w := &Writer{
		pool: pool, cfg: cfg, stats: stats,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), stopLimit: shutdownTimeout,
	}
	w.work, w.stopWork = context.WithCancel(context.Background())
	w.keep = &dbretry.Keeper{Stopping: w.stop, Growing: true, Log: outage.Log{
		Start: "log records cannot be stored; they wait and are tried again", Still: "log records still cannot be stored",
		End: "log records can be stored again"}}
	go w.run()
	return w
}

func (w *Writer) count(name string, n int) {
	if w.stats != nil && n > 0 {
		w.stats.Add(name, n)
	}
}

// Enqueue accepts the longest prefix of rs that fits the record and byte
// budgets and reports how many it took. The rest is counted as log_queue_full;
// callers answer 503 when accepted < len(rs). The writer keeps the records.
func (w *Writer) Enqueue(rs []Record) (accepted int) {
	if len(rs) == 0 {
		return 0
	}
	sizes := make([]int, len(rs))
	for i := range rs {
		sizes[i] = rs[i].Size()
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		w.count("log_queue_full", len(rs))
		return 0
	}
	bytes, now := w.bytes, time.Now()
	for accepted < len(rs) {
		if len(w.queue)+w.held+accepted+1 > w.cfg.MaxRecords || bytes+int64(sizes[accepted]) > w.cfg.MaxBytes {
			break
		}
		bytes += int64(sizes[accepted])
		accepted++
	}
	for i := 0; i < accepted; i++ {
		w.queue = append(w.queue, queued{rec: rs[i], rid: rand.Int64(), size: sizes[i], at: now})
	}
	w.bytes = bytes
	full := len(w.queue) >= w.cfg.Batch
	w.mu.Unlock()
	w.count("log_queue_full", len(rs)-accepted)
	if full {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return accepted
}

func (w *Writer) take() []queued {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.queue
	w.queue = nil
	w.held = len(out)
	return out
}

// finished gives the places of records back that are stored or lost.
func (w *Writer) finished(batch []queued) {
	var bytes int64
	for i := range batch {
		bytes += int64(batch[i].size)
	}
	clear(batch) // the array lives until the last batch of it is written
	w.mu.Lock()
	w.held -= len(batch)
	w.bytes -= bytes
	w.mu.Unlock()
}

func (w *Writer) run() {
	defer close(w.done)
	ticker := time.NewTicker(w.cfg.Flush)
	defer ticker.Stop()
	for {
		select {
		case <-w.wake:
			w.flushAll()
		case <-ticker.C:
			w.flushAll()
		case <-w.stop:
			return
		}
	}
}

// Close is CloseBy with the usual limit.
func (w *Writer) Close() { w.CloseBy(time.Now().Add(w.stopLimit)) }

// CloseBy stops accepting records, writes what is queued and stops the goroutine. When the
// time is over it gives up what is left. Call it before the pool closes. It is safe to call twice.
func (w *Writer) CloseBy(until time.Time) {
	w.mu.Lock()
	already := w.closed
	w.closed = true
	w.mu.Unlock()
	if already {
		<-w.done
		return
	}
	defer w.stopWork()
	defer time.AfterFunc(time.Until(until), w.stopWork).Stop()
	close(w.stop)
	<-w.done
	w.flushAll()
}

func (w *Writer) flushAll() {
	batch := w.take()
	for len(batch) > 0 {
		n := min(len(batch), w.cfg.Batch)
		w.store(batch[:n])
		w.finished(batch[:n])
		batch = batch[n:]
	}
}

// store writes a batch, for as long as it takes while the database is away. Records that
// the database refuses are dropped alone. They, and what is left when the time of a stop is
// used up, are counted as log_write_failed.
func (w *Writer) store(batch []queued) {
	var prepared []queued
	err := w.keep.Do(w.work, func(ctx context.Context) (err error) {
		prepared, err = w.prepare(ctx, batch)
		return err
	})
	if err != nil {
		w.lose(batch, err)
		return
	}
	lost, err := rowbatch.Batch[queued]{
		Site: func(q *queued) int32 { return q.rec.SiteID }, Keeper: w.keep, Write: w.copy, Lost: w.drop,
	}.Store(w.work, prepared)
	if err != nil {
		w.count("log_write_failed", lost)
		slog.Error("log records are lost", "records", lost, "error", dbretry.Describe(err))
	}
}

func (w *Writer) lose(batch []queued, err error) {
	w.drop(batch)
	w.count("log_write_failed", len(batch))
	slog.Error("log records are lost", "records", len(batch), "error", dbretry.Describe(err))
}

func (w *Writer) drop(batch []queued) {
	if w.cfg.Drop == nil {
		return
	}
	for i := range batch {
		w.cfg.Drop(batch[i].rec.SiteID, batch[i].at, dropstats.AppNotStored)
	}
}

func dayKey(t time.Time) string { return t.UTC().Format("20060102") }

func (w *Writer) refreshDays(ctx context.Context) error {
	rows, err := w.pool.Query(ctx, `
		select c.relname from pg_partition_tree(to_regclass('logs')) p
		join pg_class c on c.oid = p.relid where p.isleaf`)
	if err != nil {
		return fmt.Errorf("list log partitions: %w", err)
	}
	defer rows.Close()
	days := map[string]struct{}{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if len(name) > 8 {
			days[name[len(name)-8:]] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.days = days
	w.daysChecked = w.cfg.Now()
	return nil
}

// prepare keeps the records that can be written: their day has a partition and
// their site still exists. Drops are counted when that is known, not in each attempt.
//
// The writes of the batch rely on this answer for as long as they are tried. When a day goes
// meanwhile, the database refuses its rows and rowbatch looks for them. Those of a project that
// is deleted meanwhile are written, and a later pass of its deletion removes them.
func (w *Writer) prepare(ctx context.Context, batch []queued) ([]queued, error) {
	if w.days == nil {
		if err := w.refreshDays(ctx); err != nil {
			return nil, err
		}
	}
	missing := false
	for i := range batch {
		if _, ok := w.days[dayKey(batch[i].rec.TS)]; !ok {
			missing = true
			break
		}
	}
	if missing && w.cfg.Now().Sub(w.daysChecked) >= partitionRefresh {
		if err := w.refreshDays(ctx); err != nil {
			return nil, err
		}
	}
	kept := batch[:0:0]
	var dropped []queued
	for i := range batch {
		if _, ok := w.days[dayKey(batch[i].rec.TS)]; ok {
			kept = append(kept, batch[i])
		} else {
			dropped = append(dropped, batch[i])
		}
	}
	kept, err := w.existingSites(ctx, kept)
	if err == nil {
		w.count("log_out_of_range", len(dropped))
		w.drop(dropped)
	}
	return kept, err
}

// existingSites drops records of deleted sites (the foreign key would fail the
// whole batch) so one gone site cannot block everyone else's records.
func (w *Writer) existingSites(ctx context.Context, batch []queued) ([]queued, error) {
	seen := map[int32]struct{}{}
	ids := make([]int32, 0, 4)
	for i := range batch {
		if _, ok := seen[batch[i].rec.SiteID]; !ok {
			seen[batch[i].rec.SiteID] = struct{}{}
			ids = append(ids, batch[i].rec.SiteID)
		}
	}
	if len(ids) == 0 {
		return batch, nil
	}
	rows, err := w.pool.Query(ctx, `select id from sites where id = any($1) and deleted_at is null`, ids)
	if err != nil {
		return nil, fmt.Errorf("check log sites: %w", err)
	}
	live := map[int32]struct{}{}
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		live[id] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(live) == len(ids) {
		return batch, nil
	}
	kept := batch[:0:0]
	for i := range batch {
		if _, ok := live[batch[i].rec.SiteID]; ok {
			kept = append(kept, batch[i])
		}
	}
	return kept, nil
}

var columns = []string{
	"site_id", "ts", "rid", "observed_at", "severity", "service", "environment", "release",
	"trace_id", "span_id", "user_hash", "body", "truncated", "attributes", "source",
}

func (w *Writer) copy(ctx context.Context, batch []queued) error {
	err := dbretry.Once{Pool: w.pool, Options: lateerase.TxOptions, What: "log records"}.Do(ctx, w.work, func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		if err := lateerase.Lock(ctx, tx); err != nil {
			return nil, err
		}
		batch, err := withoutErased(ctx, tx, batch)
		if err != nil || len(batch) == 0 {
			return nil, err
		}
		one := &batch[0]
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"logs"}, columns, pgx.CopyFromSlice(len(batch), func(i int) ([]any, error) {
			return row(&batch[i]), nil
		}))
		return &dbretry.Sample{SQL: `select exists(select 1 from logs where site_id=$1 and ts=$2 and rid=$3)`, Args: []any{one.rec.SiteID, one.rec.TS, one.rid}}, err
	})
	if err != nil {
		w.days = nil // a partition may have been dropped by retention
	}
	return err
}

// withoutErased leaves out the records of erased users that were in the queue for so long
// that the erasure can have ended.
func withoutErased(ctx context.Context, tx pgx.Tx, batch []queued) ([]queued, error) {
	var index []int
	var rows []lateerase.Row
	for i := range batch {
		if q := &batch[i]; len(q.rec.UserHash) > 0 && lateerase.Late(q.at) {
			index = append(index, i)
			rows = append(rows, lateerase.Row{Site: q.rec.SiteID, Received: q.at, User: q.rec.UserHash})
		}
	}
	erased, err := lateerase.Find(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	left := map[int]bool{}
	for n, by := range erased {
		if by.User {
			left[index[n]] = true
		}
	}
	if len(left) == 0 {
		return batch, nil
	}
	kept := make([]queued, 0, len(batch)-len(left))
	for i := range batch {
		if !left[i] {
			kept = append(kept, batch[i])
		}
	}
	return kept, nil
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func row(q *queued) []any {
	r := &q.rec
	body := r.Body
	if strings.IndexByte(body, 0) >= 0 { // text columns cannot hold NUL
		body = strings.ReplaceAll(body, "\x00", "")
	}
	return []any{
		r.SiteID, r.TS, q.rid, r.Observed, r.Severity, r.Service, r.Environment, r.Release,
		nullBytes(r.TraceID), nullBytes(r.SpanID), nullBytes(r.UserHash), body, r.Truncated,
		encodeAttributes(r.Attributes), r.Source,
	}
}
