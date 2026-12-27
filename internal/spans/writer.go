package spans

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
	"supermetry/internal/spanrollup"
)

const (
	groupsLimit       = 5 * time.Second
	defaultQueueSpans = 65536
	defaultQueueBytes = 64 << 20
	defaultBatch      = 5000
	defaultFlush      = time.Second
	shutdownTimeout   = 20 * time.Second // when the stop does not name a time
)

// WriterConfig tunes a Writer. Zero values use the defaults.
type WriterConfig struct {
	QueueSpans int           // queue capacity in spans; 65536
	QueueBytes int64         // queue capacity in estimated bytes; 64 MiB
	Batch      int           // flush size in spans; 5000
	Flush      time.Duration // flush interval; 1s
	// Location returns a site's time zone for late-hour reporting; nil or a
	// nil result means UTC.
	Location func(siteID int32) *time.Location
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// PartitionRefresh is the minimum gap between partition-list reads; 5s.
	PartitionRefresh time.Duration
	// Drop, when set, counts an accepted span that is not stored in the statistics of its
	// project.
	Drop func(siteID int32, at time.Time, reason dropstats.Reason)
}

// Writer stores spans in the spans table. Enqueue never blocks and never
// touches the database. One goroutine (Run) copies batches. The writer never
// creates partitions: a span whose day has no partition is dropped and counted
// as span_no_partition; the partitions job creates days ahead of time.
//
// While the database is away, the batch being written is tried again until it is stored.
// Its spans and those behind it keep their places in the queue, so memory does not grow.
type Writer struct {
	pool   *pgxpool.Pool
	cfg    WriterConfig
	stats  Stats
	onLate func(siteID int32, localHours []time.Time)

	mu          sync.Mutex
	queue       [][]Span
	queued      int   // with the spans that Run has taken and not finished
	held        int   // those
	queuedBytes int64 // of all of them
	closed      bool
	wake        chan struct{}

	stopLimit time.Duration // how long Run may take after ctx has ended

	seen        *seenGroups         // span_groups already written
	days        map[string]struct{} // existing partition suffixes (YYYYMMDD)
	daysChecked time.Time
}

// NewWriter builds a writer with its own bounded queue. onLate (may be nil)
// receives, after a successful flush, the site-local wall-clock hours older
// than the previous local hour that the flush wrote spans into.
func NewWriter(pool *pgxpool.Pool, cfg WriterConfig, stats Stats, onLate func(siteID int32, localHours []time.Time)) *Writer {
	if cfg.QueueSpans <= 0 {
		cfg.QueueSpans = defaultQueueSpans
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
	return &Writer{pool: pool, cfg: cfg, stats: stats, onLate: onLate, wake: make(chan struct{}, 1), stopLimit: shutdownTimeout}
}

func (w *Writer) count(name string, n int) {
	if w.stats != nil && n > 0 {
		w.stats.Add(name, n)
	}
}

// Enqueue queues a whole batch or nothing: when it does not fit (or the writer
// is closed) it reports false and counts span_queue_full per span. The writer
// takes ownership of batch. An empty queue takes a batch over the byte limit, because the
// sender would repeat it for ever.
func (w *Writer) Enqueue(batch []Span) bool {
	if len(batch) == 0 {
		return true
	}
	bytes := size(batch)
	w.mu.Lock()
	if w.closed || w.queued+len(batch) > w.cfg.QueueSpans || w.queued > 0 && w.queuedBytes+bytes > w.cfg.QueueBytes {
		w.mu.Unlock()
		w.count("span_queue_full", len(batch))
		return false
	}
	w.queue = append(w.queue, batch)
	w.queued += len(batch)
	w.queuedBytes += bytes
	full := w.queued-w.held >= w.cfg.Batch
	w.mu.Unlock()
	if full {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return true
}

// take removes and returns every queued span. They keep their places until finished.
func (w *Writer) take() []Span {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Span
	if len(w.queue) == 1 {
		out = w.queue[0]
	} else {
		out = make([]Span, 0, w.queued-w.held)
		for _, b := range w.queue {
			out = append(out, b...)
		}
	}
	w.queue = nil
	w.held = len(out)
	return out
}

// finished gives the places of n spans back that are stored or lost.
func (w *Writer) finished(n int, bytes int64) {
	w.mu.Lock()
	w.queued -= n
	w.held -= n
	w.queuedBytes -= bytes
	w.mu.Unlock()
}

// spanOverhead is about what a span takes without its texts.
const spanOverhead = 400

// size estimates the memory of spans.
func size(batch []Span) (bytes int64) {
	for i := range batch {
		s := &batch[i]
		n := spanOverhead + len(s.Name) + len(s.Op) + len(s.Description) + len(s.Status) + len(s.Release) + len(s.Environment) + len(s.Platform)
		for k, v := range s.Attrs {
			n += len(k) + len(v) + 64
		}
		bytes += int64(n)
	}
	return bytes
}

func newKeeper(stopping <-chan struct{}) *dbretry.Keeper {
	return &dbretry.Keeper{Stopping: stopping, Growing: true, Log: outage.Log{
		Start: "spans cannot be stored; they wait and are tried again", Still: "spans still cannot be stored",
		End: "spans can be stored again"}}
}

// Run flushes on size and on an interval until ctx ends, then closes the queue
// to new spans and drains what is left. It gives that up when the stop has no time left, see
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

// Close stops accepting spans; Run's shutdown drains the queue.
func (w *Writer) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

func (w *Writer) flushAll(work context.Context, keep *dbretry.Keeper) {
	spans := w.take()
	for len(spans) > 0 {
		n := min(len(spans), w.cfg.Batch)
		bytes := size(spans[:n]) // before store moves some of them
		w.store(work, keep, spans[:n])
		clear(spans[:n]) // the array lives until the last batch of it is written
		w.finished(n, bytes)
		spans = spans[n:]
	}
}

// store writes a batch, for as long as it takes while the database is away. Spans that the
// database refuses are dropped alone. They, and what is left when work ends, are counted as
// span_write_failed.
func (w *Writer) store(work context.Context, keep *dbretry.Keeper, batch []Span) {
	// A span sent twice inside one flush (a retry racing the recent-key set's
	// eviction, or another front door) is written once.
	batch, dup := DedupeBatch(batch)
	w.count("span_duplicate", dup)
	var prepared []Span
	err := keep.Do(work, func(ctx context.Context) (err error) {
		prepared, err = w.prepare(ctx, batch)
		return err
	})
	if err != nil {
		w.drop(batch)
		w.lost(len(batch), err)
		return
	}
	lost, err := rowbatch.Batch[Span]{
		Site: func(s *Span) int32 { return s.SiteID }, Keeper: keep, Lost: w.drop,
		Write: func(ctx context.Context, rows []Span) error {
			if err := w.copy(ctx, work, rows); err != nil {
				return err
			}
			// The spans are stored; what is left of their attempt can be too little for this.
			groups, cancel := context.WithTimeout(work, groupsLimit)
			defer cancel()
			w.upsertGroups(groups, rows)
			w.reportLate(rows)
			return nil
		},
	}.Store(work, prepared)
	if err != nil {
		w.lost(lost, err)
	}
}

func (w *Writer) lost(n int, err error) {
	w.count("span_write_failed", n)
	slog.Error("spans are lost", "spans", n, "error", dbretry.Describe(err))
}

func (w *Writer) drop(batch []Span) {
	if w.cfg.Drop == nil {
		return
	}
	now := w.cfg.Now()
	for i := range batch {
		w.cfg.Drop(batch[i].SiteID, now, dropstats.AppNotStored)
	}
}

func dayKey(t time.Time) string { return t.UTC().Format("20060102") }

// refreshDays reads the existing daily partitions.
func (w *Writer) refreshDays(ctx context.Context) error {
	rows, err := w.pool.Query(ctx, `
		select c.relname from pg_partition_tree(to_regclass('spans')) p
		join pg_class c on c.oid = p.relid where p.isleaf`)
	if err != nil {
		return fmt.Errorf("list span partitions: %w", err)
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

// withPartition separates spans whose day has a partition from those whose day has none.
// The partition list is re-read on a miss, at most once per PartitionRefresh.
func (w *Writer) withPartition(ctx context.Context, batch []Span) (kept, dropped []Span, err error) {
	if w.days == nil {
		if err := w.refreshDays(ctx); err != nil {
			return nil, nil, err
		}
	}
	missing := false
	for i := range batch {
		if _, ok := w.days[dayKey(batch[i].Start)]; !ok {
			missing = true
			break
		}
	}
	if missing && w.cfg.Now().Sub(w.daysChecked) >= w.cfg.PartitionRefresh {
		if err := w.refreshDays(ctx); err != nil {
			return nil, nil, err
		}
	}
	kept = batch[:0:0]
	for i := range batch {
		if _, ok := w.days[dayKey(batch[i].Start)]; ok {
			kept = append(kept, batch[i])
		} else {
			dropped = append(dropped, batch[i])
		}
	}
	return kept, dropped, nil
}

// prepare keeps the spans that can be written: their day has a partition and
// their site still exists. Drops are counted when that is known, not in each attempt.
//
// The writes of the batch rely on this answer for as long as they are tried. When a day goes
// meanwhile, the database refuses its spans and rowbatch looks for them. Those of a project that
// is deleted meanwhile are written, and a later pass of its deletion removes them.
func (w *Writer) prepare(ctx context.Context, batch []Span) ([]Span, error) {
	kept, dropped, err := w.withPartition(ctx, batch)
	if err != nil {
		return nil, err
	}
	if kept, err = w.existingSites(ctx, kept); err == nil {
		w.count("span_no_partition", len(dropped))
		w.drop(dropped)
	}
	return kept, err
}

// copy writes prepared spans. work ends later than ctx, see dbretry.Once.
func (w *Writer) copy(ctx, work context.Context, batch []Span) error {
	err := dbretry.Once{Pool: w.pool, What: "spans"}.Do(ctx, work, func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"spans"}, columns, pgx.CopyFromSlice(len(batch), func(i int) ([]any, error) {
			return row(&batch[i])
		}))
		if err == nil {
			err = w.markHours(ctx, tx, batch)
		}
		one := &batch[0]
		return &dbretry.Sample{SQL: `select exists(select 1 from spans where site_id=$1 and trace_id=$2 and span_id=$3 and start_ts=$4)`,
			Args: []any{one.SiteID, one.TraceID[:], one.SpanID[:], one.Start}}, err
	})
	if err != nil {
		w.days = nil // a partition may have been dropped by retention
		return err
	}
	return nil
}

// Mark each hour once in the COPY transaction, including open hours: the
// server may be offline past the discovery window when they close. Take
// row locks in the same order on every writer.
func (w *Writer) markHours(ctx context.Context, tx pgx.Tx, batch []Span) error {
	type key struct {
		site int32
		hour time.Time
	}
	seen := map[key]struct{}{}
	var ids []int32
	var hours []time.Time
	for i := range batch {
		s := &batch[i]
		loc := time.UTC
		if w.cfg.Location != nil {
			if l := w.cfg.Location(s.SiteID); l != nil {
				loc = l
			}
		}
		k := key{s.SiteID, spanrollup.Wall(s.Start.In(loc))}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		ids = append(ids, k.site)
		hours = append(hours, k.hour)
	}
	_, err := tx.Exec(ctx, `
insert into span_hour_state (site_id,local_hour,status)
select site_id, local_hour, 'dirty' from unnest($1::int[], $2::timestamp[]) as h(site_id,local_hour)
order by site_id, local_hour
on conflict (site_id,local_hour) do update set status = 'dirty', updated_at = now()
where span_hour_state.status = 'done'`, ids, hours)
	return err
}

// existingSites drops spans of deleted sites so one gone site cannot fail
// everyone else's batch.
func (w *Writer) existingSites(ctx context.Context, batch []Span) ([]Span, error) {
	seen := map[int32]struct{}{}
	ids := make([]int32, 0, 4)
	for i := range batch {
		if _, ok := seen[batch[i].SiteID]; !ok {
			seen[batch[i].SiteID] = struct{}{}
			ids = append(ids, batch[i].SiteID)
		}
	}
	rows, err := w.pool.Query(ctx, `select id from sites where id = any($1) and deleted_at is null`, ids)
	if err != nil {
		return nil, fmt.Errorf("check span sites: %w", err)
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

var columns = []string{
	"site_id", "start_ts", "duration_us", "bucket", "trace_id", "span_id", "parent_span_id", "segment_id",
	"is_segment", "name", "op", "description", "group_hash", "status", "http_status", "release",
	"environment", "platform", "app_start_type", "app_start_ms", "app_start_bucket", "attrs",
}

func row(s *Span) ([]any, error) {
	var parent any
	if s.ParentID != nil {
		parent = s.ParentID[:]
	}
	var httpStatus, startBucket, startMS any
	if s.HTTPStatus != nil {
		httpStatus = *s.HTTPStatus
	}
	if s.AppStartBucket != nil {
		startBucket = *s.AppStartBucket
	}
	if s.AppStartMS != nil {
		startMS = *s.AppStartMS
	}
	var startType, attrs any
	if s.AppStartType != "" {
		startType = s.AppStartType
	}
	if len(s.Attrs) > 0 {
		raw, err := json.Marshal(s.Attrs)
		if err != nil {
			return nil, err
		}
		attrs = raw
	}
	return []any{
		s.SiteID, s.Start, s.DurationUS, Bucket(s.DurationUS), s.TraceID[:], s.SpanID[:], parent, s.SegmentID[:],
		s.IsSegment, s.Name, s.Op, s.Description, GroupHash(s.Op, s.Description), s.Status, httpStatus, s.Release,
		s.Environment, s.Platform, startType, startMS, startBucket, attrs,
	}, nil
}

// reportLate tells onLate which site-local hours, older than the previous
// local hour, received spans. Hours are wall-clock hours in the site's zone,
// so the repeated hour of a DST fall-back is one entry.
func (w *Writer) reportLate(batch []Span) {
	if w.onLate == nil {
		return
	}
	now := w.cfg.Now()
	type key struct {
		site int32
		hour [4]int
	}
	late := map[key]time.Time{}
	for i := range batch {
		loc := time.UTC
		if w.cfg.Location != nil {
			if l := w.cfg.Location(batch[i].SiteID); l != nil {
				loc = l
			}
		}
		prev := localHour(now.In(loc)).Add(-time.Hour)
		h := localHour(batch[i].Start.In(loc))
		// Compare wall clocks, not instants, so a fall-back hour is stable.
		if wallBefore(h, prev) {
			late[key{batch[i].SiteID, [4]int{h.Year(), int(h.Month()), h.Day(), h.Hour()}}] = h
		}
	}
	bySite := map[int32][]time.Time{}
	for k, h := range late {
		bySite[k.site] = append(bySite[k.site], h)
	}
	for site, hours := range bySite {
		sort.Slice(hours, func(i, j int) bool { return hours[i].Before(hours[j]) })
		w.onLate(site, hours)
	}
}

func localHour(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
}

func wallBefore(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	if ay != by {
		return ay < by
	}
	if am != bm {
		return am < bm
	}
	if ad != bd {
		return ad < bd
	}
	return a.Hour() < b.Hour()
}
