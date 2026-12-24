package query

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/querylimit"
	"supermetry/internal/sites"
)

// checkRawStart refuses a range that starts before boundary, the first civil
// date with complete raw data; a zero boundary allows every range.
func checkRawStart(from, boundary time.Time) error {
	if boundary.IsZero() || !civilDate(from).Before(boundary) {
		return nil
	}
	return &api.RawRangeError{AvailableFrom: boundary}
}

// rawStart is the boundary a range starting at from has to respect. It is zero
// when no visit of the range has lost its raw rows.
func (e *Engine) rawStart(ctx context.Context, site sites.Site, from time.Time) (time.Time, error) {
	coverage, err := e.rawCoverage(ctx, site)
	if err != nil {
		return time.Time{}, err
	}
	if !civilDate(from).Before(coverage.availableFrom) {
		return time.Time{}, nil
	}
	return coverage.availableFrom, nil
}

// requireRawRange is the check of the reports that read only raw data.
func (e *Engine) requireRawRange(ctx context.Context, site sites.Site, from time.Time) error {
	boundary, err := e.rawStart(ctx, site, from)
	if err != nil {
		return err
	}
	return checkRawStart(from, boundary)
}

// rawClasses lists the retention classes that hold raw rows of the site. Rows
// keep the class they were written with, so after the site's retention changes
// the days before the change stay under the old class. Only classes in use are
// listed: naming all five would make a year-long report open five times as many
// partitions. It may read the database, so do not call it inside another read.
func (e *Engine) rawClasses(ctx context.Context, site sites.Site) ([]int16, error) {
	coverage, err := e.rawCoverage(ctx, site)
	if err != nil {
		return nil, err
	}
	classes := []int16{int16(site.Retention)}
	for _, class := range coverage.classes {
		if class != int16(site.Retention) {
			classes = append(classes, class)
		}
	}
	return classes, nil
}

// rawCoverage says which raw rows of a site are left.
type rawCoverage struct {
	// availableFrom is the civil date after the last one with a closed visit
	// whose raw rows are gone. It is zero when none is missing.
	availableFrom time.Time
	classes       []int16
}

// rawCoverageTTL bounds how long another process's changes to closed visits
// stay unseen. Dropped partitions are noticed within rawPartitionsTTL.
const (
	rawCoverageTTL   = 10 * time.Minute
	rawPartitionsTTL = closeMetadataTTL
)

type rawCoverageEntry struct {
	value      rawCoverage
	partitions uint64
	expiresAt  time.Time
}

type rawCoverageMemo struct {
	mu         sync.Mutex
	sites      map[int32]rawCoverageEntry
	generation map[int32]uint64
	partitions *rawPartitions
	flights    querylimit.Flights
}

func newRawCoverageMemo() *rawCoverageMemo {
	return &rawCoverageMemo{sites: make(map[int32]rawCoverageEntry), generation: make(map[int32]uint64)}
}

func (m *rawCoverageMemo) invalidate(siteID int32) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.generation[siteID]++
	delete(m.sites, siteID)
	m.mu.Unlock()
}

// rawCoverage returns the cached coverage of the site, or looks it up once for
// all requests that wait for it.
func (e *Engine) rawCoverage(ctx context.Context, site sites.Site) (rawCoverage, error) {
	memo := e.rawMemo
	if memo == nil {
		memo = newRawCoverageMemo()
	}
	partitions, err := await(ctx, e, &memo.flights, "partitions", func(ctx context.Context) (*rawPartitions, error) {
		return e.currentRawPartitions(ctx, memo)
	})
	if err != nil {
		return rawCoverage{}, fmt.Errorf("find raw partitions: %w", err)
	}
	memo.mu.Lock()
	generation := memo.generation[site.ID]
	memo.mu.Unlock()
	// With the generation in the key, nobody joins a load from before a change.
	key := fmt.Sprintf("%d/%d", site.ID, generation)
	coverage, err := await(ctx, e, &memo.flights, key, func(ctx context.Context) (rawCoverage, error) {
		memo.mu.Lock()
		entry, ok := memo.sites[site.ID]
		memo.mu.Unlock()
		if ok && entry.partitions == partitions.fingerprint && time.Now().Before(entry.expiresAt) {
			return entry.value, nil
		}
		loaded, err := e.loadRawCoverage(ctx, site, partitions)
		if err != nil {
			return rawCoverage{}, err
		}
		memo.mu.Lock()
		if memo.generation[site.ID] == generation {
			memo.sites[site.ID] = rawCoverageEntry{value: loaded, partitions: partitions.fingerprint, expiresAt: time.Now().Add(rawCoverageTTL)}
		}
		memo.mu.Unlock()
		return loaded, nil
	})
	if err != nil {
		return rawCoverage{}, fmt.Errorf("find first day with raw data: %w", err)
	}
	return coverage, nil
}

// await runs load once for all callers with the same key. A caller that gives
// up does not end the work the others wait for. Each read of load takes a place
// and gives it back, and the wait for it counts for every caller's own request.
func await[T any](ctx context.Context, e *Engine, flights *querylimit.Flights, key string, load func(context.Context) (T, error)) (T, error) {
	value, err := flights.Do(ctx, e.limit, key, queryTimeout, func(ctx context.Context) (any, error) { return load(ctx) })
	if err != nil {
		var zero T
		return zero, err
	}
	return value.(T), nil
}

// rawPartitions lists the UTC days whose raw partitions exist, for the
// retention classes that expire. Retention only ever drops whole partitions, so
// a day without one of them may have lost visits. The opposite does not hold: a
// partition can have been dropped and created again, empty.
type rawPartitions struct {
	days        map[time.Time]map[int16]int // day, class, number of the two tables
	fingerprint uint64
	expiresAt   time.Time
}

func (p *rawPartitions) complete(day time.Time, class int16) bool {
	return class == int16(db.RetForever) || p.days[day][class] == 2
}

func (p *rawPartitions) classes(day time.Time) (classes []int16, all bool) {
	all = true
	for _, class := range db.RetentionClasses() {
		if p.complete(day, int16(class)) {
			classes = append(classes, int16(class))
		} else {
			all = false
		}
	}
	return classes, all
}

// readPartitions takes no place, unlike the reads of a report: it is a short
// look into the catalogue that all reports share (see await). Its wait
// for a connection still counts for the callers.
func (e *Engine) readPartitions(ctx context.Context, fn func(pgx.Tx) error) error {
	var none *querylimit.Limiter
	return none.Run(ctx, e.pool, queryTimeout, fn)
}

func (e *Engine) currentRawPartitions(ctx context.Context, memo *rawCoverageMemo) (*rawPartitions, error) {
	memo.mu.Lock()
	current := memo.partitions
	memo.mu.Unlock()
	if current != nil && time.Now().Before(current.expiresAt) {
		return current, nil
	}
	var parents []string
	for _, class := range db.RetentionClasses() {
		if class != db.RetForever {
			parents = append(parents, fmt.Sprintf("events_r%d", class), fmt.Sprintf("sessions_r%d", class))
		}
	}
	loaded := &rawPartitions{days: make(map[time.Time]map[int16]int), expiresAt: time.Now().Add(rawPartitionsTTL)}
	hash := fnv.New64a()
	if err := e.readPartitions(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select c.relname::text, c.oid from pg_inherits i join pg_class c on c.oid=i.inhrelid
			where i.inhparent in (select to_regclass(name) from unnest($1::text[]) name) and not i.inhdetachpending order by 1`, parents)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var oid uint32 // a partition created again has the same name
			if err := rows.Scan(&name, &oid); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(hash, "%s %d\n", name, oid)
			prefix, suffix, _ := strings.Cut(name, "_r")
			class, date, _ := strings.Cut(suffix, "_")
			number, classErr := strconv.ParseInt(class, 10, 16)
			day, dayErr := time.Parse("20060102", date)
			if classErr != nil || dayErr != nil {
				return fmt.Errorf("unexpected %s partition %q", prefix, name)
			}
			if loaded.days[day] == nil {
				loaded.days[day] = make(map[int16]int)
			}
			loaded.days[day][int16(number)]++
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	loaded.fingerprint = hash.Sum64()
	memo.mu.Lock()
	memo.partitions = loaded
	memo.mu.Unlock()
	return loaded, nil
}

// lookUp runs fn and goes back to a savepoint, which releases its locks. So the
// lookups of one read lock the partitions of only one class or month at a time.
func lookUp(ctx context.Context, tx pgx.Tx, fn func(pgx.Tx) error) error {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if err := fn(savepoint); err != nil {
		return err
	}
	return savepoint.Rollback(ctx)
}

// usedClasses lists the retention classes that hold raw rows of the site.
func usedClasses(ctx context.Context, tx pgx.Tx, siteID int32) ([]int16, error) {
	var classes []int16
	for _, class := range db.RetentionClasses() {
		used := false
		if err := lookUp(ctx, tx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select exists(select 1 from sessions where site_id=$1 and retention_class=$2)`, siteID, int16(class)).Scan(&used)
		}); err != nil {
			return nil, err
		}
		if used {
			classes = append(classes, int16(class))
		}
	}
	return classes, nil
}

// rawSampleDays is how many UTC days one lookup covers. The constant range
// keeps PostgreSQL from opening the raw partitions of a whole year.
const rawSampleDays = 31

func (e *Engine) loadRawCoverage(ctx context.Context, site sites.Site, partitions *rawPartitions) (rawCoverage, error) {
	metadata, err := e.closeMemo.closeMetadata(ctx, e, site.ID)
	if err != nil {
		return rawCoverage{}, err
	}
	days := e.suspectDays(metadata, partitions)
	var coverage rawCoverage
	// All lookups take one place together, so that they wait in the queue once.
	err = e.read(ctx, func(tx pgx.Tx) (err error) {
		if coverage.classes, err = usedClasses(ctx, tx, site.ID); err != nil {
			return err
		}
		lost, err := lastLostActivity(ctx, tx, site.ID, days, partitions)
		if err != nil || lost.IsZero() {
			return err
		}
		location := site.TZ
		if location == nil {
			location = time.UTC
		}
		coverage.availableFrom = civilDate(lost.In(location)).AddDate(0, 0, 1)
		return nil
	})
	if err != nil {
		return rawCoverage{}, err
	}
	return coverage, nil
}

// suspectDays lists the UTC days, newest first, whose closed visits may have lost
// their raw rows.
func (e *Engine) suspectDays(metadata closeMetadata, partitions *rawPartitions) []time.Time {
	// A closed day of the site covers parts of the UTC days around it. Whatever
	// partitions exist, a day is only trusted while no class can have expired.
	shortest := int(slices.Max(db.RetentionClasses()))
	for _, class := range db.RetentionClasses() {
		if class != db.RetForever {
			shortest = min(shortest, int(class))
		}
	}
	untouched := e.now().AddDate(0, 0, -shortest)
	candidates := make(map[time.Time]bool)
	for closed := range metadata.closed {
		for offset := -1; offset <= 1; offset++ {
			day := closed.AddDate(0, 0, offset)
			if _, all := partitions.classes(day); !all || day.Before(untouched) {
				candidates[day] = true
			}
		}
	}
	days := make([]time.Time, 0, len(candidates))
	for day := range candidates {
		days = append(days, day)
	}
	slices.SortFunc(days, func(a, b time.Time) int { return b.Compare(a) })
	return days
}

// rawSamplesSQL looks up the raw rows of the first and the last closed visit
// that started on each of the UTC days $2.
const rawSamplesSQL = `
select d.day, coalesce(raw.retention_class, -1)
from unnest($2::date[]) as d(day)
cross join lateral (
  (select started_at, session_id from sessions_closed
   where site_id=$1 and day between $3::date-1 and $4::date+1 and day between d.day-1 and d.day+1
     and started_at >= d.day::timestamp at time zone 'UTC' and started_at < (d.day+1)::timestamp at time zone 'UTC'
   order by started_at, session_id limit 1)
  union all
  (select started_at, session_id from sessions_closed
   where site_id=$1 and day between $3::date-1 and $4::date+1 and day between d.day-1 and d.day+1
     and started_at >= d.day::timestamp at time zone 'UTC' and started_at < (d.day+1)::timestamp at time zone 'UTC'
   order by started_at desc, session_id desc limit 1)
) visit
left join lateral (
  select retention_class from sessions
  where site_id=$1 and start >= $5::timestamptz and start < $6::timestamptz
    and start=visit.started_at and session_id=visit.session_id
  limit 1
) raw on true`

// lostActivitySQL finds the last activity on UTC day $2 to $3 of the closed
// visits that started then and have no raw rows in the classes $4 any more.
const lostActivitySQL = `
select max(least(c.started_at + c.duration_ms * interval '1 millisecond', $3::timestamptz - interval '1 microsecond'))
from sessions_closed c
where c.site_id=$1 and c.day between $5::date-1 and $5::date+1 and c.started_at >= $2::timestamptz and c.started_at < $3::timestamptz
  and not exists (
    select 1 from sessions s
    where s.site_id=$1 and s.retention_class=any($4) and s.start >= $2::timestamptz and s.start < $3::timestamptz
      and s.start=c.started_at and s.session_id=c.session_id)`

// lastLostActivity searches the UTC days, newest first, for closed visits
// without raw rows. Comparing every visit would cost as much as a report over
// the whole period. A dropped partition takes all visits of one retention class
// and UTC day, and the class follows the site's setting over time, so the first
// and the last visit of a day tell. Only the day found is compared in full.
func lastLostActivity(ctx context.Context, tx pgx.Tx, siteID int32, days []time.Time, partitions *rawPartitions) (time.Time, error) {
	for len(days) > 0 {
		count := 1
		for count < len(days) && days[0].Sub(days[count]) < rawSampleDays*24*time.Hour {
			count++
		}
		incomplete, err := incompleteDays(ctx, tx, siteID, days[:count], partitions)
		if err != nil {
			return time.Time{}, err
		}
		for _, day := range incomplete {
			classes, _ := partitions.classes(day)
			var lost *time.Time
			if err := lookUp(ctx, tx, func(tx pgx.Tx) error {
				return tx.QueryRow(ctx, lostActivitySQL, siteID, day, day.AddDate(0, 0, 1), classes, dateParam(day)).Scan(&lost)
			}); err != nil {
				return time.Time{}, err
			}
			if lost != nil {
				return *lost, nil
			}
		}
		days = days[count:]
	}
	return time.Time{}, nil
}

// incompleteDays lists those of the days, in their order, whose first or last
// visit has no raw rows or is of a class that can have lost some.
func incompleteDays(ctx context.Context, tx pgx.Tx, siteID int32, days []time.Time, partitions *rawPartitions) ([]time.Time, error) {
	last, first := days[0], days[len(days)-1]
	incomplete := make(map[time.Time]bool)
	err := lookUp(ctx, tx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, rawSamplesSQL, siteID, days, dateParam(first), dateParam(last), first, last.AddDate(0, 0, 1))
		if err != nil {
			return err
		}
		var day time.Time
		var class int16
		_, err = pgx.ForEachRow(rows, []any{&day, &class}, func() error {
			day = civilDate(day)
			if class < 0 || !partitions.complete(day, class) {
				incomplete[day] = true
			}
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	var found []time.Time
	for _, day := range days {
		if incomplete[day] {
			found = append(found, day)
		}
	}
	return found, nil
}
