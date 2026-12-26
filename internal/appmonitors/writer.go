package appmonitors

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
)

const (
	defaultQueue    = 4096
	shutdownTimeout = 15 * time.Second
	keepLimit       = 15 * time.Minute // for a check-in that the database does not take while it takes others
	lockedMonitors  = 3                // so many locked monitors set their project aside
	lockedProjects  = 3                // with more projects that have any, one is enough
)

// Stats counts named events (sentryingest.Stats satisfies it).
type Stats interface {
	Add(category string, n uint64)
}

// Recorder stores one check-in; Store implements it, tests replace it.
type Recorder interface {
	Record(ctx context.Context, ci CheckIn) error
}

// Drop counts a check-in that is not stored in the statistics of its project.
type Drop func(siteID int32, at time.Time, reason dropstats.Reason)

// Writer takes check-ins from the ingest handler and records them on one
// goroutine, in order. Enqueue never blocks and never touches the database: a
// full queue drops the check-in and counts checkin_queue_full.
//
// While the database is away, the check-ins wait and are tried again. When only one
// of them is not taken, for example because its monitor is locked, it is set aside
// with the later ones of the same monitor, and the others go on. Each lock that is not
// free costs a wait, so after a few of them the whole project is set aside.
type Writer struct {
	rec   Recorder
	stats Stats
	drop  Drop
	ch    chan *queued // pointers, so an idle queue does not reserve room for every slot
	keep  dbretry.Keeper
	limit time.Duration // keepLimit; tests shorten it

	// These are of the loop only.
	logged time.Time                     // when refused settings were last logged
	stored time.Time                     // when the database last took a check-in
	next   time.Time                     // when one that is aside is tried again
	pause  time.Duration                 // after the next failure of one that is aside
	order  []monitorKey                  // the monitors in aside, the next to try first
	locked map[int32]map[monitorKey]bool // by project: monitors that were locked since it last took a check-in
	lost   int                           // check-ins given up because the server stops

	mu         sync.Mutex
	closed     bool
	accepted   uint64 // the number of the last check-in that was taken in
	passed     uint64 // the last one that was stored, refused or set aside
	aside      map[monitorKey]*setAside
	asideCount int

	work     context.Context // ends when the time for the shutdown is over
	stopWork context.CancelFunc
	stop     chan struct{}
	done     chan struct{}
}

type monitorKey struct {
	site              int32
	slug, environment string
}

type queued struct {
	CheckIn
	number uint64
	since  time.Time // when it was set aside
}

func (q *queued) monitor() monitorKey { return monitorKey{q.SiteID, q.Slug, q.Environment} }

// setAside is what waits for one monitor, in order.
type setAside struct {
	since    time.Time
	checkIns []*queued
}

// NewWriter starts a writer with a queue of queueSize (4,096 when <= 0). stats and
// drop can be nil.
func NewWriter(rec Recorder, queueSize int, stats Stats, drop Drop) *Writer {
	if queueSize <= 0 {
		queueSize = defaultQueue
	}
	w := &Writer{rec: rec, stats: stats, drop: drop, ch: make(chan *queued, queueSize), pause: dbretry.FirstPause, limit: keepLimit,
		aside: map[monitorKey]*setAside{}, locked: map[int32]map[monitorKey]bool{}, stop: make(chan struct{}), done: make(chan struct{})}
	w.work, w.stopWork = context.WithCancel(context.Background())
	w.keep = dbretry.Keeper{Stopping: w.stop, Again: databaseAway, Log: outage.Log{
		Start: "check-ins cannot be stored; they wait and are tried again", Still: "check-ins still cannot be stored",
		End: "check-ins can be stored again"}}
	go w.loop()
	return w
}

// databaseAway reports an error that any check-in would get. A lock that is not free
// says something about one monitor only.
func databaseAway(err error) bool { return dbretry.Blame(err) == dbretry.Database && !lockTimeout(err) }

func lockTimeout(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}

func (w *Writer) count(category string) {
	if w.stats != nil {
		w.stats.Add(category, 1)
	}
}

// Enqueue queues a check-in; false means it was dropped. Those that are set aside
// need their places, so what waits never exceeds the queue.
func (w *Writer) Enqueue(ci CheckIn) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return false
	}
	if len(w.ch)+w.asideCount >= cap(w.ch) {
		w.count("checkin_queue_full")
		return false
	}
	w.accepted++
	w.ch <- &queued{CheckIn: ci, number: w.accepted} // there is room: only this sends
	return true
}

// Close is CloseBy with the usual limit.
func (w *Writer) Close() { w.CloseBy(time.Now().Add(shutdownTimeout)) }

// CloseBy stops accepting check-ins, records what is queued and waits. When the time is
// over it gives up what is left. It is safe to call more than once.
func (w *Writer) CloseBy(until time.Time) {
	w.mu.Lock()
	first := !w.closed
	w.closed = true
	w.mu.Unlock()
	if first {
		close(w.stop)
		defer time.AfterFunc(time.Until(until), w.stopWork).Stop()
	}
	<-w.done
}

func (w *Writer) loop() {
	defer close(w.done)
	defer w.stopWork()
	for stopping := false; w.work.Err() == nil; {
		if stopping {
			select {
			case q := <-w.ch:
				w.take(q)
				continue
			default:
			}
			if len(w.order) == 0 {
				return
			}
		}
		var due <-chan time.Time
		if len(w.order) > 0 {
			due = time.After(time.Until(w.next))
		}
		stop := w.stop
		if stopping {
			stop = nil
		}
		select {
		case q := <-w.ch:
			w.take(q)
		case <-due:
			w.retryAside()
		case <-stop: // try at once, there is little time left
			stopping, w.next, w.pause = true, time.Time{}, dbretry.FirstPause
		case <-w.work.Done():
		}
	}
	w.giveUpRest()
}

// take records a check-in from the queue, or sets it aside.
func (w *Writer) take(q *queued) {
	if w.aside[q.monitor()] != nil || w.projectLocked(q.SiteID) { // earlier ones wait, or it would only cost time
		w.setAside(q)
	} else if err := w.record(q); err != nil {
		w.setAside(q)
		if len(w.order) == 1 {
			w.next, w.pause = time.Now().Add(dbretry.FirstPause), 2*dbretry.FirstPause
		}
		if w.work.Err() == nil {
			slog.Warn("a check-in cannot be stored; it waits with the later ones of its monitor", "site_id", q.SiteID, "monitor", q.Slug, "error", dbretry.Describe(err))
		}
	}
	w.mu.Lock()
	w.passed = q.number
	w.mu.Unlock()
}

// record writes one check-in, for as long as it takes while the database is away.
// Replaying is safe: a repeated check_in_id is ignored or completes its row. An error
// means that the check-in has to wait.
func (w *Writer) record(q *queued) error {
	write := func(ctx context.Context) error { return w.rec.Record(ctx, q.CheckIn) }
	err := w.keep.Do(w.work, write)
	if rowbatch.Refused(err) {
		// The failure may come from something that was remembered, such as a partition
		// that is gone. It is forgotten now, so a second try decides.
		err = w.keep.Do(w.work, write)
	}
	switch {
	case err == nil:
		w.stored = time.Now()
	case isPermanent(err):
		if errors.Is(err, ErrSettingsRefused) {
			w.stored = time.Now()
		}
		w.permanent(q.CheckIn, err)
	case rowbatch.Refused(err):
		w.notStored(q)
		slog.Error("a check-in is dropped, the database refuses it", "site_id", q.SiteID, "monitor", q.Slug, "error", dbretry.Describe(err))
	default:
		if lockTimeout(err) {
			w.lockedBy(q)
		}
		return err
	}
	delete(w.locked, q.SiteID)
	return nil
}

func (w *Writer) projectLocked(siteID int32) bool {
	n := len(w.locked[siteID])
	return n >= lockedMonitors || n > 0 && len(w.locked) > lockedProjects
}

// lockedBy remembers that the monitor of q was locked.
func (w *Writer) lockedBy(q *queued) {
	if w.projectLocked(q.SiteID) {
		return
	}
	if w.locked[q.SiteID] == nil {
		w.locked[q.SiteID] = map[monitorKey]bool{}
	}
	w.locked[q.SiteID][q.monitor()] = true
	if w.projectLocked(q.SiteID) {
		slog.Warn("several monitors of a project are locked; all its check-ins wait until one can be stored", "site_id", q.SiteID)
	}
}

func (w *Writer) setAside(q *queued) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := q.monitor()
	q.since = time.Now()
	a := w.aside[key]
	if a == nil {
		a = &setAside{since: q.since}
		w.aside[key] = a
		w.order = append(w.order, key)
	}
	a.checkIns = append(a.checkIns, q)
	w.asideCount++
}

// retryAside tries the first check-in of one monitor again.
func (w *Writer) retryAside() {
	key := w.order[0]
	a := w.aside[key]
	q := a.checkIns[0]
	if err := w.record(q); err != nil {
		if time.Since(q.since) < w.limit || !w.stored.After(q.since) {
			w.tryLater(key)
			w.next = time.Now().Add(w.pause)
			w.pause = dbretry.LongerPause(w.pause, w.stop)
			return
		}
		w.notStored(q)
		slog.Error("a check-in is dropped, the database did not take it for a long time", "site_id", q.SiteID, "monitor", q.Slug, "error", dbretry.Describe(err))
	}
	w.next, w.pause = time.Now(), dbretry.FirstPause
	w.mu.Lock()
	defer w.mu.Unlock()
	a.checkIns[0] = nil
	a.checkIns = a.checkIns[1:]
	w.asideCount--
	if len(a.checkIns) == 0 {
		delete(w.aside, key)
		w.order = w.order[1:]
	}
}

// tryLater puts a monitor at the end of the order. If its project is locked, the others
// of the project go there too, so that the next try is one of another project.
func (w *Writer) tryLater(key monitorKey) {
	var first, last []monitorKey
	for _, k := range w.order {
		switch {
		case k == key:
		case k.site == key.site && w.projectLocked(k.site):
			last = append(last, k)
		default:
			first = append(first, k)
		}
	}
	w.order = append(append(first, last...), key)
}

// giveUpRest counts what is left at the end of the shutdown.
func (w *Writer) giveUpRest() {
	for _, a := range w.aside {
		for _, q := range a.checkIns {
			w.notStored(q)
			w.lost++
		}
	}
	for {
		select {
		case q := <-w.ch:
			w.notStored(q)
			w.lost++
			continue
		default:
		}
		break
	}
	if w.lost > 0 {
		slog.Error("the server stopped before all check-ins were stored", "lost", w.lost)
	}
}

func (w *Writer) notStored(q *queued) {
	health.AppIngestWriteFailed.Add(1)
	w.count("checkin_write_failed")
	w.dropped(q.CheckIn, dropstats.AppNotStored)
}

func (w *Writer) dropped(ci CheckIn, reason dropstats.Reason) {
	if w.drop != nil {
		w.drop(ci.SiteID, ci.At, reason)
	}
}

// settled waits until every check-in that was taken in before the call is stored,
// refused or set aside. It is false when that took longer than limit, not counting the
// time in which the database could not store anything.
func (w *Writer) settled(ctx context.Context, limit time.Duration, usable func(context.Context) bool) (bool, error) {
	w.mu.Lock()
	last := w.accepted
	w.mu.Unlock()
	since, asked := time.Now(), time.Now()
	for {
		w.mu.Lock()
		done := w.passed >= last
		w.mu.Unlock()
		if done {
			return true, nil
		}
		if time.Since(since) >= limit {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
		if time.Since(asked) >= time.Second {
			if !usable(ctx) {
				since = time.Now()
			}
			asked = time.Now()
		}
	}
}

// keeps reports whether check-ins of a monitor are set aside, so that nobody can say yet
// that one is missing. After keepLimit it says no all the same.
func (w *Writer) keeps(siteID int32, slug, environment string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	a := w.aside[monitorKey{siteID, slug, environment}]
	return a != nil && time.Since(a.since) < w.limit
}

func isPermanent(err error) bool {
	return errors.Is(err, ErrUnknownMonitor) || errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrMonitorLimit) ||
		errors.Is(err, ErrSettingsRefused)
}

func (w *Writer) permanent(ci CheckIn, err error) {
	// The SDK gets no answer to its settings, so the log says what is wrong with
	// them. Once a minute is enough: the same job repeats it.
	settings := errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrSettingsRefused)
	if now := time.Now(); settings && now.Sub(w.logged) >= time.Minute {
		w.logged = now
		slog.Warn("cron monitor settings refused", "site_id", ci.SiteID, "monitor", ci.Slug, "reason", shorten(err.Error()))
	}
	switch {
	case errors.Is(err, ErrUnknownMonitor):
		w.count("checkin_unknown_monitor")
		w.dropped(ci, dropstats.AppCheckInNoSchedule)
	case errors.Is(err, ErrMonitorLimit):
		w.count("checkin_monitor_limit")
		w.dropped(ci, dropstats.AppCheckInInvalid)
	case errors.Is(err, ErrSettingsRefused):
		w.count("checkin_settings_refused") // the check-in is stored
	default:
		w.count("checkin_invalid_config")
		w.dropped(ci, dropstats.AppCheckInInvalid)
	}
}

func shorten(s string) string {
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}
