package replay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/outage"
)

const (
	indexBufferSize      = 4096
	indexFlushTimeout    = 10 * time.Second
	indexShutdownTimeout = 10 * time.Second
	// indexBatchSize keeps a statement below PostgreSQL's limit of 65,535 values.
	indexBatchSize = 1000
	// maxWaitingReplays is how many visits with a recording can wait for the
	// database before new chunks are refused. Chunks on their way still count.
	maxWaitingReplays = 50_000
)

type IndexUpdate struct {
	SiteID    int32
	SessionID int64
	Day       time.Time
	At        time.Time
	Bytes     int64
	Page      bool
	Trigger   string
	ProfileID *int64
}

type IndexWriter struct {
	pool       *pgxpool.Pool
	flushEvery time.Duration
	onDrop     func()
	ch         chan *IndexUpdate // pointers keep an empty queue small

	stateMu   sync.RWMutex
	accepting bool
	started   atomic.Bool

	waiting  atomic.Int64 // visits that Run holds
	reserved atomic.Int64 // places in ch for chunks that are being stored
}

func NewIndexWriter(pool *pgxpool.Pool, flushEvery time.Duration, onDrop func()) *IndexWriter {
	if flushEvery <= 0 {
		flushEvery = time.Second
	}
	if onDrop == nil {
		onDrop = func() {}
	}
	return &IndexWriter{
		pool: pool, flushEvery: flushEvery, onDrop: onDrop,
		ch: make(chan *IndexUpdate, indexBufferSize), accepting: true,
	}
}

// Reserve keeps a place for one update. If it returns true, Release must follow
// after Add.
func (w *IndexWriter) Reserve() bool {
	// An update that moves from reserved to ch meanwhile counts twice, but never not at all.
	reserved := w.reserved.Add(1)
	if int(reserved)+len(w.ch) > cap(w.ch) || w.waiting.Load() >= maxWaitingReplays {
		w.reserved.Add(-1)
		return false
	}
	return true
}

func (w *IndexWriter) Release() { w.reserved.Add(-1) }

func (w *IndexWriter) Add(update IndexUpdate) {
	w.stateMu.RLock()
	if !w.accepting {
		w.stateMu.RUnlock()
		w.onDrop()
		return
	}
	select {
	case w.ch <- &update:
		w.stateMu.RUnlock()
	default:
		w.stateMu.RUnlock()
		w.onDrop()
	}
}

func (w *IndexWriter) Run(ctx context.Context) error {
	if !w.started.CompareAndSwap(false, true) {
		return errors.New("replay index writer: Run called more than once")
	}
	defer w.stopAccepting()
	ticker := time.NewTicker(w.flushEvery)
	defer ticker.Stop()
	pending := make(map[indexKey]indexRow)
	started := make(map[indexKey]sessionStart)
	trouble := outage.Log{Start: "recordings cannot be added to the index; the entries wait in memory", Still: "recordings still cannot be added to the index",
		End: "recordings can be added to the index again"}

	for {
		select {
		case update := <-w.ch:
			coalesceIndexUpdate(pending, started, *update)
			w.waiting.Store(int64(len(pending)))
		case <-ticker.C:
			w.drain(pending, started)
			flushCtx, cancel := context.WithTimeout(ctx, indexFlushTimeout)
			err := w.flush(flushCtx, pending)
			cancel()
			if ctx.Err() != nil {
				return w.shutdown(pending, started)
			}
			if err == nil {
				trouble.Ended()
			} else {
				trouble.Failed(err, "waiting", len(pending))
			}
			w.waiting.Store(int64(len(pending)))
		case <-ctx.Done():
			return w.shutdown(pending, started)
		}
	}
}

type indexKey struct {
	siteID    int32
	sessionID int64
}

type sessionStart struct {
	at  time.Time
	day time.Time
}

type indexRow struct {
	key        indexKey
	startedAt  time.Time
	lastSeenAt time.Time
	day        time.Time
	bytes      int64
	pages      int64
	trigger    string
	profileID  *int64
}

func coalesceIndexUpdate(pending map[indexKey]indexRow, started map[indexKey]sessionStart, update IndexUpdate) {
	key := indexKey{siteID: update.SiteID, sessionID: update.SessionID}
	start, ok := started[key]
	if !ok {
		start = sessionStart{at: update.At, day: update.Day}
		started[key] = start
	}
	row, ok := pending[key]
	if !ok {
		row = indexRow{key: key, startedAt: start.at, lastSeenAt: update.At, day: start.day}
	}
	if update.At.After(row.lastSeenAt) {
		row.lastSeenAt = update.At
	}
	row.bytes += update.Bytes
	if update.Page {
		row.pages++
	}
	if update.Trigger != "" {
		row.trigger = update.Trigger
	}
	if update.ProfileID != nil {
		profileID := *update.ProfileID
		row.profileID = &profileID
	}
	pending[key] = row
}

func (w *IndexWriter) drain(pending map[indexKey]indexRow, started map[indexKey]sessionStart) {
	for {
		select {
		case update := <-w.ch:
			coalesceIndexUpdate(pending, started, *update)
			w.waiting.Store(int64(len(pending)))
		default:
			return
		}
	}
}

// flush stores the rows and takes those that are stored out of pending.
func (w *IndexWriter) flush(ctx context.Context, pending map[indexKey]indexRow) error {
	if len(pending) == 0 {
		return nil
	}
	if w.pool == nil {
		return errors.New("replay index writer has no database pool")
	}
	keys := make([]indexKey, 0, len(pending))
	for key := range pending {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].siteID != keys[j].siteID {
			return keys[i].siteID < keys[j].siteID
		}
		return keys[i].sessionID < keys[j].sessionID
	})
	var failed error
	for batch := range slices.Chunk(keys, indexBatchSize) {
		if err := w.store(ctx, pending, batch); err != nil {
			failed = err
			if !refusedRow(err) {
				break
			}
		}
	}
	return failed
}

// refusedRow says that the database answers, but does not take a row, for example
// because its partition is missing.
func refusedRow(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && (strings.HasPrefix(refused.Code, "22") || strings.HasPrefix(refused.Code, "23"))
}

// store writes the rows of keys in one statement, or in ever smaller ones when the
// database refuses one of them, so that this one does not hold up the others.
func (w *IndexWriter) store(ctx context.Context, pending map[indexKey]indexRow, keys []indexKey) error {
	err := w.upsert(ctx, pending, keys)
	if err == nil {
		for _, key := range keys {
			delete(pending, key)
		}
		return nil
	}
	if len(keys) == 1 || !refusedRow(err) {
		return err
	}
	var failed error
	for half := range slices.Chunk(keys, (len(keys)+1)/2) {
		if err := w.store(ctx, pending, half); err != nil {
			failed = err
			if !refusedRow(err) {
				break
			}
		}
	}
	return failed
}

func (w *IndexWriter) upsert(ctx context.Context, pending map[indexKey]indexRow, keys []indexKey) error {
	var query strings.Builder
	query.WriteString(`INSERT INTO replay_sessions
(site_id, session_id, started_at, last_seen_at, day, bytes, pages, trigger, profile_id, blob_key) VALUES `)
	args := make([]any, 0, len(keys)*10)
	for rowIndex, key := range keys {
		if rowIndex != 0 {
			query.WriteByte(',')
		}
		query.WriteByte('(')
		for column := 0; column < 10; column++ {
			if column != 0 {
				query.WriteByte(',')
			}
			fmt.Fprintf(&query, "$%d", rowIndex*10+column+1)
		}
		query.WriteByte(')')
		row := pending[key]
		var trigger any
		if row.trigger != "" {
			trigger = row.trigger
		}
		args = append(args,
			key.siteID, key.sessionID, row.startedAt, row.lastSeenAt, row.day, row.bytes, row.pages,
			trigger, row.profileID, SessionKey(key.siteID, row.day, key.sessionID),
		)
	}
	query.WriteString(` ON CONFLICT (site_id, started_at, session_id) DO UPDATE SET
last_seen_at = GREATEST(replay_sessions.last_seen_at, EXCLUDED.last_seen_at),
bytes = replay_sessions.bytes + EXCLUDED.bytes,
pages = replay_sessions.pages + EXCLUDED.pages,
trigger = COALESCE(EXCLUDED.trigger, replay_sessions.trigger),
profile_id = COALESCE(EXCLUDED.profile_id, replay_sessions.profile_id)`)
	if _, err := w.pool.Exec(ctx, query.String(), args...); err != nil {
		return fmt.Errorf("upsert replay index batch: %w", err)
	}
	return nil
}

func (w *IndexWriter) shutdown(pending map[indexKey]indexRow, started map[indexKey]sessionStart) error {
	w.stopAccepting()
	w.drain(pending, started)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), indexShutdownTimeout)
	defer cancel()
	if err := w.flush(shutdownCtx, pending); err != nil {
		return fmt.Errorf("flush replay index at shutdown: %w", err)
	}
	return nil
}

func (w *IndexWriter) stopAccepting() {
	w.stateMu.Lock()
	w.accepting = false
	w.stateMu.Unlock()
}
