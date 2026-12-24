package sites

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/querylimit"
	"supermetry/internal/rawclass"
)

const (
	// eventsLimit bounds the search in the raw events.
	eventsLimit = 200 * time.Millisecond
	// requestLimit bounds the searches of one request together.
	requestLimit = time.Second
	// searchAgain is how long a search without a result counts.
	searchAgain = 10 * time.Minute
)

// EventSearch is the time that one request has for the searches of all its sites. A
// search that has begun can take a little longer.
type EventSearch struct{ left time.Duration }

func NewEventSearch() *EventSearch { return &EventSearch{left: requestLimit} }

type waitingSite struct {
	pool *pgxpool.Pool
	id   int32
}

// waiting holds the sites for which a search found no event, and until when that counts.
var (
	waitingMu sync.Mutex
	waiting   = map[waitingSite]time.Time{}
)

func (s waitingSite) known(now time.Time) bool {
	waitingMu.Lock()
	defer waitingMu.Unlock()
	return now.Before(waiting[s])
}

func (s waitingSite) remember(now time.Time) {
	waitingMu.Lock()
	defer waitingMu.Unlock()
	maps.DeleteFunc(waiting, func(_ waitingSite, until time.Time) bool { return !now.Before(until) })
	waiting[s] = now.Add(searchAgain)
}

// LastEventAt reads the compact last-event projection. A missing projection
// row can only predate migration 0049 (or mean the site has never received an
// accepted event), so it is recovered once from the raw events that are left,
// also those from before a change of the retention. The visits come first: they
// have an index on the site. The table events has none, and pages ask again every
// few seconds while a site waits, so the search there ends after eventsLimit. The
// site then counts as Waiting too. A truly empty site remains absent and
// therefore Waiting. Lists of sites ask for each one, so a search without a
// result is not repeated for searchAgain. The first new event still shows at
// once: the batch writer stores its row in the transaction of the events, and
// the row is always read first. When the time of search is used up, the other sites
// of the request count as Waiting, and a later request can go on with them while the
// earlier ones are remembered.
func LastEventAt(ctx context.Context, pool *pgxpool.Pool, siteID int32, retention db.RetentionClass, search *EventSearch) (*time.Time, error) {
	var last time.Time
	err := pool.QueryRow(ctx, `select last_event_at from site_last_event where site_id=$1`, siteID).Scan(&last)
	if err == nil {
		return &last, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read site last event: %w", err)
	}

	site := waitingSite{pool, siteID}
	if search.left <= 0 || site.known(time.Now()) {
		return nil, nil
	}
	end := time.Now().Add(search.left)
	defer func() { search.left = time.Until(end) }()
	classes, err := rawclass.For(pool).Classes(ctx, siteID, retention)
	if err != nil {
		return nil, fmt.Errorf("recover site last event: %w", err)
	}
	var recovered *time.Time
	if err := pool.QueryRow(ctx, `select max(last) from sessions where site_id=$1 and retention_class=any($2)`, siteID, classes).Scan(&recovered); err != nil {
		return nil, fmt.Errorf("recover site last event from its visits: %w", err)
	}
	if recovered == nil {
		limit := min(eventsLimit, time.Until(end))
		if limit < time.Millisecond {
			return nil, nil
		}
		var complete bool
		if recovered, complete, err = lastRawEvent(ctx, pool, siteID, classes, limit); err != nil {
			return nil, fmt.Errorf("recover site last event: %w", err)
		}
		if recovered == nil {
			if complete || limit == eventsLimit {
				site.remember(time.Now())
			}
			return nil, nil
		}
	}
	if err := pool.QueryRow(ctx, `
insert into site_last_event(site_id,last_event_at) values($1,$2)
on conflict (site_id) do update set
last_event_at=greatest(site_last_event.last_event_at,excluded.last_event_at)
returning last_event_at`, siteID, *recovered).Scan(&last); err != nil {
		return nil, fmt.Errorf("store recovered site last event: %w", err)
	}
	return &last, nil
}

// lastRawEvent returns nil if there is no event, or if the search takes longer than
// limit and so is not complete.
func lastRawEvent(ctx context.Context, pool *pgxpool.Pool, siteID int32, classes []int16, limit time.Duration) (last *time.Time, complete bool, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout',$1,true)`, strconv.FormatInt(limit.Milliseconds(), 10)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select max(ts) from events where site_id=$1 and retention_class=any($2)`, siteID, classes).Scan(&last)
	})
	if ctx.Err() == nil && querylimit.IsTimeout(err) {
		return nil, false, nil
	}
	return last, err == nil, err
}
