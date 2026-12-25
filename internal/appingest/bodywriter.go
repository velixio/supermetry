package appingest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appattach"
	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/lateerase"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
)

const (
	defaultBodyQueue       = 4096
	defaultAttachmentBytes = 64 << 20
	defaultBodyBytes       = 64 << 20
)

// BodyWriterConfig tunes a BodyWriter. Zero values use the defaults.
type BodyWriterConfig struct {
	QueueSize  int
	BatchSize  int
	FlushEvery time.Duration
	// AttachmentBytes caps the attachment content held in memory by queued
	// and in-flight bodies. Zero uses 64 MiB.
	AttachmentBytes int64
	// BodyBytes caps the bodies themselves in the same way. Zero uses 64 MiB.
	BodyBytes int64
	// Drop, when set, counts a body that is not stored in the statistics of its project, and
	// an attachment that finds no room. A body that Enqueue refuses is counted by its caller.
	Drop func(siteID int32, at time.Time, reason dropstats.Reason)
}

// BodyWriter stores scrubbed event bodies in app_event_bodies. Enqueue never
// blocks and never touches the database: a full queue drops the body and
// counts it. One goroutine (Run) copies batches, flushing on size, on an
// interval and on shutdown.
//
// While the database is away, the batch being written is tried again until it is stored.
// Its bodies keep their places in the queue, so memory does not grow.
type BodyWriter struct {
	pool       *pgxpool.Pool
	ch         chan *bodyRow
	closed     bool
	closeMu    sync.RWMutex
	batchSize  int
	flushEvery time.Duration
	stopLimit  time.Duration
	drop       func(siteID int32, at time.Time, reason dropstats.Reason)

	places atomic.Int64 // bodies that are queued or being written

	// queuedBytes is the attachment content of rows that are queued or being
	// written; attachmentBytes caps it.
	queuedBytes     atomic.Int64
	attachmentBytes int64
	jsonBytes       atomic.Int64 // the same for the bodies themselves
	bodyBytes       int64

	// copyRows writes a batch; tests replace it.
	copyRows func(ctx context.Context, rows []bodyRow) error
	again    bool // of Run: some of the batch may be stored already

	mu         sync.Mutex
	partitions map[time.Time]struct{}
}

type bodyRow struct {
	siteID  int32
	ts      time.Time
	eventID string
	json    []byte
	files   []appattach.File

	received  time.Time // when the event arrived
	user      []byte    // the event's, as those below
	installID string    // only in memory
}

// fileBytes is the attachment content a row holds in memory.
func (r bodyRow) fileBytes() int64 {
	var n int64
	for _, f := range r.files {
		n += int64(len(f.Data))
	}
	return n
}

// NewBodyWriter builds a writer with its own bounded queue.
func NewBodyWriter(pool *pgxpool.Pool, cfg BodyWriterConfig) *BodyWriter {
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = defaultBodyQueue
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.FlushEvery <= 0 {
		cfg.FlushEvery = defaultFlushEvery
	}
	if cfg.AttachmentBytes <= 0 {
		cfg.AttachmentBytes = defaultAttachmentBytes
	}
	if cfg.BodyBytes <= 0 {
		cfg.BodyBytes = defaultBodyBytes
	}
	w := &BodyWriter{
		attachmentBytes: cfg.AttachmentBytes, bodyBytes: cfg.BodyBytes, drop: cfg.Drop,
		pool: pool, ch: make(chan *bodyRow, cfg.QueueSize), batchSize: cfg.BatchSize,
		flushEvery: cfg.FlushEvery, stopLimit: shutdownTimeout, partitions: map[time.Time]struct{}{},
	}
	w.copyRows = w.copy
	return w
}

// Enqueue queues one scrubbed body with its attachment content. It reports
// false when the queue is full or closed, or the body cannot be serialised;
// full and closed are counted. Attachment bytes held by queued and in-flight
// rows are capped: past the cap the body is still queued, but its attachments
// are dropped (their metadata says stored=false) and counted.
func (w *BodyWriter) Enqueue(b Body) bool {
	if b.EventID == "" {
		return false
	}
	var reserved int64
	for _, f := range b.Files {
		reserved += int64(len(f.Data))
	}
	if reserved > 0 && w.queuedBytes.Add(reserved) > w.attachmentBytes {
		w.queuedBytes.Add(-reserved)
		reserved = 0
		health.AppAttachmentDropped.Add(uint64(len(b.Files)))
		if w.drop != nil {
			for range b.Files {
				w.drop(b.SiteID, time.Now(), dropstats.AppNotStored)
			}
		}
		b.Files = nil
		kept := make([]AttachmentMeta, len(b.Attachments))
		copy(kept, b.Attachments)
		for i := range kept {
			kept[i].Stored = false
		}
		b.Attachments = kept
	}
	if b.ReceivedAt.IsZero() {
		b.ReceivedAt = time.Now()
	}
	raw, err := json.Marshal(b)
	if err != nil {
		w.queuedBytes.Add(-reserved)
		return false
	}
	w.closeMu.RLock()
	defer w.closeMu.RUnlock()
	if w.closed {
		w.queuedBytes.Add(-reserved)
		health.AppBodyQueueFull.Add(1)
		return false
	}
	size := int64(len(raw))
	placed, fits := w.places.Add(1) <= int64(cap(w.ch)), w.jsonBytes.Add(size) <= w.bodyBytes
	if !placed || !fits {
		w.places.Add(-1)
		w.jsonBytes.Add(-size)
		w.queuedBytes.Add(-reserved)
		health.AppBodyQueueFull.Add(1)
		return false
	}
	w.ch <- &bodyRow{siteID: b.SiteID, ts: b.TS, eventID: b.EventID, json: raw, files: b.Files,
		received: b.ReceivedAt, user: b.Row.UserHash, installID: b.InstallID} // there is room: it has a place
	return true
}

func (w *BodyWriter) close() {
	w.closeMu.Lock()
	w.closed = true
	w.closeMu.Unlock()
}

// Run flushes until ctx ends, then drains the queue and flushes the rest. It returns
// within the shutdown limit; bodies it could not store by then are lost and counted.
func (w *BodyWriter) Run(ctx context.Context) error {
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() {
		w.close()
		time.AfterFunc(w.stopLimit, stop)
	})()
	keep := &dbretry.Keeper{Stopping: ctx.Done(), Growing: true, Log: outage.Log{
		Start: "app event details cannot be stored; they wait and are tried again", Still: "app event details still cannot be stored",
		End: "app event details can be stored again"}}
	ticker := time.NewTicker(w.flushEvery)
	defer ticker.Stop()
	var batch []bodyRow // grows with traffic, up to batchSize
	flush := func() {
		if len(batch) > 0 {
			w.store(work, keep, batch)
			clear(batch) // do not keep written bodies and attachments alive
			batch = batch[:0]
		} else {
			batch = nil // a quiet interval: give a burst's buffer back
		}
	}
	for {
		select {
		case r := <-w.ch:
			batch = append(batch, *r)
			if len(batch) >= w.batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-ctx.Done():
			w.close()
			for {
				select {
				case r := <-w.ch:
					batch = append(batch, *r)
					if len(batch) >= w.batchSize {
						flush()
					}
					continue
				default:
				}
				break
			}
			flush()
			return nil
		}
	}
}

// store writes a batch, for as long as it takes while the database is away. What the
// database refuses, or what is left when work ends, is dropped and counted.
func (w *BodyWriter) store(work context.Context, keep *dbretry.Keeper, batch []bodyRow) {
	defer func() {
		var files, bodies int64
		for _, r := range batch {
			files += r.fileBytes()
			bodies += int64(len(r.json))
		}
		w.queuedBytes.Add(-files)
		w.jsonBytes.Add(-bodies)
		w.places.Add(-int64(len(batch)))
	}()
	w.again = false
	lost, err := rowbatch.Batch[bodyRow]{
		Site: func(r *bodyRow) int32 { return r.siteID }, Keeper: keep,
		Write: func(ctx context.Context, rows []bodyRow) error {
			err := w.copyRows(ctx, rows)
			w.again = w.again || err != nil
			return err
		},
		Lost: func(rows []bodyRow) {
			for _, r := range rows {
				if w.drop != nil {
					w.drop(r.siteID, r.received, dropstats.AppNotStored)
				}
			}
		},
	}.Store(work, batch)
	if err != nil {
		health.AppBodyWriteFailed.Add(uint64(lost))
		// The events have a writer of their own, so nothing is known about them here. At a stop
		// without the database it has lost them as well, and says so itself.
		message := "app event details are lost, the database does not take them; this does not affect their events"
		if work.Err() != nil {
			message = "the server stopped before all app event details were stored; their events may be lost too"
		}
		slog.Error(message, "events", lost, "error", dbretry.Describe(err))
	}
}

// withoutStored leaves out the bodies that are stored already. The answer to the commit of
// an earlier attempt can have been lost.
func withoutStored(ctx context.Context, tx pgx.Tx, bodies []bodyRow) ([]bodyRow, error) {
	sites, ids, times := make([]int32, len(bodies)), make([]string, len(bodies)), make([]time.Time, len(bodies))
	for i, b := range bodies {
		sites[i], ids[i], times[i] = b.siteID, b.eventID, b.ts
	}
	rows, err := tx.Query(ctx, `select b.n from unnest($1::int[],$2::text[],$3::timestamptz[]) with ordinality as b(site_id,event_id,ts,n)
where not exists (select 1 from app_event_bodies s where s.site_id=b.site_id and s.event_id=b.event_id and s.ts=b.ts) order by b.n`, sites, ids, times)
	if err != nil {
		return nil, fmt.Errorf("look for stored bodies: %w", err)
	}
	left := make([]bodyRow, 0, len(bodies))
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&n}, func() error {
		left = append(left, bodies[n-1])
		return nil
	}); err != nil {
		return nil, fmt.Errorf("look for stored bodies: %w", err)
	}
	return left, nil
}

// copy writes the rows of sites that still exist; bodies of deleted sites are
// skipped so one gone site cannot fail everyone else's batch.
func (w *BodyWriter) copy(ctx context.Context, batch []bodyRow) error {
	seen := map[int32]struct{}{}
	ids := make([]int32, 0, 4)
	months := map[time.Time]struct{}{}
	for _, r := range batch {
		if _, ok := seen[r.siteID]; !ok {
			seen[r.siteID] = struct{}{}
			ids = append(ids, r.siteID)
		}
		t := r.ts.UTC()
		months[time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)] = struct{}{}
	}
	existing := map[int32]struct{}{}
	rows, err := w.pool.Query(ctx, `select id from sites where id = any($1) and deleted_at is null`, ids)
	if err != nil {
		return fmt.Errorf("check body sites: %w", err)
	}
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		existing[id] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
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
	live := make([]bodyRow, 0, len(batch))
	for _, r := range batch {
		if _, ok := existing[r.siteID]; ok {
			live = append(live, r)
		}
	}
	if len(live) == 0 {
		return nil
	}
	// One transaction, so a retry after a failure cannot duplicate bodies
	// whose attachments failed.
	err = pgx.BeginTxFunc(ctx, w.pool, lateerase.TxOptions, func(tx pgx.Tx) error {
		if err := db.LimitSilence(ctx, tx); err != nil {
			return err
		}
		if err := lateerase.Lock(ctx, tx); err != nil {
			return err
		}
		live, err := withoutErasedBodies(ctx, tx, live)
		if err != nil || len(live) == 0 {
			return err
		}
		if w.again {
			if live, err = withoutStored(ctx, tx, live); err != nil || len(live) == 0 {
				return err
			}
		}
		out := make([][]any, 0, len(live))
		var files [][]any
		for _, r := range live {
			out = append(out, []any{r.siteID, r.ts, r.eventID, r.json, int32(len(r.json)), r.received})
			for _, f := range r.files {
				files = append(files, []any{r.siteID, r.ts, r.eventID, f.Idx, f.Name, f.ContentType, int32(len(f.Data)), f.Data})
			}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"app_event_bodies"},
			[]string{"site_id", "ts", "event_id", "body", "size", "received_at"}, pgx.CopyFromRows(out)); err != nil {
			return err
		}
		if len(files) == 0 {
			return nil
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"app_event_attachments"},
			[]string{"site_id", "ts", "event_id", "idx", "name", "content_type", "size", "data"}, pgx.CopyFromRows(files))
		return err
	})
	if err != nil {
		w.mu.Lock()
		clear(w.partitions) // a partition may have been dropped by retention
		w.mu.Unlock()
	}
	return err
}
