// Package writer persists accepted analytics events and changed sessions in
// bounded batches. Its queue accounts for all uncommitted events, including a
// batch currently being retried, so database outages apply prompt backpressure.
package writer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dict"
	"supermetry/internal/health"
	"supermetry/internal/privacy"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

const (
	defaultQueueSize = 1 << 16
	batchSize        = 5_000
	sessionBatchSize = 20_000
	shutdownTimeout  = 10 * time.Second
	initialBackoff   = 100 * time.Millisecond
	maximumBackoff   = 5 * time.Second
	dayCloseLockID   = 7469002

	// A batch with events of an earlier day waits this long for a running day
	// close, and is tried again after lateRetryPause. Other events pass.
	dayCloseLockWait = 250 * time.Millisecond
	lateRetryPause   = time.Second
)

// Dropped counts events rejected because the writer has no remaining
// capacity. Written counts events committed to PostgreSQL.
var Dropped, Written atomic.Int64
var PoisonDropped, ShutdownAbandoned atomic.Int64

// Clock supplies the writer's view of current time.
type Clock interface {
	Now() time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// Event is the durable representation of an accepted analytics hit. It must
// never contain an IP address or a full user-agent string.
type Event struct {
	session.Hit
	SessionID            int64
	PathSanitizerVersion int16
	PathPolicyID         string
	ProfileExternalID    string
	ProfileTraits        map[string]string
	ProfileID            int64
	Props                map[string]string
	Screen               int16
	ReferrerID           int32
	RevenueMicros        int64
	RevenueCurrency      string
}

// EventReservation owns one bounded writer slot. Call Commit or Cancel exactly
// once. The writer tracks unresolved reservations separately from its state
// lock so enrichment and database calls do not block unrelated state changes.
type EventReservation struct {
	w    *Writer
	once sync.Once
}

// Writer owns the bounded event queue and the database batch loops.
type Writer struct {
	// ch holds pointers: a buffer of 65,536 Events by value is 17.5 MiB that the
	// garbage collector counts as live from the start, and that stays resident
	// once traffic has used every place in the ring.
	ch           chan *Event
	events       sync.Pool // of *Event, so queueing does not allocate per event
	slots        chan struct{}
	heatmapCh    chan HeatmapEvent
	heatmapSlots chan struct{}
	sess         session.Store

	flushEvery        time.Duration
	sessionFlush      time.Duration
	profileTombstones ProfileTombstones

	trackingMu     sync.RWMutex
	trackingMode   privacy.Mode
	trackingSites  sites.Registry
	pathPolicy     privacy.PathPolicy
	pathDictionary *dict.Dict

	poolMu sync.RWMutex
	pool   *pgxpool.Pool

	clockMu sync.RWMutex
	clock   Clock

	stateMu   sync.RWMutex
	accepting bool
	inflight  sync.WaitGroup
	started   atomic.Bool

	// late holds events of an earlier local day while a day close runs. Only the
	// event loop uses it. Its events keep their places in slots.
	late             []Event
	lateAgain        time.Time
	dayCloseLockWait time.Duration
}

// errDayClosing reports that a day close held its lock for longer than the
// writer waits. Nothing of the batch was stored.
var errDayClosing = errors.New("writer: a day is being closed")

// New constructs a writer. Run must be called exactly once to consume queued
// work. A negative queue size uses the production default; zero deliberately
// creates an always-full writer, which is useful for disabling intake.
func New(pool *pgxpool.Pool, sess session.Store, size int, flushEvery, sessionFlush time.Duration) *Writer {
	if size < 0 {
		size = defaultQueueSize
	}
	if flushEvery <= 0 {
		flushEvery = time.Second
	}
	if sessionFlush <= 0 {
		sessionFlush = 10 * time.Second
	}
	return &Writer{
		ch:           make(chan *Event, size),
		slots:        make(chan struct{}, size),
		heatmapCh:    make(chan HeatmapEvent, min(size, 1024)),
		heatmapSlots: make(chan struct{}, min(size, 1024)),
		sess:         sess,
		flushEvery:   flushEvery,
		sessionFlush: sessionFlush,
		pool:         pool,
		clock:        wallClock{},
		accepting:    true,

		dayCloseLockWait: dayCloseLockWait,
	}
}

// RejectEventIfUnavailable rejects known-full or stopped intake without reserving
// capacity. Slots include queued, in-flight and retrying events. A false result
// is only a hint: callers must still use Enqueue as the final capacity check.
// A true result accounts for exactly one dropped event; do not enqueue it again.
func (w *Writer) RejectEventIfUnavailable() bool {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	if !w.accepting || len(w.slots) == cap(w.slots) {
		Dropped.Add(1)
		health.WriterQueueFullDropped.Add(1)
		return true
	}
	return false
}

// ReserveEvent claims capacity before callers mutate state derived from an
// event. A successful reservation guarantees that Commit can enqueue without
// a competing producer taking its slot. Callers must defer Cancel immediately;
// Commit consumes the reservation and makes the deferred Cancel a no-op.
func (w *Writer) ReserveEvent() (*EventReservation, bool) {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	if !w.accepting {
		Dropped.Add(1)
		health.WriterQueueFullDropped.Add(1)
		return nil, false
	}
	select {
	case w.slots <- struct{}{}:
		w.inflight.Add(1)
		return &EventReservation{w: w}, true
	default:
		Dropped.Add(1)
		health.WriterQueueFullDropped.Add(1)
		return nil, false
	}
}

// Enqueue transfers ownership of e to the writer. It never blocks and returns
// false when all capacity is occupied by queued or not-yet-committed events.
func (w *Writer) Enqueue(e Event) bool {
	reservation, ok := w.ReserveEvent()
	if !ok {
		return false
	}
	return reservation.Commit(e)
}

// Commit transfers ownership of e to the writer and consumes the reservation.
// It returns false if this reservation was already committed or cancelled.
func (r *EventReservation) Commit(e Event) bool {
	if r == nil || r.w == nil {
		return false
	}
	committed := false
	r.once.Do(func() {
		w := r.w
		defer w.inflight.Done()
		copyEventMaps(&e)
		sanitizeEvent(&e)
		// ReserveEvent guarantees queue capacity. A blocking send avoids a
		// lossy fallback if that invariant is accidentally weakened later.
		queued, _ := w.events.Get().(*Event)
		if queued == nil {
			queued = new(Event)
		}
		*queued = e
		w.ch <- queued
		committed = true
	})
	return committed
}

func sanitizeText(value string) string {
	if utf8.ValidString(value) && !strings.ContainsRune(value, '\x00') {
		return value
	}
	return strings.ReplaceAll(strings.ToValidUTF8(value, "�"), "\x00", "")
}

func sanitizeEvent(e *Event) {
	e.Country = sanitizeText(e.Country)
	e.RevenueCurrency = sanitizeText(e.RevenueCurrency)
	e.ProfileExternalID = sanitizeText(e.ProfileExternalID)
	for k, v := range e.Props {
		e.Props[sanitizeText(k)] = sanitizeText(v)
		if k != sanitizeText(k) {
			delete(e.Props, k)
		}
	}
	for k, v := range e.ProfileTraits {
		e.ProfileTraits[sanitizeText(k)] = sanitizeText(v)
		if k != sanitizeText(k) {
			delete(e.ProfileTraits, k)
		}
	}
}

// Cancel releases an unused reservation. It is safe to defer and becomes a
// no-op after Commit or an earlier Cancel.
func (r *EventReservation) Cancel() {
	if r == nil || r.w == nil {
		return
	}
	r.once.Do(func() {
		<-r.w.slots
		r.w.inflight.Done()
	})
}

func copyEventMaps(e *Event) {
	if e.Props != nil {
		props := make(map[string]string, len(e.Props))
		for key, value := range e.Props {
			props[key] = value
		}
		e.Props = props
	}
	if e.ProfileTraits != nil {
		traits := make(map[string]string, len(e.ProfileTraits))
		for key, value := range e.ProfileTraits {
			traits[key] = value
		}
		e.ProfileTraits = traits
	}
}

// SetPool replaces the destination pool. It exists to exercise outage
// recovery without rebuilding the writer; production wiring sets the pool in
// New and leaves it unchanged.
func (w *Writer) SetPool(pool *pgxpool.Pool) {
	w.poolMu.Lock()
	w.pool = pool
	w.poolMu.Unlock()
}

// SetClock replaces the writer clock. Configure it before Run.
func (w *Writer) SetClock(clock Clock) {
	if clock == nil {
		clock = wallClock{}
	}
	w.clockMu.Lock()
	w.clock = clock
	w.clockMu.Unlock()
}

func (w *Writer) now() time.Time {
	w.clockMu.RLock()
	clock := w.clock
	w.clockMu.RUnlock()
	if clock == nil {
		return time.Now()
	}
	return clock.Now()
}

// Run writes until ctx is cancelled, then rejects new events, drains the
// queue, and gives all remaining event and session writes a fresh deadline.
func (w *Writer) Run(ctx context.Context) error {
	if !w.started.CompareAndSwap(false, true) {
		return errors.New("writer: Run called more than once")
	}

	sessionDone := make(chan error, 1)
	heatmapDone := make(chan error, 1)
	go func() { sessionDone <- w.runSessions(ctx) }()
	go func() { heatmapDone <- w.runHeatmaps(ctx, w.upsertHeatmaps) }()
	eventErr := w.runEvents(ctx, w.copyEvents)
	sessionErr := <-sessionDone
	heatmapErr := <-heatmapDone
	return errors.Join(eventErr, sessionErr, heatmapErr)
}

// take moves a queued event into the batch and recycles its storage.
func (w *Writer) take(batch []Event, queued *Event) []Event {
	batch = append(batch, *queued)
	*queued = Event{}
	w.events.Put(queued)
	return batch
}

func (w *Writer) runEvents(ctx context.Context, write func(context.Context, []Event) error) error {
	timer := time.NewTimer(w.flushEvery)
	defer timer.Stop()
	var batch []Event // grows with traffic, up to batchSize

	for {
		select {
		case event := <-w.ch:
			batch = w.take(batch, event)
			if len(batch) == batchSize {
				var err error
				if batch, err = w.storeEvents(ctx, batch, write); err != nil {
					return w.shutdownEvents(batch, write)
				}
				timer.Reset(w.flushEvery)
			}
		case <-timer.C:
			if len(batch) == 0 {
				batch = nil // a quiet interval: give a burst's buffer back
			}
			if len(batch)+len(w.late) != 0 {
				var err error
				if batch, err = w.storeEvents(ctx, batch, write); err != nil {
					return w.shutdownEvents(batch, write)
				}
			}
			timer.Reset(w.flushEvery)
		case <-ctx.Done():
			return w.shutdownEvents(batch, write)
		}
	}
}

// storeEvents writes a batch, and the events of an earlier day after all
// others: they need the lock of the day close, which can be taken for a while. It
// returns the part of the batch that is not stored when it fails.
func (w *Writer) storeEvents(ctx context.Context, batch []Event, write func(context.Context, []Event) error) ([]Event, error) {
	attemptCtx := context.WithoutCancel(ctx)
	batch, err := w.storeCurrent(ctx, attemptCtx, batch, write)
	if err != nil {
		return batch, err
	}
	if len(w.late) == 0 {
		return batch, nil
	}
	if !time.Now().Before(w.lateAgain) {
		err = w.storeLate(ctx, attemptCtx, write)
		if !errors.Is(err, errDayClosing) {
			return batch, err
		}
		w.lateAgain = time.Now().Add(lateRetryPause)
	}
	// Late events may use a quarter of the queue, and more as long as an eighth
	// of it stays free for new events.
	if excess := min(len(w.slots)-(cap(w.slots)-cap(w.slots)/8), len(w.late)-(cap(w.slots)+3)/4); excess > 0 {
		limit := len(w.late) - excess
		dropped := w.late[limit:]
		Dropped.Add(int64(len(dropped)))
		health.WriterQueueFullDropped.Add(uint64(len(dropped)))
		slog.Warn("too many events of earlier days are waiting for a day close, dropped the newest", "count", len(dropped))
		w.freeSlots(dropped)
		w.late = w.late[:limit]
	}
	return batch, nil
}

// storeCurrent sets the events of an earlier day aside and writes the others.
func (w *Writer) storeCurrent(waitCtx, attemptCtx context.Context, batch []Event, write func(context.Context, []Event) error) ([]Event, error) {
	for {
		now := w.now()
		current := batch[:0]
		for i := range batch {
			if w.isLate(&batch[i], now) {
				w.late = append(w.late, batch[i])
			} else {
				current = append(current, batch[i])
			}
		}
		clear(batch[len(current):])
		w.keepNewerTraits(current)
		if len(current) == 0 {
			return current, nil
		}
		left, err := w.retryEvents(waitCtx, attemptCtx, current, write)
		w.release(current[:len(current)-len(left)])
		if err == nil {
			return current[:0], nil
		}
		batch = left
		if !errors.Is(err, errDayClosing) {
			return batch, err
		}
		// A day ended since: some of these are late now.
	}
}

// keepNewerTraits removes the traits of late events that a newer event in the
// batch sets too. The late ones are written afterwards and would replace them.
func (w *Writer) keepNewerTraits(batch []Event) {
	if len(w.late) == 0 {
		return
	}
	type trait struct {
		profileKey
		name string
	}
	newest := map[trait]time.Time{}
	for i := range batch {
		event := &batch[i]
		if event.ProfileExternalID == "" {
			continue
		}
		for name := range event.ProfileTraits {
			key := trait{profileKey{siteID: event.SiteID, externalID: event.ProfileExternalID}, name}
			if event.TS.After(newest[key]) {
				newest[key] = event.TS
			}
		}
	}
	if len(newest) == 0 {
		return
	}
	for i := range w.late {
		late := &w.late[i]
		for name := range late.ProfileTraits {
			if newest[trait{profileKey{siteID: late.SiteID, externalID: late.ProfileExternalID}, name}].After(late.TS) {
				delete(late.ProfileTraits, name)
			}
		}
	}
}

// storeLate writes the events that were set aside.
func (w *Writer) storeLate(waitCtx, attemptCtx context.Context, write func(context.Context, []Event) error) error {
	for len(w.late) != 0 {
		part := w.late[:min(len(w.late), batchSize)]
		left, err := w.retryEvents(waitCtx, attemptCtx, part, write)
		stored := len(part) - len(left)
		w.release(part[:stored])
		w.late = w.late[stored:]
		if err != nil {
			return err
		}
	}
	w.late = nil
	return nil
}

func (w *Writer) shutdownEvents(batch []Event, write func(context.Context, []Event) error) error {
	w.stopAccepting()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	abandon := func(err error) error {
		abandoned := int64(len(batch) + len(w.late) + len(w.ch))
		ShutdownAbandoned.Add(abandoned)
		health.WriterShutdownAbandoned.Add(uint64(abandoned))
		slog.Error("writer abandoned queued rows during shutdown", "count", abandoned, "error", err)
		return fmt.Errorf("flush events at shutdown: %w", err)
	}

	for {
		var err error
		if batch, err = w.storeCurrent(shutdownCtx, shutdownCtx, batch, write); err != nil {
			return abandon(err)
		}

		for len(batch) < batchSize {
			select {
			case event := <-w.ch:
				batch = w.take(batch, event)
			default:
				if len(batch) == 0 {
					for {
						err := w.storeLate(shutdownCtx, shutdownCtx, write)
						if errors.Is(err, errDayClosing) {
							err = waitBackoff(shutdownCtx, initialBackoff)
							if err == nil {
								continue
							}
						}
						if err != nil {
							return abandon(err)
						}
						return nil
					}
				}
				break
			}
			if len(w.ch) == 0 {
				break
			}
		}
	}
}

func (w *Writer) release(batch []Event) {
	Written.Add(int64(len(batch)))
	w.freeSlots(batch)
}

func (w *Writer) freeSlots(batch []Event) {
	for range batch {
		<-w.slots
	}
	clear(batch)
}

func (w *Writer) stopAccepting() {
	w.stateMu.Lock()
	w.accepting = false
	w.stateMu.Unlock()
	w.inflight.Wait()
}

// retryEvents writes a batch until it is stored. A row that the database refuses
// is found with ever smaller parts and dropped. When it fails, or when the batch
// needs a lock that a day close holds (errDayClosing), it returns the events that
// are not stored yet; the others must not be written again.
func (w *Writer) retryEvents(waitCtx, attemptCtx context.Context, batch []Event, write func(context.Context, []Event) error) ([]Event, error) {
	dropped := 0
	defer func() {
		if dropped > 0 {
			PoisonDropped.Add(int64(dropped))
			health.WriterPoisonDropped.Add(uint64(dropped))
			slog.Warn("dropped permanently invalid event rows", "count", dropped)
		}
	}()
	size, backoff := len(batch), initialBackoff
	for len(batch) != 0 {
		size = min(size, len(batch))
		part := batch[:size]
		w.suppressRestrictedIdentity(part)
		err := write(attemptCtx, part)
		switch {
		case err == nil:
			batch = batch[size:]
			size *= 2
			backoff = initialBackoff
		case errors.Is(err, errDayClosing):
			return batch, err
		case isPermanentWriteError(err) && size == 1:
			dropped++
			batch = batch[1:]
		case isPermanentWriteError(err):
			size /= 2
		case attemptCtx.Err() != nil:
			return batch, err
		default:
			if err := waitBackoff(waitCtx, backoff); err != nil {
				return batch, err
			}
			backoff = min(backoff*2, maximumBackoff)
		}
	}
	return nil, nil
}

func isPermanentWriteError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	code := pgErr.Code
	return len(code) >= 2 && (code[:2] == "22" || code[:2] == "23" || code[:2] == "42")
}

func retryOperation(waitCtx, attemptCtx context.Context, operation func(context.Context) error) error {
	backoff := initialBackoff
	for {
		if err := operation(attemptCtx); err == nil {
			return nil
		} else if isPermanentWriteError(err) || attemptCtx.Err() != nil {
			return err
		}
		if err := waitBackoff(waitCtx, backoff); err != nil {
			return err
		}
		backoff = min(backoff*2, maximumBackoff)
	}
}

func (w *Writer) runSessions(ctx context.Context) error {
	if w.sess == nil {
		<-ctx.Done()
		return nil
	}
	ticker := time.NewTicker(w.sessionFlush)
	defer ticker.Stop()
	var pending []session.Snapshot

	for {
		select {
		case <-ticker.C:
			var err error
			pending, err = w.flushSessions(ctx, pending)
			if err != nil {
				return w.shutdownSessions(pending)
			}
		case <-ctx.Done():
			return w.shutdownSessions(pending)
		}
	}
}

func (w *Writer) shutdownSessions(pending []session.Snapshot) error {
	w.stopAccepting()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if _, err := w.flushSessions(shutdownCtx, pending); err != nil {
		abandoned := int64(len(pending))
		ShutdownAbandoned.Add(abandoned)
		health.WriterShutdownAbandoned.Add(uint64(abandoned))
		slog.Error("writer abandoned session rows during shutdown", "count", abandoned, "error", err)
		return fmt.Errorf("flush sessions at shutdown: %w", err)
	}
	return nil
}

func (w *Writer) flushSessions(ctx context.Context, pending []session.Snapshot) ([]session.Snapshot, error) {
	for {
		if len(pending) == 0 {
			pending = w.sess.Dirty(sessionBatchSize)
			if len(pending) == 0 {
				return nil, nil
			}
		}
		if err := w.retrySessions(ctx, pending); err != nil {
			return pending, err
		}
		clear(pending)
		pending = nil
	}
}

func (w *Writer) retrySessions(ctx context.Context, snapshots []session.Snapshot) error {
	backoff := initialBackoff
	for {
		if err := w.upsertSessions(ctx, snapshots); err == nil {
			return nil
		} else if isPermanentWriteError(err) {
			if len(snapshots) == 1 {
				PoisonDropped.Add(1)
				health.WriterPoisonDropped.Add(1)
				slog.Warn("dropping permanently invalid session snapshot", "count", 1)
				return nil
			}
			mid := len(snapshots) / 2
			if err = w.retrySessions(ctx, snapshots[:mid]); err != nil {
				return err
			}
			return w.retrySessions(ctx, snapshots[mid:])
		}
		if err := waitBackoff(ctx, backoff); err != nil {
			return err
		}
		backoff = min(backoff*2, maximumBackoff)
	}
}

func waitBackoff(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Writer) currentPool() *pgxpool.Pool {
	w.poolMu.RLock()
	defer w.poolMu.RUnlock()
	return w.pool
}

var eventColumns = []string{
	"site_id", "retention_class", "local_day", "ts", "visitor_id", "session_id", "kind",
	"name_id", "path_id", "referrer_id", "source_id", "utm_source_id", "utm_medium_id", "medium_id", "campaign_id",
	"utm_content_id", "utm_term_id", "country", "region_id", "city_id", "browser_id", "os_id",
	"browser_ver_id", "os_ver_id", "language_id", "hostname_id", "device", "screen",
	"engagement_ms", "scroll_pct", "props",
	"revenue_micros", "revenue_currency",
	"profile_id", "path_sanitizer_version", "path_policy_id",
}

func (w *Writer) copyEvents(ctx context.Context, events []Event) error {
	pool := w.currentPool()
	if pool == nil {
		return errors.New("writer: database pool is nil")
	}
	w.suppressRestrictedIdentity(events)
	w.suppressTombstonedProfiles(events)
	lateDays := w.olderLocalDays(events, w.now())
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if len(lateDays) != 0 {
			if err := w.lockDayClose(ctx, tx); err != nil {
				return err
			}
		}
		if err := upsertProfiles(ctx, tx, events); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"events"}, eventColumns, &eventSource{events: events}); err != nil {
			return err
		}
		if err := upsertSiteLastEvents(ctx, tx, events); err != nil {
			return err
		}
		if len(lateDays) != 0 {
			siteIDs := make([]int32, len(lateDays))
			days := make([]time.Time, len(lateDays))
			for i, key := range lateDays {
				siteIDs[i], days[i] = key.site, key.day
			}
			if _, err := tx.Exec(ctx, `
insert into dirty_day(site_id, day, reason)
select distinct late.site_id, late.day, 'late_event'
from unnest($1::integer[], $2::date[]) as late(site_id, day)
where exists (
  select 1 from day_close closed
  where closed.site_id=late.site_id and closed.day=late.day and closed.status='done'
)
on conflict (site_id, day) do nothing`, siteIDs, days); err != nil {
				return fmt.Errorf("mark closed days dirty: %w", err)
			}
		}
		return nil
	})
}

// lockDayClose keeps a day close from starting before tx ends.
func (w *Writer) lockDayClose(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, strconv.FormatInt(w.dayCloseLockWait.Milliseconds(), 10)); err != nil {
		return fmt.Errorf("limit the wait for a day close: %w", err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared($1)`, dayCloseLockID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" { // lock_not_available
			return errDayClosing
		}
		return fmt.Errorf("lock day close for late events: %w", err)
	}
	if _, err := tx.Exec(ctx, `set local lock_timeout to default`); err != nil {
		return fmt.Errorf("reset the lock wait: %w", err)
	}
	return nil
}

func upsertSiteLastEvents(ctx context.Context, tx pgx.Tx, events []Event) error {
	latest := make(map[int32]time.Time)
	for i := range events {
		event := &events[i]
		if previous, ok := latest[event.SiteID]; !ok || event.TS.After(previous) {
			latest[event.SiteID] = event.TS
		}
	}
	if len(latest) == 0 {
		return nil
	}
	siteIDs := make([]int64, 0, len(latest))
	timestamps := make([]time.Time, 0, len(latest))
	for siteID, at := range latest {
		siteIDs = append(siteIDs, int64(siteID))
		timestamps = append(timestamps, at)
	}
	_, err := tx.Exec(ctx, `
insert into site_last_event(site_id,last_event_at)
select accepted.site_id,accepted.last_event_at
from unnest($1::bigint[],$2::timestamptz[]) as accepted(site_id,last_event_at)
join sites on sites.id=accepted.site_id
on conflict (site_id) do update set
last_event_at=greatest(site_last_event.last_event_at,excluded.last_event_at)`, siteIDs, timestamps)
	if err != nil {
		return fmt.Errorf("upsert site last events: %w", err)
	}
	return nil
}

func (w *Writer) olderLocalDays(events []Event, now time.Time) []siteDay {
	unique := make(map[siteDay]struct{})
	for i := range events {
		if w.isLate(&events[i], now) {
			unique[siteDay{site: events[i].SiteID, day: events[i].LocalDay}] = struct{}{}
		}
	}
	result := make([]siteDay, 0, len(unique))
	for key := range unique {
		result = append(result, key)
	}
	return result
}

// isLate reports whether the event is of a day that can already be closed.
func (w *Writer) isLate(event *Event, now time.Time) bool {
	if event.LocalDay.IsZero() {
		return false
	}
	w.trackingMu.RLock()
	registry := w.trackingSites
	w.trackingMu.RUnlock()
	if registry == nil {
		return true
	}
	site, ok := registry.Site(event.SiteID)
	if !ok || site.TZ == nil {
		// The event's LocalDay was derived while the site was known. If the
		// registry entry is unavailable at flush time, conservatively check
		// that day under the close lock instead of assuming UTC.
		return true
	}
	localNow := now.In(site.TZ)
	currentDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
	return event.LocalDay.Before(currentDay)
}

type profileKey struct {
	siteID     int32
	externalID string
}

type profileRow struct {
	profileKey
	traits              map[string]string
	firstSeen, lastSeen time.Time
}

func upsertProfiles(ctx context.Context, tx pgx.Tx, events []Event) error {
	profiles := make(map[profileKey]*profileRow)
	for i := range events {
		event := &events[i]
		if event.ProfileExternalID == "" {
			continue
		}
		key := profileKey{siteID: event.SiteID, externalID: event.ProfileExternalID}
		row := profiles[key]
		if row == nil {
			row = &profileRow{
				profileKey: key,
				traits:     make(map[string]string, len(event.ProfileTraits)),
				firstSeen:  event.TS,
				lastSeen:   event.TS,
			}
			profiles[key] = row
		}
		if event.TS.Before(row.firstSeen) {
			row.firstSeen = event.TS
		}
		if event.TS.After(row.lastSeen) {
			row.lastSeen = event.TS
		}
		mergeTraits(row, event.ProfileTraits)
	}
	if len(profiles) == 0 {
		return nil
	}

	rowsToWrite := make([]profileRow, 0, len(profiles))
	for _, row := range profiles {
		rowsToWrite = append(rowsToWrite, *row)
	}
	if _, err := tx.Exec(ctx, `
	create temporary table profiles_stage (
			site_id integer not null,
			external_id text not null,
			external_hash bytea not null,
			traits jsonb not null,
			first_seen_at timestamptz not null,
			last_seen_at timestamptz not null
		) on commit drop`); err != nil {
		return err
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"profiles_stage"}, profileColumns, &profileSource{profiles: rowsToWrite}); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		insert into profiles(site_id, external_id, traits, first_seen_at, last_seen_at)
		select staged.site_id, staged.external_id, staged.traits, staged.first_seen_at, staged.last_seen_at
		from profiles_stage staged
		where not exists (
			select 1 from profile_tombstones tombstone
			where tombstone.site_id=staged.site_id
				and tombstone.external_hash=staged.external_hash
		)
		on conflict (site_id, external_id) do update set
			traits = case
				when (select count(*) from jsonb_object_keys(profiles.traits || excluded.traits)) <= 20
				then profiles.traits || excluded.traits
				else excluded.traits
			end,
			first_seen_at = least(profiles.first_seen_at, excluded.first_seen_at),
			last_seen_at = greatest(profiles.last_seen_at, excluded.last_seen_at)
		returning id, site_id, external_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	ids := make(map[profileKey]int64, len(profiles))
	for rows.Next() {
		var key profileKey
		var id int64
		if err := rows.Scan(&id, &key.siteID, &key.externalID); err != nil {
			return err
		}
		ids[key] = id
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range events {
		if events[i].ProfileExternalID != "" {
			key := profileKey{siteID: events[i].SiteID, externalID: events[i].ProfileExternalID}
			id, ok := ids[key]
			if !ok {
				events[i].ProfileExternalID = ""
				events[i].ProfileTraits = nil
				events[i].ProfileID = 0
				continue
			}
			events[i].ProfileID = id
		}
	}
	return nil
}

// MaxProfileTraits caps the stored traits object. Ingest caps one identify
// call at the same size; merges that would exceed it keep the latest call's
// traits so a client cannot grow a profile without bound by rotating keys.
// The upsert SQL repeats the value.
const MaxProfileTraits = 20

func mergeTraits(row *profileRow, traits map[string]string) {
	added := 0
	for key := range traits {
		if _, ok := row.traits[key]; !ok {
			added++
		}
	}
	if len(row.traits)+added > MaxProfileTraits {
		clear(row.traits)
	}
	for key, value := range traits {
		row.traits[key] = value
	}
}

var profileColumns = []string{"site_id", "external_id", "external_hash", "traits", "first_seen_at", "last_seen_at"}

type profileSource struct {
	profiles []profileRow
	index    int
	row      [6]any
}

func (s *profileSource) Next() bool {
	s.index++
	return s.index <= len(s.profiles)
}

func (s *profileSource) Err() error { return nil }

func (s *profileSource) Values() ([]any, error) {
	profile := &s.profiles[s.index-1]
	externalHash := sha256.Sum256([]byte(profile.externalID))
	s.row = [6]any{profile.siteID, profile.externalID, externalHash[:], profile.traits, profile.firstSeen, profile.lastSeen}
	return s.row[:], nil
}

type siteDay struct {
	site int32
	day  time.Time
}

type eventSource struct {
	events []Event
	index  int
	row    [36]any
}

func (s *eventSource) Next() bool {
	s.index++
	return s.index <= len(s.events)
}

func (s *eventSource) Err() error { return nil }

func (s *eventSource) Values() ([]any, error) {
	event := &s.events[s.index-1]
	var props any
	if event.Props != nil {
		props = event.Props
	}
	s.row = [36]any{
		event.SiteID, event.Retention, event.LocalDay, event.TS, event.VisitorID, event.SessionID, event.Kind,
		event.NameID, event.PathID, event.ReferrerID, event.Source, event.UTMSource, event.UTMMedium, event.Medium, event.Campaign,
		event.UTMContent, event.UTMTerm, event.Country, event.Region, event.City, event.Browser, event.OS,
		event.BrowserVer, event.OSVer, event.Language, event.Hostname, event.Device, event.Screen,
		event.EngagementMS, event.ScrollPct, props,
		event.RevenueMicros, nullableString(event.RevenueCurrency),
		nullableInt64(event.ProfileID), event.PathSanitizerVersion, event.PathPolicyID,
	}
	return s.row[:], nil
}

func nullableInt64(value int64) any {
	if value == 0 {
		return nil
	}
	return value
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

var sessionColumns = []string{
	"site_id", "retention_class", "session_id", "visitor_id", "start", "last", "local_day",
	"entry_path", "exit_path", "source_id", "utm_source_id", "utm_medium_id", "medium_id", "campaign_id", "utm_content_id", "utm_term_id", "country", "region_id", "city_id", "browser_id",
	"os_id", "browser_ver_id", "os_ver_id", "language_id", "hostname_id", "screen_bucket",
	"device", "pageviews", "events", "engagement_ms", "bounce",
}

func (w *Writer) upsertSessions(ctx context.Context, snapshots []session.Snapshot) error {
	w.suppressRestrictedSessions(snapshots)
	pool := w.currentPool()
	if pool == nil {
		return errors.New("writer: database pool is nil")
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `create temporary table sessions_stage (like sessions) on commit drop`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"sessions_stage"}, sessionColumns, &sessionSource{snapshots: snapshots}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into sessions (`+strings.Join(sessionColumns, ", ")+`)
			select `+strings.Join(sessionColumns, ", ")+` from sessions_stage
			on conflict (site_id, start, session_id, retention_class) do update set
				last = excluded.last,
				exit_path = excluded.exit_path,
				pageviews = excluded.pageviews,
				events = excluded.events,
				engagement_ms = excluded.engagement_ms,
				bounce = excluded.bounce
			where excluded.last >= sessions.last`)
		return err
	})
}

type sessionSource struct {
	snapshots []session.Snapshot
	index     int
	row       [31]any
}

func (s *sessionSource) Next() bool {
	s.index++
	return s.index <= len(s.snapshots)
}

func (s *sessionSource) Err() error { return nil }

func (s *sessionSource) Values() ([]any, error) {
	snapshot := &s.snapshots[s.index-1]
	s.row = [31]any{
		snapshot.SiteID, snapshot.Retention, snapshot.SessionID, snapshot.VisitorID,
		snapshot.Start, snapshot.Last, snapshot.LocalDay, snapshot.Entry, snapshot.Exit,
		snapshot.Source, snapshot.UTMSource, snapshot.UTMMedium, snapshot.Medium, snapshot.Campaign, snapshot.UTMContent, snapshot.UTMTerm, snapshot.Country, snapshot.Region, snapshot.City,
		snapshot.Browser, snapshot.OS, snapshot.BrowserVer, snapshot.OSVer, snapshot.Language, snapshot.Hostname,
		snapshot.ScreenBucket, snapshot.Device, snapshot.Pageviews,
		snapshot.Events, snapshot.EngagementMS, snapshot.Bounce,
	}
	return s.row[:], nil
}
