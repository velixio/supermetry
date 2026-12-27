// Package obsquota counts what each app site sends per UTC day (log records
// and metric points), enforces the daily quota from memory and flushes the
// totals to obs_ingest_daily. The request path never reads the database: the
// day's totals are primed once at start.
package obsquota

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
)

// Classes of intake.
const (
	ClassLogs    = "logs"
	ClassMetrics = "metrics"
)

// FlushInterval is how often the deltas go to the table.
const FlushInterval = 60 * time.Second

// historyDays is how long obs_ingest_daily rows are kept.
const historyDays = 90

// closeLimit is how long Close may take when the stop does not name a time.
const closeLimit = 10 * time.Second

type key struct {
	site  int32
	day   string // 2006-01-02, UTC
	class string
}

type delta struct{ accepted, rejected, bytes int64 }

type counts struct {
	accepted int64 // total for the day, including the primed value
	pending  delta // not flushed yet
}

// Tracker is safe for concurrent use.
type Tracker struct {
	pool *pgxpool.Pool
	now  func() time.Time

	mu sync.Mutex
	m  map[key]*counts

	flushEvery time.Duration
	closeLimit time.Duration

	stop     chan struct{}
	done     chan struct{}
	stopWork context.CancelFunc // ends a flush under way
}

// New builds a tracker. pool may be nil (memory only); now may be nil.
func New(pool *pgxpool.Pool, now func() time.Time) *Tracker {
	if now == nil {
		now = time.Now
	}
	return &Tracker{pool: pool, now: now, m: map[key]*counts{}, flushEvery: FlushInterval, closeLimit: closeLimit}
}

func (t *Tracker) day() string { return t.now().UTC().Format(time.DateOnly) }

// entry must be called with t.mu held.
func (t *Tracker) entry(k key) *counts {
	c := t.m[k]
	if c == nil {
		c = &counts{}
		t.m[k] = c
	}
	return c
}

// Prime loads today's accepted totals so a restart does not hand out a fresh
// quota. It reads the table once; the request path never does.
func (t *Tracker) Prime(ctx context.Context) error {
	if t.pool == nil {
		return nil
	}
	day := t.day()
	rows, err := t.pool.Query(ctx, `SELECT site_id, class, accepted FROM obs_ingest_daily WHERE day = $1::date`, day)
	if err != nil {
		return fmt.Errorf("prime obs quota: %w", err)
	}
	defer rows.Close()
	type primed struct {
		k        key
		accepted int64
	}
	var got []primed
	for rows.Next() {
		p := primed{k: key{day: day}}
		if err := rows.Scan(&p.k.site, &p.k.class, &p.accepted); err != nil {
			return fmt.Errorf("prime obs quota: %w", err)
		}
		got = append(got, p)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("prime obs quota: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range got {
		c := t.m[p.k]
		if c == nil {
			c = &counts{}
			t.m[p.k] = c
		}
		// Whatever was counted since start is already in c.accepted and in
		// pending; the stored row does not include it.
		c.accepted += p.accepted
	}
	return nil
}

// Take reserves up to n units for the site and returns how many fit under
// limit; limit 0 means unlimited. Units that did not fit count as rejected.
func (t *Tracker) Take(siteID int32, class string, n int, limit int64) int {
	return t.Reserve(siteID, class, n, limit).Granted
}

type Reservation struct {
	tracker *Tracker
	key     key
	Granted int
}

// Reserve retains the UTC day for any units the writer cannot accept.
func (t *Tracker) Reserve(siteID int32, class string, n int, limit int64) Reservation {
	if n <= 0 {
		return Reservation{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	k := key{siteID, t.day(), class}
	c := t.entry(k)
	granted := n
	if limit > 0 {
		granted = int(min(int64(n), max(limit-c.accepted, 0)))
	}
	c.accepted += int64(granted)
	c.pending.accepted += int64(granted)
	c.pending.rejected += int64(n - granted)
	return Reservation{t, k, granted}
}

// Release returns units to the original day, even if a flush evicted it.
func (r Reservation) Release(n int) { r.release(n, false) }

// Reject also records a permanent drop. A queue refusal the sender retries
// only releases the reservation.
func (r Reservation) Reject(n int) { r.release(n, true) }

func (r Reservation) release(n int, rejected bool) {
	if n <= 0 || r.tracker == nil {
		return
	}
	t := r.tracker
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.entry(r.key)
	c.accepted = max(0, c.accepted-int64(n))
	c.pending.accepted -= int64(n)
	if rejected {
		c.pending.rejected += int64(n)
	}
}

// Reject counts n units refused for a reason other than the quota (invalid,
// too old, dropped by a full queue).
func (t *Tracker) Reject(siteID int32, class string, n int) {
	if n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entry(key{siteID, t.day(), class}).pending.rejected += int64(n)
}

// AddBytes counts received payload bytes (decompressed) for the site.
func (t *Tracker) AddBytes(siteID int32, class string, n int) {
	if n <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entry(key{siteID, t.day(), class}).pending.bytes += int64(n)
}

// Used reports the accepted units counted today.
func (t *Tracker) Used(siteID int32, class string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c := t.m[key{siteID, t.day(), class}]; c != nil {
		return c.accepted
	}
	return 0
}

// Flush writes the unflushed deltas. A failed write keeps them for the next
// run. Days other than today leave memory once flushed.
func (t *Tracker) Flush(ctx context.Context) error {
	if t.pool == nil {
		return nil
	}
	type item struct {
		k key
		d delta
	}
	var batch []item
	today := t.day()
	t.mu.Lock()
	for k, c := range t.m {
		if c.pending != (delta{}) {
			batch = append(batch, item{k, c.pending})
			c.pending = delta{}
		}
		if k.day != today {
			delete(t.m, k)
		}
	}
	t.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	// In one order: two servers that lock the same rows in different orders deadlock.
	slices.SortFunc(batch, func(x, y item) int {
		return cmp.Or(cmp.Compare(x.k.site, y.k.site), cmp.Compare(x.k.day, y.k.day), cmp.Compare(x.k.class, y.k.class))
	})
	b := &pgx.Batch{}
	for _, it := range batch {
		b.Queue(`INSERT INTO obs_ingest_daily (site_id, day, class, accepted, rejected, bytes)
			SELECT $1, $2::date, $3, GREATEST($4::bigint, 0), $5::bigint, $6::bigint
			WHERE EXISTS (SELECT 1 FROM sites WHERE id = $1)
			ON CONFLICT (site_id, day, class) DO UPDATE SET
				accepted = GREATEST(obs_ingest_daily.accepted + $4, 0),
				rejected = obs_ingest_daily.rejected + $5,
				bytes = obs_ingest_daily.bytes + $6`,
			it.k.site, it.k.day, it.k.class, it.d.accepted, it.d.rejected, it.d.bytes)
	}
	failed := dbretry.Add(ctx, t.pool, func(tx pgx.Tx) error { return tx.SendBatch(ctx, b).Close() })
	if failed == nil {
		return nil
	}
	// Put every delta back: the batch is one transaction, so none was stored.
	// Only when the connection breaks during the commit can they count twice.
	t.mu.Lock()
	for _, it := range batch {
		c := t.m[it.k]
		if c == nil {
			c = &counts{}
			t.m[it.k] = c
		}
		c.pending.accepted += it.d.accepted
		c.pending.rejected += it.d.rejected
		c.pending.bytes += it.d.bytes
	}
	t.mu.Unlock()
	return fmt.Errorf("flush obs quota: %w", failed)
}

func (t *Tracker) prune(ctx context.Context) {
	cutoff := t.now().UTC().AddDate(0, 0, -historyDays).Format(time.DateOnly)
	if _, err := t.pool.Exec(ctx, `DELETE FROM obs_ingest_daily WHERE day < $1::date`, cutoff); err != nil {
		slog.Warn("obsquota: prune", "err", err)
	}
}

// Start flushes every FlushInterval until Close. Call it once.
func (t *Tracker) Start() {
	t.stop = make(chan struct{})
	t.done = make(chan struct{})
	work, stopWork := context.WithCancel(context.Background())
	t.stopWork = stopWork
	go func() {
		defer close(t.done)
		tick := time.NewTicker(t.flushEvery)
		defer tick.Stop()
		var lastPrune time.Time
		for {
			select {
			case <-t.stop:
				return
			case <-tick.C:
				ctx, cancel := context.WithTimeout(work, 30*time.Second)
				if err := t.Flush(ctx); err != nil {
					slog.Warn("obsquota: flush", "err", err)
				}
				if t.pool != nil && t.now().Sub(lastPrune) > 24*time.Hour {
					lastPrune = t.now()
					t.prune(ctx)
				}
				cancel()
			}
		}
	}()
}

// Close is CloseBy with the usual limit.
func (t *Tracker) Close() { t.CloseBy(time.Now().Add(t.closeLimit)) }

// CloseBy stops the flush goroutine and writes what is left. Call it before the pool
// closes. Counts it could not write in time are lost.
func (t *Tracker) CloseBy(until time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(), until)
	defer cancel()
	if t.stop != nil {
		close(t.stop)
		// A flush under way gets the time of one attempt, and at most half of all. If that
		// is not enough, it puts its counts back, and the flush below writes them.
		cut := time.AfterFunc(min(dbretry.StopAttempt, time.Until(until)/2), t.stopWork)
		<-t.done
		cut.Stop()
		t.stopWork()
		t.stop = nil
	}
	if err := dbretry.LastWrite(ctx, "counts for the daily quota", t.Flush); err != nil {
		slog.Warn("obsquota: final flush", "err", err)
	}
}
