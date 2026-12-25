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
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() {
		w.close()
		time.AfterFunc(w.stopLimit, stop)
	})()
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

// withoutErased leaves out the reports of erased users, and those about their events, that
// were in the queue for so long that the erasure can have ended.
func withoutErased(ctx context.Context, tx pgx.Tx, items []FeedbackItem) ([]FeedbackItem, error) {
	var late, aboutEvents []FeedbackItem
	var rows []lateerase.Row
	kept := make([]FeedbackItem, 0, len(items))
	for _, it := range items {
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
	aboutEvents, err = withoutErasedEvents(ctx, tx, aboutEvents)
	return append(kept, aboutEvents...), err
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
	sites, ids, times := make([]int32, len(items)), make([]string, len(items)), make([]time.Time, len(items))
	for i, it := range items {
		sites[i], ids[i], times[i] = it.SiteID, it.EventID, it.At
	}
	// Their events can be on their way to the database.
	if err := lateerase.LockReports(ctx, tx, sites); err != nil {
		return nil, err
	}
	asked, err := lateerase.Asked(ctx, tx, sites, times)
	if err != nil {
		return nil, err
	}
	search := make([]bool, len(items))
	for i := range items {
		search[i] = asked[i].Content()
	}
	if !slices.Contains(search, true) {
		return items, nil
	}
	found, err := tx.Query(ctx, `
select f.n, e.user_hash, e.install_hash,
  exists(select from app_event_bodies b where b.site_id=f.site_id and b.event_id=f.event_id and b.ts=e.ts)
from unnest($1::int[],$2::text[],$3::timestamptz[],$4::bool[]) with ordinality as f(site_id,event_id,at,search,n)
join app_events e on e.site_id=f.site_id and e.event_id=f.event_id and e.ts>=f.at-interval '48 hours'
where f.search`, sites, ids, times, search)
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
		i := n - 1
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
	kept := make([]FeedbackItem, 0, len(items))
	for i, it := range items {
		if !gone[i] {
			kept = append(kept, it)
		}
	}
	return kept, nil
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
