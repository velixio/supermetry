package replay

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/outage"
)

const (
	indexBufferSize      = 4096
	indexFlushTimeout    = 10 * time.Second
	indexShutdownTimeout = 10 * time.Second // when the stop does not name one
	// indexBatchSize keeps a statement below PostgreSQL's limit of 65,535 values.
	indexBatchSize = 1000
	// maxWaitingReplays is how many visits with a recording can wait for the
	// database before new chunks are refused. Chunks on their way still count.
	maxWaitingReplays = 50_000
	// Entries that the database refuses while it stores others are limited in number
	// and in time, so that they never take the places of all.
	maxRefusedReplays = 10_000
	refusedReplayAge  = 24 * time.Hour
	// startKept is how long the start of a visit is remembered after its last chunk,
	// far longer than the pause that ends a visit; startsEvery is how often the old
	// ones are looked for.
	startKept   = 24 * time.Hour
	startsEvery = time.Hour
	// maxIndexSplits is how many more statements one flush uses to find the entries
	// that the database refuses for their content. The last search can take a few more.
	maxIndexSplits = 200
	// leftOutLogEvery is the least time between two log lines about left-out entries.
	leftOutLogEvery = time.Minute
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

	// Only Run uses these.
	unplaced      int       // visits without a partition at the last flush
	leftOut       int       // entries left out since the last log line about them
	leftOutLogged time.Time // when that line was written
	lastSplit     int32     // the site whose group was split last
	starts        map[indexKey]sessionStart
	zone          *time.Location // that of the database
	zoneName      string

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
	defer w.logLeftOut()
	ticker := time.NewTicker(w.flushEvery)
	defer ticker.Stop()
	pending := make(map[indexKey]indexRow)
	started := make(map[indexKey]sessionStart)
	w.starts = started
	startsChecked := time.Now()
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
				return w.shutdown(ctx, pending, started)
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
			if time.Since(w.leftOutLogged) >= leftOutLogEvery {
				w.logLeftOut()
			}
			if now := time.Now(); now.Sub(startsChecked) >= startsEvery {
				forgetStarts(pending, started, now)
				startsChecked = now
			}
		case <-ctx.Done():
			return w.shutdown(ctx, pending, started)
		}
	}
}

func (w *IndexWriter) logLeftOut() {
	if w.leftOut > 0 {
		slog.Warn("recordings left out of the index, because the database did not take their entries", "count", w.leftOut)
		w.leftOut, w.leftOutLogged = 0, time.Now()
	}
}

type indexKey struct {
	siteID    int32
	sessionID int64
}

type sessionStart struct {
	at   time.Time
	day  time.Time
	used time.Time // by the clock of the server, when its last chunk came
	// looked: at is that of the entry in the database, if there was one already.
	looked bool
}

// forgetStarts removes the starts of visits that sent nothing for startKept. Such a visit
// is over: a chunk only joins a running one, which ends after session.IdleTimeout.
func forgetStarts(pending map[indexKey]indexRow, started map[indexKey]sessionStart, now time.Time) {
	for key, start := range started {
		if _, waits := pending[key]; !waits && now.Sub(start.used) >= startKept {
			delete(started, key)
		}
	}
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
	looked     bool      // see sessionStart
	refused    time.Time // since when it waits although the database stores others
}

// month is that of the partition. The partitions begin at midnight in the time zone of
// the database.
func (r indexRow) month(zone *time.Location) int {
	at := r.startedAt.In(zone)
	return at.Year()*12 + int(at.Month())
}

func coalesceIndexUpdate(pending map[indexKey]indexRow, started map[indexKey]sessionStart, update IndexUpdate) {
	key := indexKey{siteID: update.SiteID, sessionID: update.SessionID}
	start, ok := started[key]
	if !ok {
		start = sessionStart{at: update.At, day: update.Day}
	}
	start.used = time.Now()
	started[key] = start
	row, ok := pending[key]
	if !ok {
		row = indexRow{key: key, startedAt: start.at, lastSeenAt: update.At, day: start.day, looked: start.looked}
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
	if err := w.readZone(ctx); err != nil {
		return err
	}
	if err := w.findStarts(ctx, pending); err != nil {
		return err
	}
	keys := make([]indexKey, 0, len(pending))
	for key := range pending {
		keys = append(keys, key)
	}
	// By partition, then by site, and those that were refused before come last.
	slices.SortFunc(keys, func(a, b indexKey) int {
		x, y := pending[a], pending[b]
		return cmp.Or(cmp.Compare(x.month(w.zone), y.month(w.zone)), cmp.Compare(a.siteID, b.siteID),
			x.refused.Compare(y.refused), cmp.Compare(a.sessionID, b.sessionID))
	})
	f := indexFlush{IndexWriter: w, pending: pending, splits: maxIndexSplits}
	for len(keys) > 0 {
		month := pending[keys[0]].month(w.zone)
		end := slices.IndexFunc(keys, func(key indexKey) bool { return pending[key].month(w.zone) != month })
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
	f.split(ctx) // the other rows are stored
	f.giveUp(time.Now())
	return nil
}

// Recorded says whether the visit has an entry for its recording of that day.
func (w *IndexWriter) Recorded(ctx context.Context, siteID int32, sessionID int64, day time.Time) (bool, error) {
	if w.pool == nil {
		return false, errors.New("replay index writer has no database pool")
	}
	var found bool
	err := w.pool.QueryRow(ctx, `select exists(select from replay_sessions
where site_id=$1 and session_id=$2 and blob_key=$3 and started_at>=$4)`,
		siteID, sessionID, SessionKey(siteID, day, sessionID), earliestStart(day)).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look for the entry of a recording: %w", err)
	}
	return found, nil
}

// earliestStart is a time before every start of a recording whose visit began on day, in
// any time zone. With it a query opens only the partitions since then.
func earliestStart(day time.Time) time.Time { return day.Add(-24 * time.Hour) }

// findStarts gives the rows of recordings that this server did not write to yet the start
// of the entry that an earlier one made. The start is in the key, so with another one the
// recording would have a second entry.
func (w *IndexWriter) findStarts(ctx context.Context, pending map[indexKey]indexRow) error {
	var keys []indexKey
	for key, row := range pending {
		if !row.looked {
			keys = append(keys, key)
		}
	}
	for batch := range slices.Chunk(keys, indexBatchSize) {
		siteIDs, sessionIDs := make([]int32, len(batch)), make([]int64, len(batch))
		files, before := make([]string, len(batch)), make([]time.Time, len(batch))
		var since time.Time
		for i, key := range batch {
			row := pending[key]
			siteIDs[i], sessionIDs[i], files[i], before[i] = key.siteID, key.sessionID, SessionKey(key.siteID, row.day, key.sessionID), row.startedAt
			if at := earliestStart(row.day); i == 0 || at.Before(since) {
				since = at
			}
		}
		rows, err := w.pool.Query(ctx, `
select k.n, r.started_at
from unnest($1::int[],$2::bigint[],$3::text[],$4::timestamptz[]) with ordinality k(site_id,session_id,file,before,n)
cross join lateral (
  select started_at from replay_sessions r
  where r.site_id=k.site_id and r.session_id=k.session_id and r.blob_key=k.file and r.started_at>=$5 and r.started_at<k.before
  order by r.started_at limit 1) r`, siteIDs, sessionIDs, files, before, since)
		if err != nil {
			return fmt.Errorf("look for the entries of recordings: %w", err)
		}
		found := map[indexKey]time.Time{}
		var n int
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&n, &at}, func() error {
			found[batch[n-1]] = at
			return nil
		}); err != nil {
			return fmt.Errorf("look for the entries of recordings: %w", err)
		}
		for _, key := range batch {
			row, start := pending[key], w.starts[key]
			if at, ok := found[key]; ok {
				row.startedAt, start.at = at, at
			}
			row.looked = true
			pending[key] = row
			if _, ok := w.starts[key]; ok {
				start.looked = true
				w.starts[key] = start
			}
		}
	}
	return nil
}

// readZone asks for the time zone of the connections. PostgreSQL tells it to each new
// one, so this needs no query. A zone that Go does not know counts as UTC.
func (w *IndexWriter) readZone(ctx context.Context) error {
	return w.pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		name := conn.Conn().PgConn().ParameterStatus("TimeZone")
		if w.zone != nil && name == w.zoneName {
			return nil
		}
		zone, err := time.LoadLocation(name)
		if err != nil {
			zone = time.UTC
		}
		w.zone, w.zoneName = zone, name
		return nil
	})
}

// indexFlush is one round of storing the pending rows.
type indexFlush struct {
	*IndexWriter
	pending map[indexKey]indexRow
	refused [][]indexKey // groups of one site with a row that the database refuses
	splits  int          // how many more statements may look for these rows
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
// them, it writes the rows of each site for itself, and notes the groups with such a row.
func (f *indexFlush) store(ctx context.Context, keys []indexKey) error {
	err := f.write(ctx, keys)
	if !refusedRow(err) {
		return err
	}
	if len(keys) == 1 {
		f.leaveOut(keys[0])
		return nil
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

// split stores the good rows of the groups that the database refused, and leaves the
// others out. The sites take turns, and the next flush goes on with the site after the
// last one. What split does not reach waits for the next flush, which starts again with
// whole groups: so a turn ends only when some rows are stored or left out.
func (f *indexFlush) split(ctx context.Context) {
	parts := map[int32][][]indexKey{} // what each site still has to try, the next one last
	for _, group := range f.refused {
		site := group[0].siteID
		parts[site] = append(parts[site], halves(group)...)
	}
	sites := slices.Sorted(maps.Keys(parts))
	next, found := slices.BinarySearch(sites, f.lastSplit)
	if found {
		next++
	}
	sites = slices.Concat(sites[next:], sites[:next])
	for len(sites) > 0 && f.splits > 0 {
		site := sites[0]
		sites = sites[1:]
		rest, err := f.turn(ctx, parts[site])
		parts[site] = rest
		if err != nil {
			break // if the database is away, the next flush says so
		}
		f.lastSplit = site
		if len(rest) > 0 {
			sites = append(sites, site)
		}
	}
	for _, rest := range parts {
		for _, part := range rest {
			f.wait(part)
		}
	}
}

// turn tries the parts of one site from the last one on, until rows of it are stored or
// one is left out, and returns the parts that remain. Parts without a partition wait.
func (f *indexFlush) turn(ctx context.Context, parts [][]indexKey) ([][]indexKey, error) {
	for len(parts) > 0 {
		part, rest := parts[len(parts)-1], parts[:len(parts)-1]
		f.splits--
		err := f.write(ctx, part)
		switch {
		case err == nil:
			return rest, nil
		case missingPartition(err):
			f.wait(part)
			parts = rest
		case !refusedRow(err):
			return parts, err
		case len(part) == 1:
			f.leaveOut(part[0])
			return rest, nil
		default:
			parts = append(rest, halves(part)...)
		}
	}
	return nil, nil
}

// halves returns the second half first, because the last part is tried next.
func halves(keys []indexKey) [][]indexKey {
	middle := (len(keys) + 1) / 2
	return [][]indexKey{keys[middle:], keys[:middle]}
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
	f.IndexWriter.leftOut++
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

// giveUp leaves out the refused rows that have waited too long. If there are too many,
// it also leaves out the oldest ones of the sites that have the most.
func (f *indexFlush) giveUp(now time.Time) {
	waiting := map[int32][]indexKey{}
	for key, row := range f.pending {
		if row.refused.IsZero() {
			continue
		}
		if now.Sub(row.refused) >= refusedReplayAge {
			f.leaveOut(key)
			continue
		}
		waiting[key.siteID] = append(waiting[key.siteID], key)
	}
	// Each site keeps up to share rows, and the first ones one more, so that all places are used.
	kept := func(share int) (sum int) {
		for _, keys := range waiting {
			sum += min(len(keys), share)
		}
		return sum
	}
	share := sort.Search(maxRefusedReplays+1, func(share int) bool { return kept(share) > maxRefusedReplays }) - 1
	more := maxRefusedReplays - kept(share)
	for _, site := range slices.Sorted(maps.Keys(waiting)) {
		keys, keep := waiting[site], share
		if len(keys) <= keep {
			continue
		}
		if more > 0 {
			more--
			keep++
		}
		slices.SortFunc(keys, func(a, b indexKey) int {
			return cmp.Or(f.pending[a].refused.Compare(f.pending[b].refused), cmp.Compare(a.sessionID, b.sessionID))
		})
		for _, key := range keys[:len(keys)-keep] {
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
	// The commit is a message of its own. Without that, a statement whose client gave up would
	// still be stored once the database gets to it, and then the next try adds the bytes again.
	if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, query.String(), args...)
		return err
	}); err != nil {
		return fmt.Errorf("upsert replay index batch: %w", err)
	}
	return nil
}

func (w *IndexWriter) shutdown(ctx context.Context, pending map[indexKey]indexRow, started map[indexKey]sessionStart) error {
	w.stopAccepting()
	w.drain(pending, started)
	work, end := dbretry.Outlast(ctx, indexShutdownTimeout)
	defer end()
	// flush takes out of pending what is stored.
	if err := dbretry.LastWrite(work, "entries of recordings", func(ctx context.Context) error { return w.flush(ctx, pending) }); err != nil {
		return fmt.Errorf("flush replay index at shutdown: %w", err)
	}
	if len(pending) > 0 {
		w.leftOut += len(pending)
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
