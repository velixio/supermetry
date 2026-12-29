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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/dict"
	"supermetry/internal/health"
	"supermetry/internal/privacy"
	"supermetry/internal/rawclass"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

const (
	defaultQueueSize = 1 << 16
	batchSize        = 5_000
	sessionBatchSize = 20_000
	// shutdownTimeout is for all that is left at a stop that does not name a time, see
	// dbretry.StopBy. The write that is under way has stopAttempt before that.
	shutdownTimeout = 10 * time.Second
	stopAttempt     = dbretry.StopAttempt
	// maxWaitingSessions limits the sessions that wait for a partition, those that
	// wait for a day close, and the ended ones that collect while none can be stored.
	maxWaitingSessions = 50_000
	initialBackoff     = 100 * time.Millisecond
	maximumBackoff     = 5 * time.Second
	dayCloseLockID     = 7469002

	// A batch with events of an earlier day waits this long for a running day
	// close, and is tried again after lateRetryPause. Other events pass. Visits are
	// tried again after initialBackoff: day closes can follow each other with almost
	// no gap, and only who waits for the lock at that moment gets it.
	dayCloseLockWait = 250 * time.Millisecond
	lateRetryPause   = time.Second

	// visitsWaitQuietly is how long visits wait for their events without a line in the log.
	visitsWaitQuietly = time.Minute

	// eventDelay is more than the time from a hit until its event is queued.
	eventDelay = 10 * time.Second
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

	received time.Time // when queued, or when the sender created a direct delivery
	erased   []byte    // the hash of its profile, after that was erased
}

// EventReservation owns one bounded writer slot. Call Commit, Store or Cancel exactly
// once. The writer tracks unresolved reservations separately from its state
// lock so enrichment and database calls do not block unrelated state changes.
type EventReservation struct {
	w    *Writer
	once sync.Once
}

// Writer owns the bounded event queue and the database batch loops.
type Writer struct {
	invalidateSite func(int32)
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

	eventRows   *stream[Event]
	sessionRows *stream[session.Snapshot]
	heatmapRows *stream[cellClicks]

	sessionsTaken time.Time // when all changed sessions were taken; only for runSessions

	// late holds events that need the lock of a day close while one runs: those of an
	// earlier local day, and those that a deletion can cover. Only the event loop uses
	// it. Its events keep their places in slots.
	late             []Event
	lateAgain        time.Time
	newest           time.Time // when the last event was queued that the loop has taken
	taken            atomic.Pointer[takenEvents]
	dayCloseLockWait time.Duration

	// These are only for runSessions.
	lateVisits    []session.Snapshot // the same as late for visits
	eventsUntil   time.Time          // at a stop, visits do not wait for events after this
	eventsAwaited time.Time          // since when some visits wait for their events
	awaitedTold   bool               // the log says so

	// Run sets these: its context, and one that ends when a stop has no time left, see
	// dbretry.Once.
	running, work context.Context
}

// takenEvents says what the event loop has done, for the loop of the visits.
type takenEvents struct {
	to      time.Time        // it has taken every event that was queued before
	waiting map[visitID]bool // the visits of those that are not stored yet
	ended   bool             // it stores no more
}

type visitID struct {
	site    int32
	session int64
}

// errDayClosing reports that a day close, or another transaction with late rows,
// held its lock for longer than the writer waits, or that the events of a visit have
// to be stored first. Nothing of the batch was stored.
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
	w := &Writer{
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
	// Events that wait for a partition keep their places in the queue. Half of the
	// places stay free of them.
	w.eventRows = newStream(w, "event rows", size/2, eventPartition)
	w.sessionRows = newStream(w, "session snapshots", maxWaitingSessions, sessionPartition)
	w.sessionRows.key = func(s *session.Snapshot) any {
		return sessionID{s.SiteID, s.Start.UnixNano(), s.SessionID, s.Retention}
	}
	w.sessionRows.merge = func(old *session.Snapshot, next session.Snapshot) {
		if old.Entry == 0 {
			old.Entry = next.Entry
		}
		if next.Last.Before(old.Last) || next.Last.Equal(old.Last) && next.Pageviews < old.Pageviews {
			return
		}
		next.Entry = old.Entry
		*old = next
	}
	w.sessionRows.overflow = w.dropEndedSessions
	w.sessionRows.retry = initialBackoff
	w.heatmapRows = newStream(w, "heatmap cells", heatmapMaxCells, func(c *cellClicks) partition { return heatmapPartition(c.cell.day) })
	w.heatmapRows.key = func(c *cellClicks) any { return c.cell }
	w.heatmapRows.merge = func(old *cellClicks, new cellClicks) { old.clicks += new.clicks }
	return w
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
		health.WriterQueueDepth.Add(1)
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
		rawclass.Note(e.SiteID, e.Retention)
		copyEventMaps(&e)
		sanitizeEvent(&e)
		// ReserveEvent guarantees queue capacity. A blocking send avoids a
		// lossy fallback if that invariant is accidentally weakened later.
		queued, _ := w.events.Get().(*Event)
		if queued == nil {
			queued = new(Event)
		}
		*queued = e
		queued.received = time.Now()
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
		r.w.freeSlots(1)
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

	work, end := dbretry.Outlast(ctx, stopAttempt+shutdownTimeout)
	defer end()
	w.running, w.work = ctx, work
	sessionDone := make(chan error, 1)
	heatmapDone := make(chan error, 1)
	go func() { sessionDone <- w.runSessions(ctx) }()
	go func() { heatmapDone <- w.runHeatmaps(ctx, w.upsertHeatmaps) }()
	eventErr := w.runEvents(ctx, w.copyEvents)
	sessionErr := <-sessionDone
	heatmapErr := <-heatmapDone
	return errors.Join(eventErr, sessionErr, heatmapErr)
}

// shutdownContext ends when a stop has no time left. Events, visits and heatmaps each have
// one, and use the time side by side.
func (w *Writer) shutdownContext() (context.Context, context.CancelFunc) {
	running := w.running
	if running == nil {
		running = context.Background()
	}
	return context.WithDeadline(context.Background(), dbretry.StopTime(running, shutdownTimeout))
}

// working is the time in which the outcome of a commit can still be found out.
func (w *Writer) working(attempt context.Context) context.Context {
	if w.work != nil {
		return w.work
	}
	return attempt
}

// take moves a queued event into the batch and recycles its storage.
func (w *Writer) take(batch []Event, queued *Event) []Event {
	batch = append(batch, *queued)
	*queued = Event{}
	w.events.Put(queued)
	return batch
}

func (w *Writer) runEvents(ctx context.Context, write func(context.Context, []Event) error) error {
	defer w.eventRows.stop()
	defer w.taken.Store(&takenEvents{ended: true}) // what still waits is lost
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
			if len(batch)+len(w.late)+len(w.eventRows.held) != 0 {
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
	attemptCtx, end := dbretry.OutlastBy(ctx, stopAttempt)
	defer end()
	if len(batch) != 0 {
		w.newest = batch[len(batch)-1].received
	}
	batch, err := w.storeCurrent(ctx, attemptCtx, batch, write)
	if err != nil {
		return batch, err
	}
	if len(w.late) == 0 {
		w.noteTaken()
		return batch, nil
	}
	if !time.Now().Before(w.lateAgain) {
		err = w.storeLate(ctx, attemptCtx, write)
		if err == nil {
			w.noteTaken()
		}
		if !errors.Is(err, errDayClosing) {
			return batch, err
		}
		w.lateAgain = time.Now().Add(lateRetryPause)
	}
	// Late events may use a quarter of the queue, and more as long as an eighth
	// of it stays free for new events.
	if excess := min(len(w.slots)-(cap(w.slots)-cap(w.slots)/8), len(w.late)-(cap(w.slots)+3)/4); excess > 0 {
		limit := len(w.late) - excess
		Dropped.Add(int64(excess))
		health.WriterQueueFullDropped.Add(uint64(excess))
		slog.Warn("too many events are waiting for a day close, dropped the newest", "count", excess)
		clear(w.late[limit:])
		w.late = w.late[:limit]
		w.freeSlots(excess)
	}
	w.noteTaken()
	return batch, nil
}

// noteTaken tells the loop of the visits what is taken, after all of that is stored or
// waits in late or for a partition.
func (w *Writer) noteTaken() {
	taken := &takenEvents{to: w.newest}
	now := time.Now()
	if len(w.slots) == len(w.late)+len(w.eventRows.held) { // no other is on its way
		taken.to = now
	}
	for _, events := range [][]Event{w.late, w.eventRows.held} {
		for i := range events {
			if taken.waiting == nil {
				taken.waiting = map[visitID]bool{}
			}
			taken.waiting[visitID{events[i].SiteID, events[i].SessionID}] = true
		}
	}
	w.taken.Store(taken)
}

// eventsStored reports whether the events of the visit are stored. They tell whether a
// visit of an erased profile is someone else's too.
func (w *Writer) eventsStored(snapshot *session.Snapshot) bool {
	if len(w.slots) == 0 {
		return true
	}
	taken := w.taken.Load()
	if taken == nil {
		return false
	}
	return taken.ended || !snapshot.Received.Add(eventDelay).After(taken.to) && !taken.waiting[visitID{snapshot.SiteID, snapshot.SessionID}]
}

// setAside moves the rows that need the lock of a day close from batch to late. These
// are the rows of an ended day. When a day was being closed nevertheless, these
// are also the rows that are compared with the deletions, and at last all.
func setAside[T any](w *Writer, batch, late []T, try int, dayOf func(*T) siteDay, waited func(*T) (lateRow, bool)) (current, after []T) {
	w.trackingMu.RLock()
	registry := w.trackingSites
	w.trackingMu.RUnlock()
	now := w.now()
	current = batch[:0]
	for i := range batch {
		aside := try > 1 || dayIsOver(registry, dayOf(&batch[i]), now)
		if !aside && try == 1 {
			_, aside = waited(&batch[i])
		}
		if aside {
			late = append(late, batch[i])
		} else {
			current = append(current, batch[i])
		}
	}
	clear(batch[len(current):])
	return current, late
}

func eventDay(e *Event) siteDay { return siteDay{e.SiteID, e.LocalDay} }

func visitDay(s *session.Snapshot) siteDay { return siteDay{s.SiteID, s.LocalDay} }

// storeCurrent sets the events aside that need the lock of a day close and writes
// the others. It returns those that are not stored when it fails.
func (w *Writer) storeCurrent(waitCtx, attemptCtx context.Context, batch []Event, write func(context.Context, []Event) error) ([]Event, error) {
	for try := 0; ; try++ {
		var current []Event
		current, w.late = setAside(w, batch, w.late, try, eventDay, lateEvent)
		w.keepNewerTraits(current)
		// Also without events, for those that wait for a partition.
		done, err := w.flushEvents(waitCtx, attemptCtx, current, write)
		if err == nil {
			return current[:0], nil
		}
		batch = current[done:]
		if !errors.Is(err, errDayClosing) {
			return batch, err
		}
		// A day ended since, or some of these have waited so long that they are compared
		// with the deletions. The next try sets them aside.
		if err := waitCtx.Err(); err != nil {
			return batch, err
		}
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
		done, err := w.flushEvents(waitCtx, attemptCtx, w.late[:min(len(w.late), batchSize)], write)
		w.late = w.late[done:]
		if err != nil {
			return err
		}
	}
	w.late = nil
	return nil
}

func (w *Writer) shutdownEvents(batch []Event, write func(context.Context, []Event) error) error {
	w.stopAccepting()
	shutdownCtx, cancel := w.shutdownContext()
	defer cancel()
	w.eventRows.tries = dbretry.StopTries()

	for {
		if len(batch) != 0 {
			var err error
			if batch, err = w.storeCurrent(shutdownCtx, shutdownCtx, batch, write); err != nil {
				return w.abandonEvents(len(batch)+len(w.ch), err)
			}
		}

		for len(batch) < batchSize {
			select {
			case event := <-w.ch:
				batch = w.take(batch, event)
			default:
				if len(batch) == 0 {
					return w.finishEvents(shutdownCtx, write)
				}
				break
			}
			if len(w.ch) == 0 {
				break
			}
		}
	}
}

// finishEvents stores the events that wait for a day close or a partition, or
// gives them up.
func (w *Writer) finishEvents(ctx context.Context, write func(context.Context, []Event) error) error {
	w.noteTaken()
	for len(w.late) != 0 {
		err := w.storeLate(ctx, ctx, write)
		if errors.Is(err, errDayClosing) {
			err = waitBackoff(ctx, initialBackoff)
		}
		if err != nil {
			return w.abandonEvents(0, err)
		}
	}
	w.noteTaken()
	held := len(w.eventRows.held)
	err := w.eventRows.finish(ctx, w.checked(write))
	w.release(held - len(w.eventRows.held))
	if err != nil {
		return w.abandonEvents(0, err)
	}
	return nil
}

// abandonEvents counts events that are lost at the stop: count, and those that
// wait for a day close or a partition.
func (w *Writer) abandonEvents(count int, err error) error {
	abandoned := count + len(w.late) + len(w.eventRows.held)
	health.WriterQueueDepth.Add(-int64(abandoned))
	ShutdownAbandoned.Add(int64(abandoned))
	health.WriterShutdownAbandoned.Add(uint64(abandoned))
	slog.Error("writer abandoned queued rows during shutdown", "count", abandoned, "error", err)
	return fmt.Errorf("flush events at shutdown: %w", err)
}

// flushEvents is retryEvents for queued events: it gives back the places of those
// that are written or left out.
func (w *Writer) flushEvents(waitCtx, attemptCtx context.Context, batch []Event, write func(context.Context, []Event) error) (int, error) {
	held := len(w.eventRows.held)
	done, err := w.retryEvents(waitCtx, attemptCtx, batch, write)
	w.release(held + done - len(w.eventRows.held))
	clear(batch[:done])
	return done, err
}

func (w *Writer) release(count int) {
	Written.Add(int64(count))
	w.freeSlots(count)
}

func (w *Writer) freeSlots(count int) {
	health.WriterQueueDepth.Add(-int64(count))
	for range count {
		<-w.slots
	}
}

func (w *Writer) stopAccepting() {
	w.stateMu.Lock()
	w.accepting = false
	w.stateMu.Unlock()
	w.inflight.Wait()
}

// retryEvents returns how many events from the start of the batch are done. After
// an error the caller must not write those again. The error is errDayClosing when
// the others need a lock that a day close holds.
func (w *Writer) retryEvents(waitCtx, attemptCtx context.Context, batch []Event, write func(context.Context, []Event) error) (int, error) {
	return w.eventRows.flush(waitCtx, attemptCtx, batch, w.checked(write))
}

// checked applies the privacy settings of the moment before each write.
func (w *Writer) checked(write func(context.Context, []Event) error) func(context.Context, []Event) error {
	return func(ctx context.Context, rows []Event) error {
		w.suppressRestrictedIdentity(rows)
		started := time.Now()
		err := write(ctx, rows)
		if err == nil && len(rows) > 0 {
			health.CopySeconds.Observe(time.Since(started).Seconds())
		}
		return err
	}
}

func eventPartition(event *Event) partition { return rawPartition(event.Retention, event.TS) }

func sessionPartition(snapshot *session.Snapshot) partition {
	p := rawPartition(snapshot.Retention, snapshot.Start)
	p.table = "sessions"
	return p
}

// sessionID names one row of sessions.
type sessionID struct {
	site  int32
	start int64
	id    int64
	class db.RetentionClass
}

// dropEndedSessions limits the ended sessions that collect in memory while none
// can be stored.
func (w *Writer) dropEndedSessions() int {
	if memory, ok := w.sess.(interface{ DropEnded(keep int) int }); ok {
		return memory.DropEnded(maxWaitingSessions)
	}
	return 0
}

func (w *Writer) runSessions(ctx context.Context) error {
	if w.sess == nil {
		<-ctx.Done()
		return nil
	}
	defer w.sessionRows.stop()
	w.sessionsTaken = time.Now()
	ticker := time.NewTicker(w.sessionFlush)
	defer ticker.Stop()
	var pending []session.Snapshot
	var again <-chan time.Time

	for {
		var err error
		select {
		case <-ticker.C:
			pending, err = w.flushSessions(ctx, pending)
		case <-again:
			// Also for the visits that had to wait for a partition.
			_, err = w.sessionRows.flush(ctx, ctx, nil, w.upsertSessions)
		case <-ctx.Done():
			return w.shutdownSessions(pending)
		}
		if err == nil {
			err = w.storeLateVisits(ctx)
		}
		again = nil
		if errors.Is(err, errDayClosing) || err == nil && w.sessionRows.changed {
			again = time.After(initialBackoff)
		} else if err != nil {
			return w.shutdownSessions(pending)
		}
	}
}

func (w *Writer) shutdownSessions(pending []session.Snapshot) error {
	w.stopAccepting()
	shutdownCtx, cancel := w.shutdownContext()
	defer cancel()
	w.sessionRows.tries = dbretry.StopTries()
	// Visits wait for their events in the first seven tenths of the time, so that some is
	// left for them when the events cannot be stored.
	until, _ := shutdownCtx.Deadline()
	w.eventsUntil = time.Now().Add(time.Until(until) * 7 / 10)
	pending, err := w.flushSessions(shutdownCtx, pending)
	for err == nil && len(w.lateVisits) != 0 {
		if err = w.storeLateVisits(shutdownCtx); errors.Is(err, errDayClosing) {
			err = waitBackoff(shutdownCtx, initialBackoff)
		}
	}
	if err == nil {
		err = w.sessionRows.finish(shutdownCtx, w.upsertSessions)
	}
	if err != nil {
		abandoned := int64(len(pending) + len(w.lateVisits) + len(w.sessionRows.held))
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
			pending = w.takeSessions()
		}
		empty := len(pending) == 0 // then only for the sessions that wait for a partition
		var err error
		if pending, err = w.storeVisits(ctx, pending); err != nil {
			return pending, err
		}
		if empty {
			return nil, nil
		}
		pending = nil
	}
}

// storeVisits is storeCurrent for visits. It returns those that are not stored when
// it fails.
func (w *Writer) storeVisits(ctx context.Context, pending []session.Snapshot) ([]session.Snapshot, error) {
	for try := 0; ; try++ {
		waiting := len(w.lateVisits)
		var current []session.Snapshot
		current, w.lateVisits = setAside(w, pending, w.lateVisits, try, visitDay, lateVisit)
		if len(w.lateVisits) != waiting {
			w.lateVisits = w.sessionRows.joined(w.lateVisits)
			// The oldest are left out, as in hold.
			if over := len(w.lateVisits) - maxWaitingSessions; over > 0 {
				w.lateVisits = slices.Delete(w.lateVisits, 0, over)
				w.sessionRows.crowded += over
			}
		}
		w.dropOlderVisits(current)
		done, err := w.sessionRows.flush(ctx, ctx, current, w.upsertSessions)
		clear(current[:done])
		if err == nil {
			return nil, nil
		}
		pending = current[done:]
		if !errors.Is(err, errDayClosing) {
			return pending, err
		}
		if err := ctx.Err(); err != nil {
			return pending, err
		}
	}
}

// dropOlderVisits removes what waits of the same visits: it would replace the newer
// state later.
func (w *Writer) dropOlderVisits(current []session.Snapshot) {
	if len(w.lateVisits) == 0 || len(current) == 0 {
		return
	}
	newer := make(map[any]bool, len(current))
	for i := range current {
		newer[w.sessionRows.key(&current[i])] = true
	}
	w.lateVisits = slices.DeleteFunc(w.lateVisits, func(s session.Snapshot) bool { return newer[w.sessionRows.key(&s)] })
}

// storeLateVisits writes the visits that were set aside, without those whose events
// still wait. It returns errDayClosing when some are left.
func (w *Writer) storeLateVisits(ctx context.Context) error {
	ready := w.lateVisits[:0]
	var waiting []session.Snapshot
	for i := range w.lateVisits {
		if w.eventsFirst(&w.lateVisits[i]) {
			waiting = append(waiting, w.lateVisits[i])
		} else {
			ready = append(ready, w.lateVisits[i])
		}
	}
	w.lateVisits = waiting
	w.noteAwaited(len(waiting))
	for len(ready) != 0 {
		part := ready[:min(len(ready), sessionBatchSize)]
		done, err := w.sessionRows.flush(ctx, ctx, part, w.upsertSessions)
		ready = ready[done:]
		if err != nil {
			w.lateVisits = append(ready, waiting...)
			return err
		}
	}
	if len(waiting) != 0 {
		return errDayClosing
	}
	return nil
}

// noteAwaited says once in the log that visits wait for their events for long.
func (w *Writer) noteAwaited(count int) {
	switch {
	case count == 0:
		w.eventsAwaited, w.awaitedTold = time.Time{}, false
	case w.eventsAwaited.IsZero():
		w.eventsAwaited = time.Now()
	case !w.awaitedTold && time.Since(w.eventsAwaited) >= visitsWaitQuietly:
		slog.Warn("visits wait until their events are stored", "count", count, "for", time.Since(w.eventsAwaited).Round(time.Second))
		w.awaitedTold = true
	}
}

// eventsFirst reports whether the visit is compared with the deletions and has to
// wait for its events until then.
func (w *Writer) eventsFirst(snapshot *session.Snapshot) bool {
	if !w.eventsUntil.IsZero() && time.Now().After(w.eventsUntil) {
		return false
	}
	_, waited := lateVisit(snapshot)
	return waited && !w.eventsStored(snapshot)
}

// takeSessions takes the changed sessions and notes when their last hit arrived. A
// hit can carry an older time, but it came after everything was taken before.
func (w *Writer) takeSessions() []session.Snapshot {
	now := time.Now()
	taken := w.sess.Dirty(sessionBatchSize)
	for i := range taken {
		received := taken[i].Last
		if received.Before(w.sessionsTaken) {
			received = w.sessionsTaken
		}
		if received.After(now) {
			received = now
		}
		taken[i].Received = received
	}
	if len(taken) < sessionBatchSize {
		w.sessionsTaken = now
	}
	return taken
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
	once := dbretry.Once{Pool: pool, What: "events", Asking: w.eventRows.asks}
	return storeUndeleted(ctx, w.working(ctx), once, w.dayCloseLockWait, events, lateRows[Event]{of: lateEvent, sharedBy: w.sharedByWaiting, invalidateSite: w.invalidateSite, end: w.endVisits, sample: storedEvent}, func(tx pgx.Tx, events []Event) error {
		return w.writeEvents(ctx, tx, events)
	})
}

// Store writes synchronously when a delivery receipt must commit with its event.
// created is the original event time, even when a resend is reported today.
// A deletion leaves the receipt in tx and returns false without an error.
func (r *EventReservation) Store(ctx context.Context, tx pgx.Tx, e Event, created time.Time) (bool, error) {
	var stored bool
	err := errors.New("writer: reservation already used")
	r.once.Do(func() {
		w := r.w
		defer w.inflight.Done()
		defer w.freeSlots(1)
		rawclass.Note(e.SiteID, e.Retention)
		copyEventMaps(&e)
		sanitizeEvent(&e)
		events := []Event{e}
		w.suppressRestrictedIdentity(events)
		w.suppressTombstonedProfiles(events)
		if events[0].RevenueMicros != e.RevenueMicros {
			err = errors.New("writer: revenue currency changed")
			return
		}
		events[0].received = created
		if now := time.Now(); created.After(now) {
			events[0].received = now
		}
		stored, err = w.storeEvent(ctx, tx, events)
	})
	return stored, err
}

func (w *Writer) storeEvent(ctx context.Context, tx pgx.Tx, events []Event) (bool, error) {
	_, late := lateEvent(&events[0])
	oldDay := len(olderLocalDays(w, events, w.now(), eventDay)) != 0
	checkDeletion := late || oldDay
	if checkDeletion {
		if err := lockLateRows(ctx, tx, w.dayCloseLockWait); err != nil {
			return false, err
		}
		// The original day can be closing even when the event is reported today.
		if !oldDay {
			if err := lockDayClose(ctx, tx, w.dayCloseLockWait); err != nil {
				return false, err
			}
		}
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer savepoint.Rollback(ctx)
	if err := w.writeEvents(ctx, savepoint, events); err != nil {
		return false, err
	}
	if _, nowLate := lateEvent(&events[0]); nowLate && !checkDeletion {
		return false, errTurnLate
	}
	if checkDeletion {
		row := eventRow(&events[0])
		// Match the original visit even if the resend is reported on a later day.
		row.first, row.last = row.received, row.received
		row.direct = true
		found, err := findDeleted(ctx, savepoint, []lateRow{row}, func(int) {})
		if err != nil {
			return false, err
		}
		if len(found) != 0 {
			return false, savepoint.Rollback(ctx)
		}
	}
	err = savepoint.Commit(ctx)
	return err == nil, err
}

func (w *Writer) writeEvents(ctx context.Context, tx pgx.Tx, events []Event) error {
	lateDays := olderLocalDays(w, events, w.now(), eventDay)
	if len(lateDays) != 0 {
		if err := lockDayClose(ctx, tx, w.dayCloseLockWait); err != nil {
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
		return markClosedDays(ctx, tx, lateDays)
	}
	return nil
}

// storedEvent asks whether the event is in the table, for dbretry.Once.
func storedEvent(e *Event) *dbretry.Sample {
	return &dbretry.Sample{
		SQL:  `select exists(select 1 from events where site_id=$1 and retention_class=$2 and ts=$3 and local_day=$4 and visitor_id=$5 and session_id=$6 and kind=$7 and path_id=$8 and name_id=$9)`,
		Args: []any{e.SiteID, e.Retention, e.TS, e.LocalDay, e.VisitorID, e.SessionID, e.Kind, e.PathID, e.NameID},
	}
}

func lateEvent(e *Event) (lateRow, bool) {
	if e.received.IsZero() || time.Since(e.received) < lateAfter {
		return lateRow{}, false
	}
	return eventRow(e), true
}

func eventRow(e *Event) lateRow {
	row := lateRow{site: e.SiteID, session: e.SessionID, visitor: e.VisitorID, day: rowDay(e.LocalDay, e.TS),
		first: e.TS, last: e.TS, received: e.received, profile: e.erased}
	if e.ProfileExternalID != "" {
		hash := sha256.Sum256([]byte(e.ProfileExternalID))
		row.profile = hash[:]
	}
	return row
}

func lateVisit(s *session.Snapshot) (lateRow, bool) {
	if s.Received.IsZero() || time.Since(s.Received) < lateAfter {
		return lateRow{}, false
	}
	return lateRow{site: s.SiteID, session: s.SessionID, visitor: s.VisitorID, day: rowDay(s.LocalDay, s.Start),
		first: s.Start, last: s.Last, received: s.Received, visit: true, source: s.Source, country: s.Country}, true
}

func rowDay(day, at time.Time) time.Time {
	if day.IsZero() {
		return at.UTC()
	}
	return day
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
	// In one order: two servers that lock the same rows in different orders deadlock.
	_, err := tx.Exec(ctx, `
insert into site_last_event(site_id,last_event_at)
select accepted.site_id,accepted.last_event_at
from unnest($1::bigint[],$2::timestamptz[]) as accepted(site_id,last_event_at)
join sites on sites.id=accepted.site_id
order by accepted.site_id
on conflict (site_id) do update set
last_event_at=greatest(site_last_event.last_event_at,excluded.last_event_at)`, siteIDs, timestamps)
	if err != nil {
		return fmt.Errorf("upsert site last events: %w", err)
	}
	return nil
}

// olderLocalDays lists the days of the rows that are over in their site.
func olderLocalDays[T any](w *Writer, rows []T, now time.Time, dayOf func(*T) siteDay) []siteDay {
	w.trackingMu.RLock()
	registry := w.trackingSites
	w.trackingMu.RUnlock()
	unique := make(map[siteDay]struct{})
	last := siteDay{}
	for i := range rows {
		key := dayOf(&rows[i])
		if key == last {
			continue
		}
		last = key
		if dayIsOver(registry, key, now) {
			unique[key] = struct{}{}
		}
	}
	result := make([]siteDay, 0, len(unique))
	for key := range unique {
		result = append(result, key)
	}
	return result
}

// dayIsOver reports whether the day can already be closed.
func dayIsOver(registry sites.Registry, key siteDay, now time.Time) bool {
	if key.day.IsZero() {
		return false
	}
	if registry == nil {
		return true
	}
	site, ok := registry.Site(key.site)
	if !ok || site.TZ == nil {
		// The row's local day was derived while the site was known. If the
		// registry entry is unavailable at flush time, conservatively check
		// that day under the close lock instead of assuming UTC.
		return true
	}
	localNow := now.In(site.TZ)
	currentDay := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
	return key.day.Before(currentDay)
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
	// In one order: two servers that lock the same rows in different orders deadlock.
	rows, err := tx.Query(ctx, `
		insert into profiles(site_id, external_id, traits, first_seen_at, last_seen_at)
		select staged.site_id, staged.external_id, staged.traits, staged.first_seen_at, staged.last_seen_at
		from profiles_stage staged
		where not exists (
			select 1 from profile_tombstones tombstone
			where tombstone.site_id=staged.site_id
				and tombstone.external_hash=staged.external_hash
		)
		order by staged.site_id, staged.external_id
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
				events[i].erase()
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
	// A visit has one row, so that it can be stored again when a commit got no answer.
	return storeUndeleted(ctx, ctx, dbretry.Once{Pool: pool}, w.dayCloseLockWait, snapshots, lateRows[session.Snapshot]{of: lateVisit, wait: w.eventsFirst, invalidateSite: w.invalidateSite, end: w.endVisits}, func(tx pgx.Tx, snapshots []session.Snapshot) error {
		// The database can have been away since these were taken.
		for i := range snapshots {
			if w.eventsFirst(&snapshots[i]) {
				return errDayClosing
			}
		}
		// A closed day is made from the visits, too, and they come after their events.
		lateDays := olderLocalDays(w, snapshots, w.now(), visitDay)
		if len(lateDays) != 0 {
			if err := lockDayClose(ctx, tx, w.dayCloseLockWait); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `create temporary table sessions_stage (like sessions) on commit drop`); err != nil {
			return err
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"sessions_stage"}, sessionColumns, &sessionSource{snapshots: snapshots}); err != nil {
			return err
		}
		// Only a visit that is new to its day, or that had to wait, has the day closed
		// again. One that goes on for hours would do so with each update.
		markDays := lateDays
		if len(lateDays) != 0 {
			var err error
			if markDays, err = newVisitDays(ctx, tx, snapshots, lateDays); err != nil {
				return err
			}
			for i := range snapshots {
				if _, waited := lateVisit(&snapshots[i]); waited {
					markDays = append(markDays, siteDay{snapshots[i].SiteID, snapshots[i].LocalDay})
				}
			}
		}
		// In one order: two servers that lock the same rows in different orders deadlock.
		if _, err := tx.Exec(ctx, `
			insert into sessions (`+strings.Join(sessionColumns, ", ")+`)
			select `+strings.Join(sessionColumns, ", ")+` from sessions_stage
			order by site_id, start, session_id, retention_class
			on conflict (site_id, start, session_id, retention_class) do update set
				entry_path = coalesce(nullif(sessions.entry_path, 0), excluded.entry_path),
				last = greatest(sessions.last, excluded.last),
				exit_path = case when excluded.last >= sessions.last and excluded.pageviews >= sessions.pageviews
					then excluded.exit_path else sessions.exit_path end,
				pageviews = greatest(sessions.pageviews, excluded.pageviews),
				events = greatest(sessions.events, excluded.events),
				engagement_ms = greatest(sessions.engagement_ms, excluded.engagement_ms),
				bounce = greatest(sessions.pageviews, excluded.pageviews) = 1 and greatest(sessions.events, excluded.events) = 0
			where excluded.last >= sessions.last or (sessions.entry_path = 0 and excluded.entry_path <> 0)`); err != nil {
			return err
		}
		if len(markDays) != 0 {
			return markClosedDays(ctx, tx, markDays)
		}
		return nil
	})
}

// newVisitDays returns those of the days for which sessions_stage has a visit that
// is not stored yet. The subquery keeps to the index of the stored visits, and the
// classes and the time range to their partitions.
func newVisitDays(ctx context.Context, tx pgx.Tx, snapshots []session.Snapshot, days []siteDay) ([]siteDay, error) {
	siteIDs := make([]int32, len(days))
	dates := make([]time.Time, len(days))
	for i, key := range days {
		siteIDs[i], dates[i] = key.site, key.day
	}
	var classes []int16
	var first, last time.Time
	for i := range snapshots {
		if !slices.Contains(days, siteDay{snapshots[i].SiteID, snapshots[i].LocalDay}) {
			continue
		}
		if class := int16(snapshots[i].Retention); !slices.Contains(classes, class) {
			classes = append(classes, class)
		}
		start := snapshots[i].Start
		if first.IsZero() || start.Before(first) {
			first = start
		}
		if start.After(last) {
			last = start
		}
	}
	if err := planForValues(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
select distinct s.site_id, s.local_day
from sessions_stage s join unnest($1::integer[], $2::date[]) as late(site_id, day) on late.site_id=s.site_id and late.day=s.local_day
where (select true from sessions stored
  where stored.site_id=s.site_id and stored.start=s.start and stored.session_id=s.session_id and stored.retention_class=s.retention_class
    and stored.retention_class=any($3::smallint[]) and stored.start between $4 and $5
  limit 1) is null`, siteIDs, dates, classes, first, last)
	if err != nil {
		return nil, fmt.Errorf("find new visits of earlier days: %w", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (siteDay, error) {
		var key siteDay
		err := row.Scan(&key.site, &key.day)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("find new visits of earlier days: %w", err)
	}
	return found, nil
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
