package appingest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/lateerase"
)

// An event can wait for the database, or for debug symbols, until after the erasure of
// its person has ended. The writer then stores what the erasure would have left: the
// event as a count, without the person and without its details.

// uncheckedError is a failed comparison with the erasures. It says nothing about the
// events, and they must not be stored without it, so they wait.
type uncheckedError struct{ err error }

func (e *uncheckedError) Error() string { return e.err.Error() }
func (e *uncheckedError) Unwrap() error { return e.err }

// errErasedFirst means that the details of erased events may be on their way to the
// database. The write is done again after them.
var errErasedFirst = errors.New("wait for the details of erased events")

// keptTags are the tags that the erasure of a website's profile leaves.
var keptTags = []string{"category", "error_code", "process"}

// withoutErased returns the events as they are to be stored. Those that arrived a short
// time ago are not compared: an erasure finds them. The details of the erased ones, which
// can be stored already, are deleted. waited is the number of these events for which the
// writer has waited, see errErasedFirst; it is updated.
func withoutErased(ctx context.Context, tx pgx.Tx, events []Queued, secrets map[int32][]byte, waited *int) ([]Queued, error) {
	var index []int
	var rows []lateerase.Row
	for i, q := range events {
		if !lateerase.Late(q.ReceivedAt) || len(q.Event.UserHash) == 0 && q.Event.InstallID == "" {
			continue
		}
		index = append(index, i)
		rows = append(rows, lateerase.Row{
			Site: q.SiteID, Received: q.ReceivedAt, User: q.Event.UserHash, Install: mac(secrets[q.SiteID], q.Event.InstallID),
			Website: q.Event.SourceSiteID, Profile: q.Event.InstallID,
		})
	}
	if len(rows) == 0 {
		return events, nil
	}
	erased, err := lateerase.Find(ctx, tx, rows)
	if err != nil {
		return nil, &uncheckedError{err}
	}
	out := append([]Queued(nil), events...) // the caller's may be written again
	var gone details
	for n, by := range erased {
		e := &out[index[n]].Event
		if by.Content() {
			gone.add(out[index[n]])
		}
		if by.User {
			e.UserHash = nil
		}
		if by.Install || by.InstallHash || by.Profile {
			e.InstallID = ""
		}
		if by.Profile {
			kept := map[string]string{}
			for _, tag := range keptTags {
				if value, ok := e.Tags[tag]; ok {
					kept[tag] = value
				}
			}
			e.Tags = kept
		}
	}
	if len(gone.ids) == 0 {
		return out, nil
	}
	if len(gone.ids) > *waited {
		*waited = len(gone.ids)
		return nil, errErasedFirst
	}
	// A report that is being stored now is deleted, or it finds the event.
	if err := lateerase.LockEvents(ctx, tx, gone.sites); err != nil {
		return nil, &uncheckedError{err}
	}
	if err := gone.delete(ctx, tx, "app_feedback", "app_event_attachments", "app_event_bodies"); err != nil {
		return nil, &uncheckedError{err}
	}
	return out, nil
}

// details are what is stored about events beside their rows.
type details struct {
	sites []int32
	ids   []string
	times []time.Time
}

func (d *details) add(q Queued) {
	d.sites, d.ids, d.times = append(d.sites, q.SiteID), append(d.ids, q.Event.ID), append(d.times, q.Event.TS)
}

// delete deletes the rows about the events from the tables. Feedback has its own time.
func (d *details) delete(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, tables ...string) error {
	if len(d.ids) == 0 {
		return nil
	}
	for _, table := range tables {
		sameTime := " and c.ts=e.ts"
		if table == "app_feedback" {
			sameTime = ""
		}
		if _, err := db.Exec(ctx, `delete from `+table+` c using unnest($1::int[],$2::text[],$3::timestamptz[]) as e(site_id,event_id,ts)
where c.site_id=e.site_id and c.event_id=e.event_id`+sameTime, d.sites, d.ids, d.times); err != nil {
			return fmt.Errorf("delete the details of events: %w", err)
		}
	}
	return nil
}

// withoutErasedBodies leaves out the bodies whose event an erasure covers, and those
// whose event has lost its user already: nothing would find such a body again.
func withoutErasedBodies(ctx context.Context, tx pgx.Tx, bodies []bodyRow) ([]bodyRow, error) {
	var index []int
	var rows []lateerase.Row
	var sites []int32
	var ids []string
	var times []time.Time
	for i, b := range bodies {
		if !lateerase.Late(b.received) || len(b.user) == 0 && b.installID == "" {
			continue
		}
		index = append(index, i)
		rows = append(rows, lateerase.Row{Site: b.siteID, Received: b.received, User: b.user, InstallID: b.installID})
		sites, ids, times = append(sites, b.siteID), append(ids, b.eventID), append(times, b.ts)
	}
	if len(rows) == 0 {
		return bodies, nil
	}
	erased, err := lateerase.Find(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	left := map[int]bool{}
	for n, by := range erased {
		if by.Content() {
			left[index[n]] = true
		}
	}
	found, err := tx.Query(ctx, `select b.n from unnest($1::int[],$2::text[],$3::timestamptz[]) with ordinality as b(site_id,event_id,ts,n)
join app_events e on e.site_id=b.site_id and e.ts=b.ts and e.event_id=b.event_id where e.user_hash is null`, sites, ids, times)
	if err != nil {
		return nil, fmt.Errorf("find the events of late bodies: %w", err)
	}
	var n int
	if _, err := pgx.ForEachRow(found, []any{&n}, func() error {
		if len(rows[n-1].User) > 0 {
			left[index[n-1]] = true
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("find the events of late bodies: %w", err)
	}
	kept := make([]bodyRow, 0, len(bodies)-len(left))
	for i, b := range bodies {
		if !left[i] {
			kept = append(kept, b)
		}
	}
	return kept, nil
}
