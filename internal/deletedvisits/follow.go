// Package deletedvisits ends visits in memory when a data purge or a profile
// deletion removes their rows. A visit that stayed active would otherwise be
// stored again, with everything from before the deletion, by its next hit.
package deletedvisits

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
)

const (
	// Interval is far shorter than the two minutes between the passes of a
	// deletion: when the last pass starts, every server has ended the visits.
	Interval = 2 * time.Second
	// missedAfter is the time without a successful look after which a deletion
	// may have come and gone unseen.
	missedAfter = time.Minute
	lookTimeout = 30 * time.Second
	// again is the time between the two times that the rows of a visit are deleted
	// here. The writer can hold some that it took before the visit ended. It compares
	// rows older than a minute with the deletions itself.
	again = 2 * time.Minute
	// lockWait is how long a look waits for the job that closes days. Writers that need
	// the same lock stand in line behind it.
	lockWait = "100ms"
	// Active is how long before the request a visit may have had its last stored
	// activity and still be in the memory of a server.
	Active = 2 * time.Hour
	// ClockAhead is how far the clock of a visitor may run ahead of the server's;
	// intake corrects or refuses later times.
	ClockAhead = 5 * time.Minute
)

// Sessions is the memory of the active visits.
type Sessions interface {
	EndVisits(siteID int32, sessionIDs []int64) []int64
}

// Follower looks for visits that are being deleted. Each server runs its own,
// not as a scheduled job, because a job runs on one server only.
type Follower struct {
	invalidateSite func(int32)
	pool           *pgxpool.Pool
	sessions       Sessions
	now            func() time.Time
	lastLook       time.Time
	seen           map[request]time.Time // when the request had changed last
	left           map[int32][]leftVisit // by site, ended visits whose rows are still to be deleted
}

type leftVisit struct {
	Visit
	last time.Time // when the last delete is due
	once bool      // the first one is done
}

type request struct {
	kind int // index in requests
	id   int64
}

var errDayClosing = errors.New("a day is being closed")

const erasedVisits = "profile_erasure_sessions"

// The lists of visits, with the requests they belong to. The workers change
// updated_at after they added visits and before they are done with a pass.
// kept is how long the visits stay listed after the end.
var requests = []struct {
	name, table, visits string
	kept                time.Duration
}{
	{"data purge", "data_purge_requests", "data_purge_sessions", 48 * time.Hour},
	{"profile deletion", "profile_erasure_requests", erasedVisits, Kept},
}

func New(pool *pgxpool.Pool, sessions Sessions, invalidateSite func(int32)) *Follower {
	return &Follower{invalidateSite: invalidateSite, pool: pool, sessions: sessions, now: time.Now, seen: make(map[request]time.Time), left: make(map[int32][]leftVisit)}
}

// Run looks until ctx ends.
func (f *Follower) Run(ctx context.Context) {
	ticker := time.NewTicker(Interval)
	defer ticker.Stop()
	for {
		if err := f.Look(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "look for deleted visits failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Listed counts the visits of a request that may still be active; table is the
// one with its visits. If the last pass of a deletion adds some, no server had
// the time to end them, and another pass has to follow.
func Listed(ctx context.Context, pool *pgxpool.Pool, table string, requestID int64) (int64, error) {
	var n int64
	err := pool.QueryRow(ctx, `select count(*) from `+table+` where request_id=$1
		and last_ts > now()-$2::bigint*interval '1 second'`, requestID, int64(Active/time.Second)).Scan(&n)
	return n, err
}

// Look ends the visits of the deletions that changed since the last look. What
// this server stored of them after the deletion was finished, it deletes.
func (f *Follower) Look(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	// Without the monotonic clock, which stands still while a machine is suspended.
	started := f.now().Round(0)
	missed := started.Sub(f.lastLook) > missedAfter
	// The last pass, or a writer with rows that had to wait, can add visits.
	which := `updated_at > now()-interval '10 minutes'`
	if missed {
		which = `completed_at > now()-$1::bigint*interval '1 second'`
	}
	recent := make(map[request]time.Time)
	for kind, source := range requests {
		var args []any
		if missed {
			args = append(args, int64(source.kept/time.Second))
		}
		rows, err := f.pool.Query(ctx, `select id,updated_at from `+source.table+`
			where status in ('pending','running','settling') or status='done' and `+which, args...)
		if err != nil {
			return fmt.Errorf("find each %s: %w", source.name, err)
		}
		var changed []int64
		var id int64
		var updated time.Time
		if _, err := pgx.ForEachRow(rows, []any{&id, &updated}, func() error {
			key := request{kind: kind, id: id}
			recent[key] = updated
			if last, ok := f.seen[key]; !ok || !last.Equal(updated) {
				changed = append(changed, id)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("find each %s: %w", source.name, err)
		}
		if len(changed) == 0 {
			continue
		}
		if err := f.end(ctx, source.table, source.visits, changed, missed); err != nil {
			return fmt.Errorf("end the visits of a %s: %w", source.name, err)
		}
	}
	// The visits have ended. What follows can wait for the next look.
	f.seen, f.lastLook = recent, started
	return f.deleteLeft(ctx, started)
}

// deleteLeft deletes the rows of the ended visits that are due. They stay in the list
// if that fails, or if a day is being closed.
func (f *Follower) deleteLeft(ctx context.Context, started time.Time) error {
	for siteID, left := range f.left {
		var visits []Visit
		for _, visit := range left {
			if !visit.once || !started.Before(visit.last) {
				visits = append(visits, visit.Visit)
			}
		}
		if len(visits) == 0 {
			continue
		}
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local lock_timeout='`+lockWait+`'`); err != nil {
				return err
			}
			if err := closer.LockRollupRefresh(ctx, tx); err != nil {
				var refused *pgconn.PgError
				if errors.As(err, &refused) && refused.Code == "55P03" { // lock_not_available
					return errDayClosing
				}
				return err
			}
			if _, err := tx.Exec(ctx, `set local lock_timeout to default`); err != nil {
				return err
			}
			return DeleteRows(ctx, tx, siteID, visits)
		}); errors.Is(err, errDayClosing) {
			return nil // the lock is the same for all sites
		} else if err != nil {
			return fmt.Errorf("delete the rows of ended visits: %w", err)
		}
		if f.invalidateSite != nil {
			f.invalidateSite(siteID)
		}
		waiting := left[:0]
		for _, visit := range left {
			if started.Before(visit.last) {
				visit.once = true
				waiting = append(waiting, visit)
			}
		}
		if f.left[siteID] = waiting; len(waiting) == 0 {
			delete(f.left, siteID)
		}
	}
	return nil
}

// end ends the visits of the requests. After a pause, the last pass of a deletion
// may be over or under way, so what is stored of them is deleted here, twice.
func (f *Follower) end(ctx context.Context, table, visits string, requestIDs []int64, missed bool) error {
	rows, err := f.pool.Query(ctx, `
		select r.site_id,r.id,r.status='done',k.session_id,k.local_day,k.first_ts,k.last_ts
		from `+visits+` k join `+table+` r on r.id=k.request_id
		where k.request_id=any($1) and k.last_ts > r.created_at-$2::bigint*interval '1 second'`, requestIDs, int64(Active/time.Second))
	if err != nil {
		return err
	}
	type listed struct {
		visit    Visit
		finished bool
	}
	// Several requests can have the same visit, about different people.
	bySite := make(map[int32]map[int64][]listed)
	var siteID int32
	var requestID int64
	var found listed
	if _, err := pgx.ForEachRow(rows, []any{&siteID, &requestID, &found.finished, &found.visit.ID, &found.visit.Day, &found.visit.First, &found.visit.Last}, func() error {
		if bySite[siteID] == nil {
			bySite[siteID] = make(map[int64][]listed)
		}
		if visits == erasedVisits {
			found.visit.Erasure = requestID
		}
		bySite[siteID][found.visit.ID] = append(bySite[siteID][found.visit.ID], found)
		return nil
	}); err != nil {
		return err
	}
	for siteID, visits := range bySite {
		ids := make([]int64, 0, len(visits))
		for id := range visits {
			ids = append(ids, id)
		}
		for _, id := range f.sessions.EndVisits(siteID, ids) {
			for _, visit := range visits[id] {
				if visit.finished || missed {
					f.left[siteID] = append(f.left[siteID], leftVisit{Visit: visit.visit, last: f.now().Round(0).Add(again)})
				}
			}
		}
	}
	return nil
}
