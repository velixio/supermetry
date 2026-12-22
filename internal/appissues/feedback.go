package appissues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// FeedbackItem is one scrubbed user report. The reporter's email is only ever
// present as a keyed hash, and the name is not kept at all until the opt-in to
// keep names exists. Message is already scrubbed and clipped by the sender.
type FeedbackItem struct {
	SiteID    int32
	At        time.Time
	EventID   string // the event the report is about; "" when unknown
	EmailHash []byte
	Message   string
	URL       string
}

const (
	defaultFeedbackQueue = 1000
	feedbackBatch        = 100
	feedbackFlushEvery   = 2 * time.Second
)

// FeedbackWriter stores feedback off the request path: Add never blocks or
// reads the database, a full queue drops the report. Run flushes on a size, an
// interval and shutdown.
type FeedbackWriter struct {
	pool   *pgxpool.Pool
	ch     chan FeedbackItem
	mu     sync.RWMutex
	closed bool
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
	return &FeedbackWriter{pool: pool, ch: make(chan FeedbackItem, size)}
}

// Add queues one report; false means it was dropped.
func (w *FeedbackWriter) Add(it FeedbackItem) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed {
		return false
	}
	select {
	case w.ch <- it:
		return true
	default:
		return false
	}
}

// Run flushes until ctx ends, then drains and flushes what is left.
func (w *FeedbackWriter) Run(ctx context.Context) error {
	tick := w.tick
	if tick == nil {
		ticker := time.NewTicker(feedbackFlushEvery)
		defer ticker.Stop()
		tick = ticker.C
	}
	if err := w.loadWaiting(ctx); err != nil && ctx.Err() == nil {
		slog.Error("app feedback: load unlinked reports", "error", err)
	}
	batch := make([]FeedbackItem, 0, feedbackBatch)
	flush := func(c context.Context) {
		if len(batch) == 0 {
			return
		}
		if err := w.Write(c, batch); err != nil {
			slog.Error("app feedback write failed", "reports", len(batch), "error", err)
		}
		batch = batch[:0]
	}
	for {
		select {
		case it := <-w.ch:
			batch = append(batch, it)
			if len(batch) >= feedbackBatch {
				flush(ctx)
			}
		case now := <-tick:
			flush(ctx)
			if err := w.linkWaiting(ctx, now); err != nil && ctx.Err() == nil {
				slog.Error("app feedback: link reports", "error", err)
			}
			w.logDropped(now)
		case <-ctx.Done():
			w.mu.Lock()
			w.closed = true
			w.mu.Unlock()
			final, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for {
				select {
				case it := <-w.ch:
					batch = append(batch, it)
					continue
				default:
				}
				break
			}
			flush(final)
			return nil
		}
	}
}

// Write stores reports of sites that still exist. A report is linked to the
// issue of its event when that event is known; otherwise Run links it once the
// event is stored.
func (w *FeedbackWriter) Write(ctx context.Context, items []FeedbackItem) error {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin feedback write: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var waiting []waitingFeedback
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
		wf := waitingFeedback{site: it.SiteID, at: it.At, next: it.At}
		var linked bool
		err := tx.QueryRow(ctx, `
insert into app_feedback (site_id, issue_id, event_id, at, name, email_hash, message, url)
select s.id, (select e.issue_id from app_events e join app_event_bodies b on b.site_id = e.site_id and b.ts = e.ts and b.event_id = e.event_id
              where b.site_id = s.id and b.event_id = $2 and b.ts >= $3::timestamptz - interval '48 hours' limit 1),
       $2, $3, null, $4, $5, $6
from sites s where s.id = $1 and s.deleted_at is null
returning id, issue_id is not null`, it.SiteID, eventID, it.At, it.EmailHash, it.Message, url).Scan(&wf.id, &linked)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // the site is gone
		}
		if err != nil {
			return fmt.Errorf("insert feedback: %w", err)
		}
		if !linked && it.EventID != "" {
			waiting = append(waiting, wf)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.wait(waiting)
	return nil
}
