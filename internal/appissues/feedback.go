package appissues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/lateerase"
	"supermetry/internal/outage"
	"supermetry/internal/rowbatch"
)

// FeedbackItem is one scrubbed user report. The reporter's email and user ID are only
// ever present as keyed hashes, and the name is not kept at all until the opt-in to
// keep names exists. Message is already scrubbed and clipped by the sender.
type FeedbackItem struct {
	SiteID    int32
	At        time.Time
	EventID   string // the event the report is about; "" when unknown
	EmailHash []byte
	// UserHash is that of the reporter's user ID, as events carry it; nil when unknown.
	// Then the one of the event is stored.
	UserHash []byte
	Message  string
	URL      string
}

const (
	defaultFeedbackQueue = 1000
	feedbackBatch        = 100
	feedbackFlushEvery   = 2 * time.Second
	feedbackStopLimit    = 15 * time.Second
)

// FeedbackWriter stores feedback off the request path: Add never blocks or
// reads the database, a full queue drops the report. Run flushes on a size, an
// interval and shutdown.
//
// While the database is away, the batch being written is tried again until it is stored.
// Its reports keep their places in the queue, so memory does not grow.
type FeedbackWriter struct {
	pool      *pgxpool.Pool
	ch        chan FeedbackItem
	places    atomic.Int64 // reports that are queued or being written
	mu        sync.RWMutex
	closed    bool
	stopLimit time.Duration
	first     time.Duration // of the first attempt to write a batch; tests only
	drop      func(siteID int32, at time.Time, reason dropstats.Reason)
	// waiting holds the reports whose event is not stored yet. Only Run (or the
	// caller of Write, when Run is not used) touches it.
	waiting       []waitingFeedback
	dropped       int // given up for lack of room since droppedLogged
	droppedLogged time.Time
	tick          <-chan time.Time // tests only; nil: every feedbackFlushEvery
}

// NewFeedbackWriter returns a writer with a bounded queue (1000 when size <= 0).
func NewFeedbackWriter(pool *pgxpool.Pool, size int) *FeedbackWriter {
	if size <= 0 {
		size = defaultFeedbackQueue
	}
	return &FeedbackWriter{pool: pool, ch: make(chan FeedbackItem, size), stopLimit: feedbackStopLimit}
}

// CountDrops sets what counts an accepted report that is not stored. Call it before Run.
func (w *FeedbackWriter) CountDrops(drop func(siteID int32, at time.Time, reason dropstats.Reason)) {
	w.drop = drop
}

// Add queues one report; false means it was dropped.
func (w *FeedbackWriter) Add(it FeedbackItem) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return false
	}
	if w.places.Add(1) > int64(cap(w.ch)) {
		w.places.Add(-1)
		return false
	}
	w.ch <- it // there is room: it has a place
	return true
}

func (w *FeedbackWriter) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
}

// Run flushes until ctx ends, then drains and flushes what is left. It returns within
// the stop limit; reports it could not store by then are lost and counted.
func (w *FeedbackWriter) Run(ctx context.Context) error {
	work, end := dbretry.Outlast(ctx, w.stopLimit)
	defer end()
	defer context.AfterFunc(ctx, w.close)()
	keep := &dbretry.Keeper{Stopping: ctx.Done(), First: w.first, Growing: true, Log: outage.Log{
		Start: "app feedback cannot be stored; it waits and is tried again", Still: "app feedback still cannot be stored",
		End: "app feedback can be stored again"}}
	tick := w.tick
	if tick == nil {
		ticker := time.NewTicker(feedbackFlushEvery)
		defer ticker.Stop()
		tick = ticker.C
	}
	var loadNext time.Time // zero when it is done
	loadPause := feedbackLinkRetry
	load := func(now time.Time) {
		err := w.loadWaiting(ctx)
		if err == nil || ctx.Err() != nil {
			loadNext = time.Time{}
			return
		}
		slog.Error("app feedback: load unlinked reports", "error", err)
		loadNext, loadPause = now.Add(loadPause), 2*loadPause
	}
	load(time.Now())
	batch := make([]FeedbackItem, 0, feedbackBatch)
	flush := func() {
		if len(batch) > 0 {
			w.store(work, keep, batch)
			clear(batch)
			batch = batch[:0]
		}
	}
	for {
		select {
		case it := <-w.ch:
			batch = append(batch, it)
			if len(batch) >= feedbackBatch {
				flush()
			}
		case now := <-tick:
			flush()
			if !loadNext.IsZero() && !now.Before(loadNext) {
				load(now)
			}
			if err := w.linkWaiting(ctx, now); err != nil && ctx.Err() == nil {
				slog.Error("app feedback: link reports", "error", err)
			}
			w.logDropped(now)
		case <-ctx.Done():
			w.close()
			for {
				select {
				case it := <-w.ch:
					batch = append(batch, it)
					if len(batch) >= feedbackBatch {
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
func (w *FeedbackWriter) store(work context.Context, keep *dbretry.Keeper, batch []FeedbackItem) {
	defer w.places.Add(-int64(len(batch)))
	lost, err := rowbatch.Batch[FeedbackItem]{
		Site: func(it *FeedbackItem) int32 { return it.SiteID }, Keeper: keep,
		Write: func(ctx context.Context, items []FeedbackItem) error { return w.write(ctx, work, items) },
		Lost: func(items []FeedbackItem) {
			for _, it := range items {
				if w.drop != nil {
					w.drop(it.SiteID, it.At, dropstats.AppNotStored)
				}
			}
		},
	}.Store(work, batch)
	if err != nil {
		slog.Error("app feedback is lost", "reports", lost, "error", dbretry.Describe(err))
	}
}

// withoutErased leaves out the reports of erased users that were in the queue for so long that
// the erasure can have ended, and the reports about events that an erasure covers.
func withoutErased(ctx context.Context, tx pgx.Tx, items []FeedbackItem) ([]FeedbackItem, error) {
	var late, aboutEvents, fresh []FeedbackItem
	var rows []lateerase.Row
	kept := make([]FeedbackItem, 0, len(items))
	for _, it := range items {
		if !lateerase.Late(it.At) && it.EventID != "" {
			fresh = append(fresh, it)
			continue
		}
		if !lateerase.Late(it.At) || len(it.UserHash) == 0 && it.EventID == "" {
			kept = append(kept, it)
			continue
		}
		if len(it.UserHash) == 0 {
			aboutEvents = append(aboutEvents, it)
			continue
		}
		late = append(late, it)
		rows = append(rows, lateerase.Row{Site: it.SiteID, Received: it.At, User: it.UserHash})
	}
	erased, err := lateerase.Find(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	for i, by := range erased {
		switch {
		case by.User:
		case late[i].EventID == "":
			kept = append(kept, late[i])
		default:
			aboutEvents = append(aboutEvents, late[i])
		}
	}
	// Without the lock, so that the reports of other projects do not wait.
	search, others, err := askedSinceEvents(ctx, tx, fresh)
	if err != nil {
		return nil, err
	}
	kept = append(kept, others...)
	// Their events can be on their way to the database. One lock for all, see LockEvents.
	if err := lateerase.LockReports(ctx, tx, sitesOf(append(slices.Clone(aboutEvents), search...))); err != nil {
		return nil, err
	}
	if aboutEvents, err = withoutErasedEvents(ctx, tx, aboutEvents); err != nil {
		return nil, err
	}
	// That compares with the erasures since the report. An earlier one can have cleared the
	// event before the report arrived, as with new reports.
	cleared, others, err := askedSinceEvents(ctx, tx, aboutEvents)
	if err != nil {
		return nil, err
	}
	kept = append(kept, others...)
	if search, err = withoutClearedEvents(ctx, tx, append(search, cleared...)); err != nil {
		return nil, err
	}
	return append(kept, search...), nil
}

func sitesOf(items []FeedbackItem) []int32 {
	sites := make([]int32, len(items))
	for i, it := range items {
		sites[i] = it.SiteID
	}
	return sites
}

// feedbackEventAge is how much older than the report its event can be.
const feedbackEventAge = 48 * time.Hour

// askedSinceEvents divides reports about events: an erasure of the project can cover the events
// of the first ones, as far as that is known before it is known when they arrived.
func askedSinceEvents(ctx context.Context, tx pgx.Tx, items []FeedbackItem) (covered, others []FeedbackItem, err error) {
	if len(items) == 0 {
		return nil, nil, nil
	}
	oldest := make([]time.Time, len(items))
	for i, it := range items {
		oldest[i] = it.At.Add(-feedbackEventAge)
	}
	asked, err := lateerase.AskedAfter(ctx, tx, sitesOf(items), oldest)
	if err != nil {
		return nil, nil, err
	}
	for i, it := range items {
		if asked[i].Content() {
			covered = append(covered, it)
		} else {
			others = append(others, it)
		}
	}
	return covered, others, nil
}

// Both queries read the events of a few projects from one time on, once for all reports, and
// not at all without reports to look for. That time and the projects are parameters of their
// own, so that PostgreSQL leaves out the partitions before it: it does not do that with the
// times of the single reports. "is true" keeps the search for the IDs a lookup in a hash table;
// as a join it could read the events again for each report.
const (
	clearedEventsSQL = `
with f as materialized (
  select * from unnest($1::int[],$2::text[],$3::timestamptz[]) with ordinality as f(site_id,event_id,since,n)
  where not exists(select from app_event_bodies b where b.site_id=f.site_id and b.event_id=f.event_id and b.ts>=f.since and b.ts>=$4)
), e as materialized (
  select e.site_id, e.event_id, e.ts, e.received_at, e.user_hash, e.install_hash from app_events e
  where exists(select from f) and e.site_id=any($1) and e.ts>=$4 and (e.user_hash is null or e.install_hash is null)
    and (e.event_id in (select f.event_id from f)) is true
)
select f.n, f.site_id, e.received_at, e.user_hash is null, e.install_hash is null
from f join e on e.site_id=f.site_id and e.event_id=f.event_id and e.ts>=f.since`

	lateEventsSQL = `
with f as materialized (
  select * from unnest($1::int[],$2::text[],$3::timestamptz[]) with ordinality as f(site_id,event_id,since,n)
), e as materialized (
  select e.site_id, e.event_id, e.ts, e.user_hash, e.install_hash from app_events e
  where e.site_id=any($1) and e.ts>=$4 and (e.event_id in (select f.event_id from f)) is true
)
select f.n, e.user_hash, e.install_hash,
  exists(select from app_event_bodies b where b.site_id=e.site_id and b.event_id=e.event_id and b.ts=e.ts and b.ts>=$4)
from f join e on e.site_id=f.site_id and e.event_id=f.event_id and e.ts>=f.since`
)

// eventsOf returns the parameters of these queries.
func eventsOf(items []FeedbackItem) []any {
	ids, since := make([]string, len(items)), make([]time.Time, len(items))
	for i, it := range items {
		ids[i], since[i] = it.EventID, it.At.Add(-feedbackEventAge)
	}
	return []any{sitesOf(items), ids, since, slices.MinFunc(since, time.Time.Compare)}
}

// withoutClearedEvents leaves out reports about events that have lost their person to an
// erasure. An event that still names its person needs no look: the erasure finds the report by
// it, unless it clears the event in the milliseconds between this read and the end of the
// transaction. But nothing finds a report about an event that was stored without its person,
// or has lost it already, so the report must not be stored after that.
//
// The event has to have arrived before the request. So reports about new events are stored,
// also while the details of the event are still on their way. As in withoutErasedEvents, an
// older event without details that never had a person looks the same.
func withoutClearedEvents(ctx context.Context, tx pgx.Tx, items []FeedbackItem) ([]FeedbackItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	// Most events have their details, which are found by their key. Only for the others are
	// two days of the project's events read.
	found, err := tx.Query(ctx, clearedEventsSQL, eventsOf(items)...)
	if err != nil {
		return nil, fmt.Errorf("find the cleared events of feedback: %w", err)
	}
	type cleared struct {
		index         int
		user, install bool
	}
	var events []cleared
	var sites []int32
	var received []time.Time
	var n int
	var site int32
	var at time.Time
	var noUser, noInstall bool
	if _, err := pgx.ForEachRow(found, []any{&n, &site, &at, &noUser, &noInstall}, func() error {
		events, sites, received = append(events, cleared{n - 1, noUser, noInstall}), append(sites, site), append(received, at)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("find the cleared events of feedback: %w", err)
	}
	if len(events) == 0 {
		return items, nil
	}
	asked, err := lateerase.AskedAfter(ctx, tx, sites, received)
	if err != nil {
		return nil, err
	}
	gone := make([]bool, len(items))
	for i, e := range events {
		if asked[i].User && e.user || asked[i].Install && e.install {
			gone[e.index] = true
		}
	}
	return without(items, gone), nil
}

func without(items []FeedbackItem, gone []bool) []FeedbackItem {
	kept := make([]FeedbackItem, 0, len(items))
	for i, it := range items {
		if !gone[i] {
			kept = append(kept, it)
		}
	}
	return kept
}

// withoutErasedEvents leaves out late reports if an erasure covers their event, also those
// that name another user: the erasure itself deletes them with the event too. The event is
// compared by the user and install that it still has. One without them that has
// no body looks as an erasure since the report leaves it, and counts as erased. Projects
// without such an erasure are not searched, because that reads two days of their events.
//
// An event that never had a user looks the same if it has no body, or not yet: after an
// outage bodies can be stored later than reports. So while these conditions are met, it is
// likely that reports of others are left out too. The conditions are rare, and keeping the
// report of an erased person would be worse.
func withoutErasedEvents(ctx context.Context, tx pgx.Tx, items []FeedbackItem) ([]FeedbackItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	times := make([]time.Time, len(items))
	for i, it := range items {
		times[i] = it.At
	}
	asked, err := lateerase.Asked(ctx, tx, sitesOf(items), times)
	if err != nil {
		return nil, err
	}
	var search []FeedbackItem
	var searched []int // their places in items
	for i, it := range items {
		if asked[i].Content() {
			search, searched = append(search, it), append(searched, i)
		}
	}
	if len(search) == 0 {
		return items, nil
	}
	found, err := tx.Query(ctx, lateEventsSQL, eventsOf(search)...)
	if err != nil {
		return nil, fmt.Errorf("find the events of late feedback: %w", err)
	}
	gone := make([]bool, len(items))
	var index []int
	var rows []lateerase.Row
	var n int
	var user, install []byte
	var hasBody bool
	if _, err := pgx.ForEachRow(found, []any{&n, &user, &install, &hasBody}, func() error {
		i := searched[n-1]
		if !hasBody && (asked[i].User && len(user) == 0 || asked[i].Install && len(install) == 0) {
			gone[i] = true
		}
		index = append(index, i)
		rows = append(rows, lateerase.Row{Site: items[i].SiteID, Received: items[i].At, User: slices.Clone(user), Install: slices.Clone(install)})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("find the events of late feedback: %w", err)
	}
	erased, err := lateerase.Find(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	for i, by := range erased {
		if by.Content() {
			gone[index[i]] = true
		}
	}
	return without(items, gone), nil
}

// Write stores reports of sites that still exist. A report is linked to the
// issue of its event when that event is known; otherwise Run links it once the
// event is stored.
func (w *FeedbackWriter) Write(ctx context.Context, items []FeedbackItem) error {
	return w.write(ctx, ctx, items)
}

// write is Write. work ends later than ctx, see dbretry.Once.
func (w *FeedbackWriter) write(ctx, work context.Context, items []FeedbackItem) error {
	var waiting []waitingFeedback
	err := dbretry.Once{Pool: w.pool, Options: lateerase.TxOptions, What: "app feedback"}.Do(ctx, work, func(ctx context.Context, tx pgx.Tx) (stored *dbretry.Sample, err error) {
		waiting, stored, err = insertFeedback(ctx, tx, items)
		return stored, err
	})
	if err != nil {
		return err
	}
	w.wait(waiting)
	return nil
}

// insertFeedback returns the reports that still look for their event, and one that it stored.
func insertFeedback(ctx context.Context, tx pgx.Tx, items []FeedbackItem) (waiting []waitingFeedback, stored *dbretry.Sample, err error) {
	if err := lateerase.Lock(ctx, tx); err != nil {
		return nil, nil, err
	}
	if items, err = withoutErased(ctx, tx, items); err != nil {
		return nil, nil, err
	}
	for _, it := range items {
		// The primary key of the event's body finds the event. app_events has no
		// index on event_id: an unknown one would read two days of the project's
		// events. An event without a stored body is not found, as in linkWaiting,
		// which also explains the order of the tables.
		var eventID any
		if it.EventID != "" {
			eventID = it.EventID
		}
		var url any
		if it.URL != "" {
			url = it.URL
		}
		wf := newWaiting(it, 0)
		var linked bool
		err := tx.QueryRow(ctx, `
insert into app_feedback (site_id, issue_id, event_id, at, name, email_hash, message, url, user_hash)
select s.id, about.issue_id, $2, $3, null, $4, $5, $6, coalesce($7, about.user_hash)
from sites s
left join lateral (
  select e.issue_id, e.user_hash from app_events e join app_event_bodies b on b.site_id = e.site_id and b.ts = e.ts and b.event_id = e.event_id
  where b.site_id = s.id and b.event_id = $2 and b.ts >= $3::timestamptz - interval '48 hours' limit 1
) about on true
where s.id = $1 and s.deleted_at is null
returning id, issue_id is not null`, it.SiteID, eventID, it.At, it.EmailHash, it.Message, url, it.UserHash).Scan(&wf.id, &linked)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // the site is gone
		}
		if err != nil {
			return nil, nil, fmt.Errorf("insert feedback: %w", err)
		}
		stored = &dbretry.Sample{SQL: `select exists(select 1 from app_feedback where id=$1 and site_id=$2 and at=$3)`, Args: []any{wf.id, it.SiteID, it.At}}
		if !linked && it.EventID != "" {
			waiting = append(waiting, wf)
		}
	}
	return waiting, stored, nil
}
