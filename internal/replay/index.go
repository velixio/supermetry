package replay

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	// Entries that the database refuses while it stores others are limited in number
	// and in time, so that they never take the places of all.
	maxRefusedReplays = 10_000
	refusedReplayAge  = 24 * time.Hour
	// maxIndexSplits is how many more statements one flush uses to find the entries
	// that the database refuses for their content.
	maxIndexSplits = 200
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

	unplaced int // visits without a partition at the last flush; only Run uses it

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
	missing := outage.Log{Start: "a partition of replay_sessions is missing; the entries of its recordings wait in memory",
		Still: "a partition of replay_sessions is still missing", End: "no recording waits for a partition any more"}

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
			if err != nil {
				trouble.Failed(err, "waiting", len(pending))
			} else {
				trouble.Ended()
				if w.unplaced > 0 {
					missing.Failed(errNoPartition, "waiting", w.unplaced)
				} else {
					missing.Ended()
				}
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
	refused    time.Time // since when it waits although the database stores others
}

// month is that of the partition.
func (r indexRow) month() int {
	at := r.startedAt.UTC()
	return at.Year()*12 + int(at.Month())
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

var errNoPartition = errors.New("no partition for the start of the visit")

// flush stores the rows and takes those that are stored out of pending. An error
// means that the database cannot be used. A row that it refuses does not hold up the
// others: it is left out and counted, or waits if only its partition is missing.
func (w *IndexWriter) flush(ctx context.Context, pending map[indexKey]indexRow) error {
	w.unplaced = 0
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
	// By partition, then by site, and those that were refused before come last.
	slices.SortFunc(keys, func(a, b indexKey) int {
		x, y := pending[a], pending[b]
		return cmp.Or(cmp.Compare(x.month(), y.month()), cmp.Compare(a.siteID, b.siteID),
			x.refused.Compare(y.refused), cmp.Compare(a.sessionID, b.sessionID))
	})
	f := indexFlush{IndexWriter: w, pending: pending, splits: maxIndexSplits}
	for len(keys) > 0 {
		month := pending[keys[0]].month()
		end := slices.IndexFunc(keys, func(key indexKey) bool { return pending[key].month() != month })
		if end < 0 {
			end = len(keys)
		}
		for batch := range slices.Chunk(keys[:end], indexBatchSize) {
			err := f.store(ctx, batch)
			if missingPartition(err) {
				w.unplaced += f.wait(keys[:end])
				break
			}
			if err != nil {
				return err
			}
		}
		keys = keys[end:]
	}
	// The other rows are stored. The small groups first: most of their rows are good.
	slices.SortStableFunc(f.refused, func(a, b []indexKey) int { return cmp.Compare(len(a), len(b)) })
	for _, group := range f.refused {
		f.split(ctx, group)
	}
	f.giveUp(time.Now())
	if f.left > 0 {
		slog.Warn("recordings left out of the index, because the database refuses their entries", "count", f.left)
	}
	return nil
}

// indexFlush is one round of storing the pending rows.
type indexFlush struct {
	*IndexWriter
	pending map[indexKey]indexRow
	refused [][]indexKey // groups of one site with a row that the database refuses
	splits  int          // how many more statements may look for these rows
	left    int          // rows that are left out
}

// refusedRow says that the database answers, but does not take the content of a row.
func refusedRow(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && !missingPartition(err) && (strings.HasPrefix(refused.Code, "22") || strings.HasPrefix(refused.Code, "23"))
}

// missingPartition recognizes the error by the function that raises it: its code is
// also the one of a check constraint.
func missingPartition(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "23514" && refused.Routine == "ExecFindPartition"
}

// store writes the rows of keys in one statement. If the database refuses one of
// them, it writes the rows of each site for itself, and notes the sites with such a row.
func (f *indexFlush) store(ctx context.Context, keys []indexKey) error {
	err := f.write(ctx, keys)
	if !refusedRow(err) {
		return err
	}
	at := siteBorder(keys)
	if at == 0 {
		f.refused = append(f.refused, keys)
		return nil
	}
	if err := f.store(ctx, keys[:at]); err != nil {
		return err
	}
	return f.store(ctx, keys[at:])
}

// siteBorder is where another site begins, near the middle, or 0 if there is only one.
func siteBorder(keys []indexKey) int {
	middle := len(keys) / 2
	for at := middle; at > 0; at-- {
		if keys[at].siteID != keys[at-1].siteID {
			return at
		}
	}
	for at := middle + 1; at < len(keys); at++ {
		if keys[at].siteID != keys[at-1].siteID {
			return at
		}
	}
	return 0
}

// split stores the good rows of a group that the database refused, and leaves the
// others out. What it does not reach waits for the next flush.
func (f *indexFlush) split(ctx context.Context, keys []indexKey) {
	if len(keys) == 1 {
		f.leaveOut(keys[0])
		return
	}
	for half := range slices.Chunk(keys, (len(keys)+1)/2) {
		if f.splits == 0 {
			f.wait(half)
			continue
		}
		f.splits--
		if err := f.write(ctx, half); refusedRow(err) {
			f.split(ctx, half)
		} else if err != nil {
			if !missingPartition(err) {
				f.splits = 0 // if the database is away, the next flush says so
			}
			f.wait(half)
		}
	}
}

func (f *indexFlush) write(ctx context.Context, keys []indexKey) error {
	if err := f.upsert(ctx, f.pending, keys); err != nil {
		return err
	}
	for _, key := range keys {
		delete(f.pending, key)
	}
	return nil
}

func (f *indexFlush) leaveOut(key indexKey) {
	delete(f.pending, key)
	f.left++
	f.onDrop()
}

// wait notes since when the rows wait, and returns how many there are.
func (f *indexFlush) wait(keys []indexKey) int {
	now, waiting := time.Now(), 0
	for _, key := range keys {
		row, ok := f.pending[key]
		if !ok {
			continue
		}
		waiting++
		if row.refused.IsZero() {
			row.refused = now
			f.pending[key] = row
		}
	}
	return waiting
}

// giveUp leaves out the refused rows that have waited too long, and the oldest ones if
// there are too many.
func (f *indexFlush) giveUp(now time.Time) {
	var waiting []indexKey
	for key, row := range f.pending {
		if !row.refused.IsZero() {
			waiting = append(waiting, key)
		}
	}
	slices.SortFunc(waiting, func(a, b indexKey) int {
		return cmp.Or(f.pending[a].refused.Compare(f.pending[b].refused), cmp.Compare(a.sessionID, b.sessionID))
	})
	for i, key := range waiting {
		if len(waiting)-i > maxRefusedReplays || now.Sub(f.pending[key].refused) >= refusedReplayAge {
			f.leaveOut(key)
		}
	}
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
	if len(pending) > 0 {
		slog.Warn("recordings left out of the index at the stop, because the database did not take their entries", "count", len(pending))
		for range pending {
			w.onDrop()
		}
	}
	return nil
}

func (w *IndexWriter) stopAccepting() {
	w.stateMu.Lock()
	w.accepting = false
	w.stateMu.Unlock()
}
