package obsmetrics

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
)

const (
	defaultQueuePoints = 200_000
	defaultQueueBytes  = 32 << 20
	defaultBatch       = 5000
	defaultFlush       = time.Second
	shutdownTimeout    = 20 * time.Second
	touchEvery         = time.Hour
)

// WriterConfig tunes a Writer. Zero values use the defaults.
type WriterConfig struct {
	QueuePoints      int           // queue capacity in points; 200000
	QueueBytes       int           // queue capacity in estimated bytes; 32 MiB
	Batch            int           // flush size in points; 5000
	Flush            time.Duration // flush interval; 1s
	SeriesCap        int           // series per site; 10000
	Now              func() time.Time
	PartitionRefresh time.Duration // minimum gap between partition-list reads; 5s
	// OnWritten, when set, is called with each batch after its rows are
	// stored (the rollup notes late points here). It runs on the writer
	// goroutine and must not block.
	OnWritten func(batch []Point)
	// Drop, when set, counts an accepted point that is not stored in the statistics of its
	// project.
	Drop func(siteID int32, at time.Time, reason dropstats.Reason)
}

// Writer stores points in metric_points and series in metric_series. Enqueue
// never blocks and never touches the database; one goroutine (Run) drains the
// queue, converts cumulative readings to deltas, registers new series and
// copies the rows. It never creates partitions: a point whose day has no
// partition is dropped and counted as metric_no_partition.
//
// While the database is away, the batch being written is tried again until it is stored.
// Its points and those behind it keep their places in the queue, so memory does not grow.
type Writer struct {
	pool  *pgxpool.Pool
	cfg   WriterConfig
	stats Stats
	reg   *Registry
	delta *DeltaCache

	mu          sync.Mutex
	queue       [][]Point
	queued      int // with the points that Run has taken and not finished, like the bytes
	held        int // those
	queuedBytes int
	closed      bool
	wake        chan struct{}

	stopLimit time.Duration // how long Run may take after ctx has ended

	days        map[string]struct{}
	daysChecked time.Time
}

// LoadRegistry reads metric_series into a registry. Call it once at startup.
func LoadRegistry(ctx context.Context, pool *pgxpool.Pool, seriesCap int) (*Registry, error) {
	r := NewRegistry(seriesCap)
	rows, err := pool.Query(ctx, `select id, site_id, attrs_hash, last_seen from metric_series`)
	if err != nil {
		return nil, fmt.Errorf("load metric series: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var site int32
		var hash []byte
		var seen time.Time
		if err := rows.Scan(&id, &site, &hash, &seen); err != nil {
			return nil, err
		}
		r.set(site, hash, id, seen)
	}
	return r, rows.Err()
}

// NewWriter builds a writer around a loaded registry.
func NewWriter(pool *pgxpool.Pool, reg *Registry, cfg WriterConfig, stats Stats) *Writer {
	if cfg.QueuePoints <= 0 {
		cfg.QueuePoints = defaultQueuePoints
	}
	if cfg.QueueBytes <= 0 {
		cfg.QueueBytes = defaultQueueBytes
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
	if cfg.PartitionRefresh <= 0 {
		cfg.PartitionRefresh = 5 * time.Second
	}
	if reg == nil {
		reg = NewRegistry(cfg.SeriesCap)
	}
	return &Writer{pool: pool, cfg: cfg, stats: stats, reg: reg, delta: NewDeltaCache(cfg.Now), wake: make(chan struct{}, 1), stopLimit: shutdownTimeout}
}

// Registry returns the writer's series registry.
func (w *Writer) Registry() *Registry { return w.reg }

func (w *Writer) count(name string, n int) {
	if w.stats != nil && n > 0 {
		w.stats.Add(name, n)
	}
}

// Enqueue admits the batch's series against the per-site cap (points of a
// series over the cap are dropped and counted metric_series_limit; the number
// dropped is returned) and queues the rest, all or nothing: when the queue is
// full or closed nothing is queued, metric_queue_full is counted and ok is
// false. The writer takes ownership of batch.
func (w *Writer) Enqueue(batch []Point) (dropped int, ok bool) {
	_, dropped, ok = w.EnqueueLimited(batch, len(batch))
	return dropped, ok
}

// EnqueueLimited queues up to limit points that pass the series cap. It
// counts series drops even after the last available slot.
func (w *Writer) EnqueueLimited(batch []Point, limit int) (accepted, dropped int, ok bool) {
	limit = min(limit, len(batch))
	if limit <= 0 {
		return 0, 0, true
	}
	w.mu.Lock()
	full := w.closed || w.queued+limit > w.cfg.QueuePoints || w.queuedBytes >= w.cfg.QueueBytes
	w.mu.Unlock()
	if full {
		w.count("metric_queue_full", limit)
		return 0, 0, false
	}
	kept := batch[:0]
	size := 0
	for i := range batch {
		if !w.reg.admit(batch[i].SiteID, batch[i].Hash, len(kept) < limit) {
			dropped++
			continue
		}
		if len(kept) == limit {
			continue
		}
		size += batch[i].size()
		kept = append(kept, batch[i])
	}
	clear(batch[len(kept):]) // the queue keeps the array
	w.count("metric_series_limit", dropped)
	if len(kept) == 0 {
		return 0, dropped, true
	}
	w.mu.Lock()
	if w.closed || w.queued+len(kept) > w.cfg.QueuePoints || w.queuedBytes+size > w.cfg.QueueBytes {
		w.mu.Unlock()
		w.count("metric_queue_full", len(kept))
		return 0, 0, false
	}
	w.queue = append(w.queue, kept)
	w.queued += len(kept)
	w.queuedBytes += size
	wake := w.queued-w.held >= w.cfg.Batch
	w.mu.Unlock()
	if wake {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return len(kept), dropped, true
}

func (w *Writer) take() []Point {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Point
	if len(w.queue) == 1 {
		out = w.queue[0]
	} else {
		out = make([]Point, 0, w.queued-w.held)
		for _, b := range w.queue {
			out = append(out, b...)
		}
	}
	w.queue = nil
	w.held = len(out)
	return out
}

// finished gives the places of points back that are stored or lost.
func (w *Writer) finished(batch []Point) {
	size := 0
	for i := range batch {
		size += batch[i].size()
	}
	clear(batch) // the array lives until the last batch of it is written
	w.mu.Lock()
	w.queued -= len(batch)
	w.held -= len(batch)
	w.queuedBytes -= size
	w.mu.Unlock()
}

func newKeeper(stopping <-chan struct{}) *dbretry.Keeper {
	return &dbretry.Keeper{Stopping: stopping, Growing: true, Log: outage.Log{
		Start: "metric points cannot be stored; they wait and are tried again", Still: "metric points still cannot be stored",
		End: "metric points can be stored again"}}
}

// Run flushes on size and on an interval until ctx ends, then stops accepting
// points and drains what is left. It gives that up when the stop has no time left, see
// dbretry.StopBy.
func (w *Writer) Run(ctx context.Context) error {
	work, end := dbretry.Outlast(ctx, w.stopLimit)
	defer end()
	defer context.AfterFunc(ctx, w.Close)()
	keep := newKeeper(ctx.Done())
	ticker := time.NewTicker(w.cfg.Flush)
	defer ticker.Stop()
	for {
		select {
		case <-w.wake:
			w.flushAll(work, keep)
		case <-ticker.C:
			w.flushAll(work, keep)
		case <-ctx.Done():
			w.Close()
			w.flushAll(work, keep)
			return nil
		}
	}
}

// Close stops accepting points; Run's shutdown drains the queue.
func (w *Writer) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

// Flush writes everything queued now (tests and shutdown paths).
func (w *Writer) Flush(ctx context.Context) { w.flushAll(ctx, newKeeper(nil)) }

func (w *Writer) flushAll(work context.Context, keep *dbretry.Keeper) {
	pts := w.take()
	for len(pts) > 0 {
		n := min(len(pts), w.cfg.Batch)
		w.store(work, keep, pts[:n])
		w.finished(pts[:n])
		pts = pts[n:]
	}
}

// convert applies cumulative-to-delta conversion in queue order. Baseline
// readings produce no row.
func (w *Writer) convert(batch []Point) []Point {
	out := batch[:0:0]
	for i := range batch {
		p := batch[i]
		if p.Cumulative {
			key := append([]byte{byte(p.SiteID >> 24), byte(p.SiteID >> 16), byte(p.SiteID >> 8), byte(p.SiteID)}, p.Hash...)
			key = append(key, p.sender...)
			switch {
			case p.Count != nil:
				var sum float64
				if p.Sum != nil {
					sum = *p.Sum
				}
				dc, ds, db, ok := w.delta.Histogram(key, p.Start, p.TS, *p.Count, sum, p.Buckets)
				if !ok {
					continue
				}
				p.Count, p.Buckets = &dc, db
				if p.Sum != nil {
					p.Sum = &ds
				}
				// Min and max describe the cumulative window, not the interval.
				p.Min, p.Max = nil, nil
			case p.Value != nil:
				d, ok := w.delta.Counter(key, p.Start, p.TS, *p.Value)
				if !ok {
					continue
				}
				p.Value = &d
			}
		}
		out = append(out, p)
	}
	return out
}

// store converts once, then writes the points for as long as it takes while the database is
// away. Points that the database refuses are dropped alone. They, and what is left when work
// ends, are counted as metric_write_failed.
func (w *Writer) store(work context.Context, keep *dbretry.Keeper, batch []Point) {
	pts := w.convert(batch)
	if len(pts) == 0 {
		return
	}
	var prepared []Point
	err := keep.Do(work, func(ctx context.Context) (err error) {
		prepared, err = w.prepare(ctx, pts)
		return err
	})
	if err != nil {
		w.drop(pts)
		w.lost(len(pts), err)
		return
	}
	lost, err := rowbatch.Batch[Point]{
		Site: func(p *Point) int32 { return p.SiteID }, Keeper: keep, Lost: w.drop,
		Write: func(ctx context.Context, rows []Point) error { return w.write(ctx, work, rows) },
	}.Store(work, prepared)
	if err != nil {
		w.lost(lost, err)
	}
}

func (w *Writer) lost(n int, err error) {
	w.count("metric_write_failed", n)
	slog.Error("metric points are lost", "points", n, "error", dbretry.Describe(err))
}

func (w *Writer) drop(batch []Point) {
	if w.cfg.Drop == nil {
		return
	}
	now := w.cfg.Now()
	for i := range batch {
		w.cfg.Drop(batch[i].SiteID, now, dropstats.AppNotStored)
	}
}

func dayKey(t time.Time) string { return t.UTC().Format("20060102") }

func (w *Writer) refreshDays(ctx context.Context) error {
	rows, err := w.pool.Query(ctx, `
		select c.relname from pg_partition_tree(to_regclass('metric_points')) p
		join pg_class c on c.oid = p.relid where p.isleaf`)
	if err != nil {
		return fmt.Errorf("list metric partitions: %w", err)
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

// prepare keeps the points whose day has a partition and whose site still
// exists. Drops are counted when that is known, not in each attempt.
//
// The writes of the batch rely on this answer for as long as they are tried. When a day goes
// meanwhile, the database refuses its rows and rowbatch looks for them. Those of a project that
// is deleted meanwhile are written, and a later pass of its deletion removes them.
func (w *Writer) prepare(ctx context.Context, batch []Point) ([]Point, error) {
	if w.days == nil {
		if err := w.refreshDays(ctx); err != nil {
			return nil, err
		}
	}
	missing := false
	for i := range batch {
		if _, ok := w.days[dayKey(batch[i].TS)]; !ok {
			missing = true
			break
		}
	}
	if missing && w.cfg.Now().Sub(w.daysChecked) >= w.cfg.PartitionRefresh {
		if err := w.refreshDays(ctx); err != nil {
			return nil, err
		}
	}
	kept := batch[:0:0]
	var dropped []Point
	for i := range batch {
		if _, ok := w.days[dayKey(batch[i].TS)]; ok {
			kept = append(kept, batch[i])
		} else {
			dropped = append(dropped, batch[i])
		}
	}
	kept, err := w.existingSites(ctx, kept)
	if err == nil {
		w.count("metric_no_partition", len(dropped))
		w.drop(dropped)
	}
	return kept, err
}

func (w *Writer) existingSites(ctx context.Context, batch []Point) ([]Point, error) {
	seen := map[int32]struct{}{}
	ids := make([]int32, 0, 4)
	for i := range batch {
		if _, ok := seen[batch[i].SiteID]; !ok {
			seen[batch[i].SiteID] = struct{}{}
			ids = append(ids, batch[i].SiteID)
		}
	}
	if len(ids) == 0 {
		return batch, nil
	}
	rows, err := w.pool.Query(ctx, `select id from sites where id = any($1) and deleted_at is null`, ids)
	if err != nil {
		return nil, fmt.Errorf("check metric sites: %w", err)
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
		if _, ok := live[batch[i].SiteID]; ok {
			kept = append(kept, batch[i])
		}
	}
	return kept, nil
}

const upsertSeries = `
insert into metric_series (site_id, name, kind, unit, bounds, attrs, attrs_hash, first_seen, last_seen)
values ($1, $2, $3, $4, $5, $6, $7, $8, $8)
on conflict (site_id, attrs_hash) do update set last_seen = excluded.last_seen
returning id`

// resolve registers unknown series and refreshes last_seen of known ones at
// most once an hour each. It runs before the points are copied.
func (w *Writer) resolve(ctx context.Context, batch []Point) error {
	now := w.cfg.Now()
	var unknown []*Point
	seen := map[regKey]struct{}{}
	var touch []int64
	for i := range batch {
		p := &batch[i]
		k, ok := makeKey(p.SiteID, p.Hash)
		if !ok {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		if _, known := w.reg.ID(p.SiteID, p.Hash); known {
			if id := w.reg.dueTouch(p.SiteID, p.Hash, now.Add(-touchEvery), now); id != 0 {
				touch = append(touch, id)
			}
		} else {
			unknown = append(unknown, p)
		}
	}
	if len(unknown) > 0 {
		// In one order: two servers that lock the same rows in different orders deadlock.
		slices.SortFunc(unknown, func(a, b *Point) int {
			return cmp.Or(cmp.Compare(a.SiteID, b.SiteID), bytes.Compare(a.Hash, b.Hash))
		})
		b := &pgx.Batch{}
		for _, p := range unknown {
			attrs, err := json.Marshal(p.SeriesKey.Attrs)
			if err != nil {
				return err
			}
			var bounds any
			if p.SeriesKey.Bounds != nil {
				bounds = p.SeriesKey.Bounds
			}
			b.Queue(upsertSeries, p.SiteID, p.SeriesKey.Name, p.SeriesKey.Kind, p.SeriesKey.Unit, bounds, attrs, p.Hash, now)
		}
		res := w.pool.SendBatch(ctx, b)
		ids := make([]int64, len(unknown))
		for i := range unknown {
			if err := res.QueryRow().Scan(&ids[i]); err != nil {
				_ = res.Close()
				return fmt.Errorf("register metric series: %w", err)
			}
		}
		if err := res.Close(); err != nil {
			return err
		}
		for i, p := range unknown {
			w.reg.set(p.SiteID, p.Hash, ids[i], now)
		}
	}
	if len(touch) > 0 {
		// In the same order as above.
		if _, err := w.pool.Exec(ctx, `with due as materialized (
  select id from metric_series where id = any($2) order by site_id, attrs_hash for no key update
) update metric_series s set last_seen = $1 from due where s.id = due.id`, now, touch); err != nil {
			return fmt.Errorf("touch metric series: %w", err)
		}
	}
	return nil
}

var columns = []string{"site_id", "series_id", "ts", "value", "count", "sum", "min", "max", "bucket_counts"}

// write stores prepared points. work ends later than ctx, see dbretry.Once.
func (w *Writer) write(ctx, work context.Context, batch []Point) error {
	if err := w.resolve(ctx, batch); err != nil {
		return err
	}
	ids := make([]int64, len(batch))
	for i := range batch {
		id, ok := w.reg.ID(batch[i].SiteID, batch[i].Hash)
		if !ok {
			return fmt.Errorf("metric series %x has no id", batch[i].Hash[:4])
		}
		ids[i] = id
	}
	err := dbretry.Once{Pool: w.pool, What: "metric points"}.Do(ctx, work, func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"metric_points"}, columns, pgx.CopyFromSlice(len(batch), func(i int) ([]any, error) {
			p := &batch[i]
			var buckets any
			if p.Buckets != nil {
				buckets = p.Buckets
			}
			return []any{p.SiteID, ids[i], p.TS, p.Value, p.Count, p.Sum, p.Min, p.Max, buckets}, nil
		}))
		return &dbretry.Sample{SQL: `select exists(select 1 from metric_points where series_id=$1 and ts=$2 and value is not distinct from $3::float8 and count is not distinct from $4::bigint)`,
			Args: []any{ids[0], batch[0].TS, batch[0].Value, batch[0].Count}}, err
	})
	if err != nil {
		w.days = nil // a partition may have been dropped by retention
		return err
	}
	if w.cfg.OnWritten != nil {
		w.cfg.OnWritten(batch)
	}
	return nil
}
