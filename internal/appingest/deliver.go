package appingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/dropstats"
)

// How the writer keeps accepted events while the database is away: it tries a
// batch again, with growing pauses, until it is stored. The events stay in their
// places of the intake meanwhile, so a long outage fills the queue and the front
// doors refuse new events instead of accepting ones that would be lost.
const (
	firstPause    = 100 * time.Millisecond
	longestPause  = 5 * time.Second
	firstAttempt  = 15 * time.Second
	longestTry    = 2 * time.Minute // a slow database gets more time per attempt
	retryLogEvery = time.Minute
)

// Run flushes on batch size and on an interval until ctx ends, then stores what
// is left. It returns within the shutdown limit; events it could not store by
// then are lost, counted and logged.
func (w *Writer) Run(ctx context.Context) error {
	// work outlives ctx by the shutdown limit, so a write under way at shutdown
	// is not cut short.
	work, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() {
		w.in.close()
		time.AfterFunc(w.shutdownLimit, stop)
	})()

	ticker := time.NewTicker(w.flushEvery)
	defer ticker.Stop()
	var batch []Queued // grows with traffic, up to batchSize
	stopping := false
	for work.Err() == nil {
		select {
		case q := <-w.in.ch:
			if batch = append(batch, q); len(batch) < w.batchSize {
				continue
			}
		case <-ticker.C:
		case <-w.waiting.due():
			batch = w.fill(batch) // new events go first
		case <-ctx.Done():
			w.in.close()
			if !stopping { // try at once, there is little time left
				stopping = true
				w.waiting.next, w.waiting.pause = time.Time{}, firstPause
			}
			if batch = w.fill(batch); len(batch) > 0 {
				break
			}
			if w.waiting.count == 0 {
				stop() // everything is written
				break
			}
			sleep(work, time.Until(w.waiting.next))
		}
		if len(batch) == 0 {
			batch = nil // a quiet interval: give a burst's buffer back
		} else {
			left := w.deliver(ctx, work, batch)
			clear(batch)                       // do not keep written events alive
			batch = append(batch[:0], left...) // some are left only when work ended
		}
		w.retryWaiting(work)
		w.reviewHold()
	}
	w.reportAbandoned(append(batch, w.waiting.takeAll()...))
	return nil
}

// reportAbandoned gives up on batch and the rest of the queue at the end of the
// shutdown, and says how many events that were.
func (w *Writer) reportAbandoned(batch []Queued) {
	lost := 0
	for batch = w.fill(batch); len(batch) > 0; batch = w.fill(nil) {
		lost += len(batch)
		w.in.lose(batch, dropstats.AppRateLimited)
		w.in.settle(len(batch))
	}
	if lost > 0 || w.unclear > 0 {
		slog.Error("app event writer stopped before everything was stored", "lost", lost, "unclear", w.unclear)
	}
}

// fill tops batch up with queued events, without waiting for any.
func (w *Writer) fill(batch []Queued) []Queued {
	for len(batch) < w.batchSize {
		select {
		case q := <-w.in.ch:
			batch = append(batch, q)
		default:
			return batch
		}
	}
	return batch
}

// sleep waits for d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

// deliver tries a batch until every event is stored, refused for good or put
// among the waiting ones. It returns events only when work ends first.
func (w *Writer) deliver(ctx, work context.Context, batch []Queued) []Queued {
	pause, limit := firstPause, w.attemptLimit
	stopping := ctx.Done()
	var since, logged time.Time
	for {
		left, err := w.store(work, limit, batch)
		if len(left) == 0 {
			if !since.IsZero() {
				slog.Info("app events are stored again", "after", time.Since(since).Round(time.Millisecond))
			}
			return nil
		}
		if len(left) < len(batch) {
			pause = firstPause // some were stored, so go on with the rest
		}
		batch = left
		if work.Err() != nil {
			return batch
		}
		now := time.Now()
		if since.IsZero() {
			since = now
		}
		if now.Sub(logged) >= retryLogEvery {
			logged = now
			slog.Warn("app event write failed, the events are kept and tried again",
				"events", len(batch), "waiting", w.in.places.Load(), "error", describe(err))
		}
		if errors.Is(err, context.DeadlineExceeded) {
			limit = min(limit*2, longestTry)
		}
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
			pause = min(pause*2, longestPause)
		case <-stopping: // try at once, there is little time left
			stopping, pause = nil, firstPause
		case <-work.Done():
		}
		timer.Stop()
		// More events in the batch also tell a bad event from a database that
		// refuses everything.
		batch = w.fill(batch)
	}
}

// maxRefused is how many refused writes one project may cause in a pass while its
// refused events are searched for. Each costs several round trips, and the events
// of all projects wait for the search. It is enough to find one bad event among
// a full batch at once.
const maxRefused = 16

// refusedPart is a part of one project's events that the database refused.
type refusedPart struct {
	events []Queued
	err    error
}

// refusedParts hands out refused parts, the projects in turns and the newest part
// of a project first: a search that ends early has then found some of the events.
type refusedParts struct {
	order  []int32
	bySite map[int32][]refusedPart
}

func (r *refusedParts) add(events []Queued, err error) {
	site := events[0].SiteID
	if len(r.bySite[site]) == 0 {
		r.order = append(r.order, site)
	}
	r.bySite[site] = append(r.bySite[site], refusedPart{events, err})
}

func (r *refusedParts) next() refusedPart {
	site := r.order[0]
	r.order = r.order[1:]
	parts := r.bySite[site]
	part := parts[len(parts)-1]
	r.bySite[site] = parts[:len(parts)-1]
	if len(parts) > 1 {
		r.order = append(r.order, site)
	}
	return part
}

// pass is the state of one call of store.
type pass struct {
	refusals map[int32]int // refused writes by project, and those of the witness for it
	healthy  bool          // the last write was of an issue and succeeded
	doubt    bool          // the database did not take the witness: it may be at fault itself
	bad      []Queued      // to be given up
	badErr   error
}

// store writes a batch. When the database refuses it for something other than
// its own state, each project's events are written on their own, so that one
// project does not hold up the others. Only then the refused parts are halved, in
// turns, until the bad events stand alone. A part that is too slow is halved at
// once. It returns the events to try again; those with an unclear error are put
// among the waiting ones instead.
//
// The search pauses for a project after maxRefused refused writes. What is not
// searched yet waits and is searched further in the next passes, between which
// the new events of all projects are written.
func (w *Writer) store(ctx context.Context, limit time.Duration, batch []Queued) ([]Queued, error) {
	parts := [][]Queued{batch}                                 // to write next, the last one first
	refused := refusedParts{bySite: map[int32][]refusedPart{}} // to be halved when parts is empty
	var unsure, unsearched, late []Queued
	var unsureErr error
	p := &pass{refusals: map[int32]int{}}
	began := time.Now()
	defer func() {
		w.giveUp(p.bad, "app events dropped, the database refuses them", p.badErr)
		// Events that are left unsure were not refused beside a comparable one
		// that was taken, so the database may refuse all of them.
		doubt := p.doubt || len(unsure) > 0
		if len(late) > 0 {
			if doubt = doubt || !w.takesErrors(ctx, limit); doubt {
				unsearched = append(unsearched, late...)
			} else {
				w.giveUp(late, "app events dropped, the database still refuses them after a long wait", unsureErr)
			}
		}
		doubt = w.wait(unsearched, unsure, unsureErr, doubt, func() bool { return !w.takesErrors(ctx, limit) })
		w.noteStored(began, doubt)
	}()
	for again := false; ; again = true {
		for len(parts)+len(refused.order) > 0 {
			if len(parts) == 0 {
				next := refused.next()
				if p.refusals[next.events[0].SiteID] < maxRefused {
					parts = halves(next.events)
					continue
				}
				unsureErr = next.err
				for _, q := range next.events {
					if w.waitedEnough(q) {
						late = append(late, q)
					} else {
						unsearched = append(unsearched, q)
					}
				}
				continue
			}
			part := parts[len(parts)-1]
			parts = parts[:len(parts)-1]
			var err error
			guilty := false
			if len(part) == 1 {
				guilty, err = w.judge(ctx, limit, part, p)
			} else {
				err = w.try(ctx, limit, part, p)
			}
			fault, slow := blame(err), tooSlow(err, limit)
			switch {
			case err == nil:
				w.in.settle(len(part))
			case errors.Is(err, errUnclear):
				w.unclear += len(part)
				w.in.settle(len(part))
			case fault == faultDatabase && !(slow && len(part) > 1):
				var left []Queued
				if !slow {
					left = append(left, part...)
				}
				for i := len(parts) - 1; i >= 0; i-- {
					left = append(left, parts[i]...)
				}
				for len(refused.order) > 0 {
					left = append(left, refused.next().events...)
				}
				if slow { // last, so that the others go before it next time
					left = append(left, part...)
				}
				return left, err
			case len(part) > 1 && slow:
				parts = append(parts, halves(part)...)
			case len(part) > 1:
				if projects := byProject(part); len(projects) > 1 {
					slices.Reverse(projects)
					parts = append(parts, projects...)
				} else {
					p.refusals[part[0].SiteID]++
					refused.add(part, err)
				}
			case guilty:
				p.bad, p.badErr = append(p.bad, part[0]), err
			case w.waitedEnough(part[0]):
				late, unsureErr = append(late, part[0]), err
			default:
				unsure, unsureErr = append(unsure, part[0]), err
			}
		}
		if again || p.doubt {
			return nil, unsureErr
		}
		// These were refused before the database took a comparable event.
		var second []Queued
		unsure = slices.DeleteFunc(unsure, func(q Queued) bool {
			if !w.comparable(q) {
				return false
			}
			second = append(second, q)
			return true
		})
		if len(second) == 0 {
			return nil, unsureErr
		}
		parts = [][]Queued{second}
	}
}

// try writes part once, and remembers an event the database took.
func (w *Writer) try(ctx context.Context, limit time.Duration, part []Queued, p *pass) error {
	err := w.attempt(ctx, limit, part)
	p.healthy = false
	if err != nil && len(part) == 1 {
		p.refusals[part[0].SiteID]++
	}
	if err == nil {
		w.storedAt = time.Now()
		w.witness = betterWitness(w.witness, part)
		if p.healthy = slices.ContainsFunc(part, hasIssue); p.healthy {
			w.issueStoredAt = w.storedAt
			p.doubt = false // it was about the witness from before
		}
	}
	return err
}

// judge writes a single event. The event is guilty if the database refuses its
// data, or refuses it for an unclear reason and takes another event right before
// and right after that.
func (w *Writer) judge(ctx context.Context, limit time.Duration, one []Queued, p *pass) (guilty bool, err error) {
	before := p.healthy
	err = w.try(ctx, limit, one, p)
	if blame(err) == faultEvent && !refusedForGood(err) {
		// The failure may come from something the writer remembered, such as a
		// partition that is gone. It forgot that, so a second try decides.
		err = w.try(ctx, limit, one, p)
	}
	if err == nil || blame(err) != faultUnsure {
		return blame(err) == faultEvent, err
	}
	if p.doubt || !w.comparable(one[0]) {
		return false, err
	}
	if !before {
		if p.doubt = !w.takesWitness(ctx, limit, one[0], p); p.doubt {
			return false, err
		}
		if err = w.try(ctx, limit, one, p); err == nil || blame(err) != faultUnsure {
			return blame(err) == faultEvent, err
		}
	}
	p.doubt = !w.takesWitness(ctx, limit, one[0], p)
	p.healthy = !p.doubt && hasIssue(*w.witness)
	return !p.doubt, err
}

// halves splits part in the order in which store takes parts, the last one first.
func halves(part []Queued) [][]Queued {
	mid := len(part) / 2
	return [][]Queued{part[mid:], part[:mid]}
}

// byProject splits part by project; projects and events keep their order.
func byProject(part []Queued) [][]Queued {
	index := map[int32]int{}
	var projects [][]Queued
	for _, q := range part {
		at, ok := index[q.SiteID]
		if !ok {
			at = len(projects)
			index[q.SiteID] = at
			projects = append(projects, nil)
		}
		projects[at] = append(projects[at], q)
	}
	return projects
}

// betterWitness prefers an event of an issue, because storing it needs more of
// the database than a session does, and then the newest one.
func betterWitness(witness *Queued, part []Queued) *Queued {
	i := slices.IndexFunc(part, hasIssue)
	if i < 0 {
		if witness != nil && hasIssue(*witness) {
			return witness
		}
		i = 0
	}
	one := part[i]
	return &one
}

func hasIssue(q Queued) bool { return q.Event.Kind != "session" && q.Event.Fingerprint != "" }

// comparable reports whether the database has taken an event that says something
// about this one: a stored session says nothing about an error.
func (w *Writer) comparable(q Queued) bool {
	return w.witness != nil && (hasIssue(*w.witness) || !hasIssue(q))
}

// takesWitness reports whether the database takes the witness at this moment.
// The witness is stored already, so its write is rolled back. It costs time like
// a refused write of the suspect, so it counts as one.
func (w *Writer) takesWitness(ctx context.Context, limit time.Duration, suspect Queued, p *pass) bool {
	p.refusals[suspect.SiteID]++
	one, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return errors.Is(w.write(one, []Queued{*w.witness}, true), errRehearsed)
}

// takesErrors reports whether the database is known to take events of an issue at
// this moment. Without such an event to try, it is not.
func (w *Writer) takesErrors(ctx context.Context, limit time.Duration) bool {
	if w.witness == nil || !hasIssue(*w.witness) {
		return false
	}
	one, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return errors.Is(w.write(one, []Queued{*w.witness}, true), errRehearsed)
}

// tooSlow reports whether an attempt ran out of time although the database was
// at work, so a smaller part may fit.
func tooSlow(err error, limit time.Duration) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "57014" && blame(err) == faultDatabase || pgErr.Code == "25P04"
	}
	return limit >= longestTry && errors.Is(err, context.DeadlineExceeded)
}

// attempt writes one part in one transaction. An error means that nothing of it
// is stored, except errUnclear.
func (w *Writer) attempt(ctx context.Context, limit time.Duration, part []Queued) error {
	one, cancel := context.WithTimeout(ctx, limit)
	err := w.flush(one, part)
	cancel()
	var unclear *unclearCommit
	if !errors.As(err, &unclear) {
		return err
	}
	stored, err := w.committed(ctx, unclear)
	switch {
	case err != nil:
		return err
	case stored:
		return nil
	default:
		return unclear.cause
	}
}

// unclearCommit is a failure after the last statement of a batch: the commit was
// sent, or was about to be, and its answer is missing.
type unclearCommit struct {
	xid    string
	sample Queued // one event of the batch
	cause  error
}

func (e *unclearCommit) Error() string {
	return "commit of app events got no answer: " + describe(e.cause)
}

// errUnclear means that the writer had to stop before it knew the outcome of a
// commit.
var errUnclear = errors.New("commit outcome unknown")

// committed asks the database what became of a commit, for as long as it takes:
// writing the batch again without knowing could store every event twice. When
// the commit never reached the database, limitSilence ends the transaction there.
func (w *Writer) committed(ctx context.Context, c *unclearCommit) (bool, error) {
	pause := firstPause
	var logged time.Time
	for {
		stored, known, err := w.askCommit(ctx, c)
		if known {
			return stored, nil
		}
		if now := time.Now(); now.Sub(logged) >= retryLogEvery {
			logged = now
			reason := "the commit is still in progress"
			if err != nil {
				reason = describe(err)
			}
			slog.Warn("app event commit got no answer, asking the database what became of it", "error", reason)
		}
		timer := time.NewTimer(pause)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false, errUnclear
		}
		pause = min(pause*2, longestPause)
	}
}

func (w *Writer) askCommit(ctx context.Context, c *unclearCommit) (stored, known bool, err error) {
	one, cancel := context.WithTimeout(ctx, firstAttempt)
	defer cancel()
	// A server process can still be busy with a commit whose client is gone.
	// After a crash the id may be one the database never recorded; it reports
	// that as an invalid parameter, and the transaction is over in any case.
	var status *string
	err = w.pool.QueryRow(one, `select pg_xact_status($1::text::xid8)`, c.xid).Scan(&status)
	var pgErr *pgconn.PgError
	if err != nil && !(errors.As(err, &pgErr) && pgErr.Code == "22023") {
		return false, false, err
	}
	if status != nil && *status == "in progress" {
		return false, false, nil
	}
	// The transaction is over, so its rows answer the question. The status alone
	// would not: after a crash another transaction can have got the same id. This
	// needs a statement of its own, with a snapshot taken after the end.
	q := c.sample
	err = w.pool.QueryRow(one, `select exists(select 1 from app_events
where site_id = $1 and ts = $2 and event_id = $3 and received_at = $4)`, q.SiteID, q.Event.TS, q.Event.ID, q.ReceivedAt).Scan(&stored)
	return stored, err == nil, err
}

type fault int

const (
	faultUnsure   fault = iota // could be the event or the database
	faultDatabase              // unreachable, busy or shutting down: nothing is wrong with the events
	faultEvent                 // the database refuses the data
)

// blame says what a failed write tells about the events in it.
func blame(err error) fault {
	// First, because it can carry a code of the database too, such as that of a
	// refused login. No event was sent yet.
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return faultDatabase
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && len(pgErr.Code) == 5 {
		switch pgErr.Code[:2] {
		case "22", "23": // bad data, broken constraint (also: the site is gone)
			return faultEvent
		case "57":
			if strings.HasPrefix(pgErr.Message, "COPY from stdin failed") {
				return faultUnsure // the client could not encode a row
			}
			return faultDatabase
		case "08", "25", "40", "53", "55", "58":
			return faultDatabase
		case "42": // a table or a right is missing; the statements never vary with an event
			return faultDatabase
		}
		return faultUnsure
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, errUnclear) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr) || pgconn.SafeToRetry(err) {
		return faultDatabase
	}
	return faultUnsure
}

// refusedForGood reports whether a refusal is about the data alone. Others can
// pass: a partition or an issue can be gone, or a row can appear, meanwhile.
func refusedForGood(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || blame(err) != faultEvent {
		return false
	}
	return pgErr.Code[:2] == "22" || pgErr.Code == "23502" || pgErr.Code == "23514" && pgErr.ConstraintName != ""
}

// describe names an error for the log. The text of an error about data can quote
// the data, so only its code or type is given.
func describe(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.TrimSpace(fmt.Sprintf("SQLSTATE %s %s %s", pgErr.Code, pgErr.TableName, pgErr.ConstraintName))
	}
	if err != nil && blame(err) == faultDatabase {
		return err.Error()
	}
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return fmt.Sprintf("%T", err)
}
