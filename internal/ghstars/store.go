// Package ghstars records the star history of the GitHub repositories an
// organization tracks, visible to that organization's members only: a webhook for live stars and unstars, a
// daily reconcile that repairs missed deliveries, and aggregate queries.
package ghstars

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/localday"
)

// Event sources and actions as stored in github_star_events.
const (
	ActionStarred   = "starred"
	ActionUnstarred = "unstarred"

	SourceWebhook   = "webhook"
	SourceBackfill  = "backfill"
	SourceReconcile = "reconcile"
)

const (
	// KeepWatchers leaves the stored watcher count unchanged when passed as Counts.Watchers.
	KeepWatchers = -1

	maxHourBuckets  = 24 * 31
	maxDayBuckets   = 366 * 5
	maxMonthBuckets = 12 * 20
	maxEventsLimit  = 200
	maxLabelLength  = 200
)

var (
	// ErrNotFound reports a missing annotation.
	ErrNotFound = errors.New("ghstars: not found")
	// ErrInvalid reports a bad argument such as an empty label or an oversized range.
	ErrInvalid = errors.New("ghstars: invalid argument")
)

// Counts are the repository counters reported by GitHub.
type Counts struct {
	Stars      int `json:"stars"`
	Forks      int `json:"forks"`
	Watchers   int `json:"watchers"`
	OpenIssues int `json:"open_issues"`
	// Language is the primary language GitHub reports; it is not a counter and is not stored with them.
	Language string `json:"-"`
}

// Event is one star or unstar by one user.
type Event struct {
	ID         int64     `json:"id"`
	DeliveryID string    `json:"-"`
	UserID     int64     `json:"user_id"`
	Login      string    `json:"login"`
	Action     string    `json:"action"`
	OccurredAt time.Time `json:"occurred_at"`
	Source     string    `json:"source"`
}

// Summary is the live state plus the recent net change.
type Summary struct {
	Counts
	UpdatedAt *time.Time `json:"updated_at"`
	Net24h    int        `json:"net_24h"`
	Net7d     int        `json:"net_7d"`
	// Recorded is how many current stargazers the history holds; below Stars
	// while a large repository's history import is still running.
	Recorded int `json:"recorded"`
}

// Point is one chart bucket. Bucket is the start of the bucket in the store's time zone.
type Point struct {
	Bucket     time.Time `json:"bucket"`
	Gained     int       `json:"gained"`
	Lost       int       `json:"lost"`
	Net        int       `json:"net"`
	Cumulative int       `json:"cumulative"`
}

// Annotation is a manual marker on the chart.
type Annotation struct {
	ID        int64     `json:"id"`
	At        time.Time `json:"at"`
	Label     string    `json:"label"`
	CreatedBy *int64    `json:"created_by"`
}

// Store reads and writes the star tables for one tracked repository.
type Store struct {
	pool   *pgxpool.Pool
	repoID int64
	repo   string
	loc    *time.Location
}

// NewStore returns a store for the tracked repository with row id repoID and
// name repo (owner/name). Every query is keyed by repoID, so two organizations
// tracking the same GitHub repository never see each other's data. Aggregates
// are bucketed in loc.
func NewStore(pool *pgxpool.Pool, repoID int64, repo string, loc *time.Location) *Store {
	if loc == nil {
		loc = time.UTC
	}
	return &Store{pool: pool, repoID: repoID, repo: repo, loc: loc}
}

// Repo returns the tracked repository.
func (s *Store) Repo() string { return s.repo }

// RecordEvent stores a webhook event and updates the live counters in one
// transaction. It reports false, writing nothing, when the delivery id was
// already recorded.
func (s *Store) RecordEvent(ctx context.Context, e Event, counts Counts, now time.Time) (bool, error) {
	var recorded bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var erased bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from github_star_erasures where repo_id=$1 and user_id=$2)`, s.repoID, e.UserID).Scan(&erased); err != nil {
			return fmt.Errorf("check star erasure: %w", err)
		}
		if erased {
			// Nothing is stored for an erased user, but the counters GitHub reports stay current.
			return saveState(ctx, tx, s.repoID, counts, now)
		}
		tag, err := tx.Exec(ctx, `
			insert into github_star_events(delivery_id,repo_id,user_id,login,action,occurred_at,source)
			values (nullif($1,''),$2,$3,$4,$5,$6,$7)
			on conflict (repo_id, delivery_id) do nothing`,
			e.DeliveryID, s.repoID, e.UserID, e.Login, e.Action, e.OccurredAt, e.Source)
		if err != nil {
			return fmt.Errorf("insert star event: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		recorded = true
		return saveState(ctx, tx, s.repoID, counts, now)
	})
	return recorded, err
}

// InsertEvents bulk-inserts events without delivery ids (backfill and reconcile),
// skipping users whose history was erased.
func (s *Store) InsertEvents(ctx context.Context, events []Event) error {
	return s.insertEvents(ctx, s.pool, events)
}

type copier interface {
	CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, rows pgx.CopyFromSource) (int64, error)
}

func (s *Store) insertEvents(ctx context.Context, db copier, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	erased, err := s.erasedUsers(ctx)
	if err != nil {
		return err
	}
	rows := make([][]any, 0, len(events))
	for _, e := range events {
		if !erased[e.UserID] {
			rows = append(rows, []any{s.repoID, e.UserID, e.Login, e.Action, e.OccurredAt, e.Source})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	_, err = db.CopyFrom(ctx, pgx.Identifier{"github_star_events"},
		[]string{"repo_id", "user_id", "login", "action", "occurred_at", "source"}, pgx.CopyFromRows(rows))
	if err != nil {
		return fmt.Errorf("copy star events: %w", err)
	}
	return nil
}

// ImportPage records one page of a resumable import and the cursor to resume
// from in one transaction. complete marks the import finished and clears the
// cursor.
func (s *Store) ImportPage(ctx context.Context, events []Event, cursor string, complete bool) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := s.insertEvents(ctx, tx, events); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update github_star_repos set backfill_cursor=case when $3 then null else nullif($2,'') end, backfill_complete=$3 where id=$1`, s.repoID, cursor, complete)
		if err != nil {
			return fmt.Errorf("save import cursor: %w", err)
		}
		return nil
	})
}

// MarkBackfillComplete records that the whole history is on record.
func (s *Store) MarkBackfillComplete(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `update github_star_repos set backfill_complete=true, backfill_cursor=null where id=$1`, s.repoID)
	return err
}

func (s *Store) erasedUsers(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.pool.Query(ctx, `select user_id from github_star_erasures where repo_id=$1`, s.repoID)
	if err != nil {
		return nil, fmt.Errorf("query star erasures: %w", err)
	}
	defer rows.Close()
	erased := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		erased[id] = true
	}
	return erased, rows.Err()
}

// SaveState sets the live counters.
func (s *Store) SaveState(ctx context.Context, counts Counts, now time.Time) error {
	return saveState(ctx, s.pool, s.repoID, counts, now)
}

type dbExec interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

func saveState(ctx context.Context, db dbExec, repoID int64, c Counts, now time.Time) error {
	_, err := db.Exec(ctx, `
		insert into github_star_state(repo_id,stars,forks,watchers,open_issues,updated_at)
		values ($1,$2,$3,greatest($4::int,0),$5,$6)
		on conflict (repo_id) do update set stars=excluded.stars, forks=excluded.forks,
			watchers=case when $4::int < 0 then github_star_state.watchers else $4::int end,
			open_issues=excluded.open_issues, updated_at=excluded.updated_at`,
		repoID, c.Stars, c.Forks, c.Watchers, c.OpenIssues, now)
	if err != nil {
		return fmt.Errorf("save star state: %w", err)
	}
	return nil
}

// SaveSnapshot upserts the snapshot for a calendar day.
func (s *Store) SaveSnapshot(ctx context.Context, day time.Time, c Counts) error {
	_, err := s.pool.Exec(ctx, `
		insert into github_star_snapshots(repo_id,day,stars,forks,watchers,open_issues)
		values ($1,$2::date,$3,$4,$5,$6)
		on conflict (repo_id,day) do update set stars=excluded.stars, forks=excluded.forks,
			watchers=excluded.watchers, open_issues=excluded.open_issues`,
		s.repoID, day.Format(time.DateOnly), c.Stars, c.Forks, c.Watchers, c.OpenIssues)
	if err != nil {
		return fmt.Errorf("save star snapshot: %w", err)
	}
	return nil
}

// SaveVerified records the star count GitHub itself reported to a scheduled or
// manual sync. It is the only value the public counter serves.
func (s *Store) SaveVerified(ctx context.Context, stars int, now time.Time) error {
	_, err := s.pool.Exec(ctx, `update github_star_repos set verified_stars=$2, verified_at=$3 where id=$1`, s.repoID, stars, now)
	if err != nil {
		return fmt.Errorf("save verified star count: %w", err)
	}
	return nil
}

// Stars returns the stored live star count and whether a state row exists.
func (s *Store) Stars(ctx context.Context) (int, bool, error) {
	var stars int
	err := s.pool.QueryRow(ctx, `select stars from github_star_state where repo_id=$1`, s.repoID).Scan(&stars)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return stars, err == nil, err
}

// EventCount returns how many events are stored.
func (s *Store) EventCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `select count(*) from github_star_events where repo_id=$1`, s.repoID).Scan(&n)
	return n, err
}

// CurrentStargazers returns user id to login for every user whose latest event is a star.
// StarredCount is len(CurrentStargazers) counted in SQL, for callers that only
// need the number (the summary is polled while a page is open).
func (s *Store) StarredCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `
		select count(*) from (
			select distinct on (user_id) action
			from github_star_events where repo_id=$1
			order by user_id, occurred_at desc, id desc) latest
		where action='starred'`, s.repoID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count current stargazers: %w", err)
	}
	return n, nil
}

func (s *Store) CurrentStargazers(ctx context.Context) (map[int64]string, error) {
	rows, err := s.pool.Query(ctx, `
		select user_id, login from (
			select distinct on (user_id) user_id, login, action
			from github_star_events where repo_id=$1
			order by user_id, occurred_at desc, id desc) latest
		where action='starred'`, s.repoID)
	if err != nil {
		return nil, fmt.Errorf("query current stargazers: %w", err)
	}
	defer rows.Close()
	current := make(map[int64]string)
	for rows.Next() {
		var id int64
		var login string
		if err := rows.Scan(&id, &login); err != nil {
			return nil, err
		}
		current[id] = login
	}
	return current, rows.Err()
}

// Summary returns the live counters and the net change over the last 24 hours and 7 days.
func (s *Store) Summary(ctx context.Context, now time.Time) (Summary, error) {
	var out Summary
	var updated *time.Time
	err := s.pool.QueryRow(ctx, `select stars,forks,watchers,open_issues,updated_at from github_star_state where repo_id=$1`, s.repoID).
		Scan(&out.Stars, &out.Forks, &out.Watchers, &out.OpenIssues, &updated)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Summary{}, fmt.Errorf("read star state: %w", err)
	}
	out.UpdatedAt = updated
	err = s.pool.QueryRow(ctx, `
		select coalesce(sum(case action when 'starred' then 1 else -1 end) filter (where occurred_at > $2),0),
		       coalesce(sum(case action when 'starred' then 1 else -1 end),0)
		from github_star_events where repo_id=$1 and occurred_at > $3 and occurred_at <= $4`,
		s.repoID, now.Add(-24*time.Hour), now.Add(-7*24*time.Hour), now).Scan(&out.Net24h, &out.Net7d)
	if err != nil {
		return Summary{}, fmt.Errorf("read star change: %w", err)
	}
	if out.Recorded, err = s.StarredCount(ctx); err != nil {
		return Summary{}, err
	}
	return out, nil
}

const seriesSQL = `
select g.bucket, coalesce(c.gained,0), coalesce(c.lost,0)
from generate_series(
        date_trunc($1::text, $2::timestamptz at time zone $3::text),
        date_trunc($1::text, ($4::timestamptz - interval '1 microsecond') at time zone $3::text),
        $5::interval) as g(bucket)
left join (
    select date_trunc($1::text, occurred_at at time zone $3::text) as bucket,
           count(*) filter (where action='starred') as gained,
           count(*) filter (where action='unstarred') as lost
    from github_star_events
    where repo_id=$6 and occurred_at >= $2 and occurred_at < $4
    group by 1) c using (bucket)
order by g.bucket`

// Series returns gained, lost, net and cumulative stars per bucket for
// [from, to), bucketed in the store's time zone. granularity is "hour", "day" or "month" (calendar months).
// Buckets are local wall-clock hours or days. An hour that the clock repeats is one
// bucket from the start of its first pass; one that it skips has no bucket.
func (s *Store) Series(ctx context.Context, granularity string, from, to time.Time) ([]Point, error) {
	step, limit := "", 0
	switch granularity {
	case "hour":
		step, limit = "1 hour", maxHourBuckets
	case "day":
		step, limit = "1 day", maxDayBuckets
	case "month":
		step, limit = "1 month", maxMonthBuckets
	default:
		return nil, fmt.Errorf("%w: granularity must be hour, day or month", ErrInvalid)
	}
	if !to.After(from) {
		return nil, fmt.Errorf("%w: to must be after from", ErrInvalid)
	}
	approx := int(to.Sub(from)/time.Hour) + 2
	switch granularity {
	case "day":
		approx = approx/24 + 2
	case "month":
		approx = approx/(24*28) + 2
	}
	if approx > limit {
		return nil, fmt.Errorf("%w: range is too long for %s buckets", ErrInvalid, granularity)
	}
	var baseline int
	err := s.pool.QueryRow(ctx, `
		select coalesce(sum(case action when 'starred' then 1 else -1 end),0)
		from github_star_events where repo_id=$1 and occurred_at < $2`, s.repoID, from).Scan(&baseline)
	if err != nil {
		return nil, fmt.Errorf("read star baseline: %w", err)
	}
	rows, err := s.pool.Query(ctx, seriesSQL, granularity, from, s.loc.String(), to, step, s.repoID)
	if err != nil {
		return nil, fmt.Errorf("query star series: %w", err)
	}
	defer rows.Close()
	points := []Point{}
	cumulative := baseline
	for rows.Next() {
		var local time.Time
		var p Point
		if err := rows.Scan(&local, &p.Gained, &p.Lost); err != nil {
			return nil, err
		}
		if granularity == "hour" {
			p.Bucket = localday.Hour(local, s.loc)
			if p.Bucket.Hour() != local.Hour() {
				continue // the clock skips this hour, so nothing happened in it
			}
		} else {
			p.Bucket = localday.Start(local, s.loc)
		}
		p.Net = p.Gained - p.Lost
		cumulative += p.Net
		p.Cumulative = cumulative
		points = append(points, p)
	}
	return points, rows.Err()
}

// Events returns the user-attributed log, newest first. cursor is empty for the
// first page; the returned next cursor is empty on the last page.
func (s *Store) Events(ctx context.Context, cursor string, limit int) ([]Event, string, error) {
	if limit < 1 || limit > maxEventsLimit {
		return nil, "", fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalid, maxEventsLimit)
	}
	var at time.Time
	var id int64
	if cursor == "" {
		at, id = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), 1<<62
	} else {
		micros, rest, ok := strings.Cut(cursor, "_")
		m, err1 := strconv.ParseInt(micros, 10, 64)
		i, err2 := strconv.ParseInt(rest, 10, 64)
		if !ok || err1 != nil || err2 != nil {
			return nil, "", fmt.Errorf("%w: cursor is malformed", ErrInvalid)
		}
		at, id = time.UnixMicro(m), i
	}
	rows, err := s.pool.Query(ctx, `
		select id,user_id,login,action,occurred_at,source from github_star_events
		where repo_id=$1 and (occurred_at,id) < ($2,$3)
		order by occurred_at desc, id desc limit $4`, s.repoID, at, id, limit+1)
	if err != nil {
		return nil, "", fmt.Errorf("query star events: %w", err)
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.UserID, &e.Login, &e.Action, &e.OccurredAt, &e.Source); err != nil {
			return nil, "", err
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(events) > limit {
		events = events[:limit]
		last := events[limit-1]
		next = strconv.FormatInt(last.OccurredAt.UnixMicro(), 10) + "_" + strconv.FormatInt(last.ID, 10)
	}
	return events, next, nil
}

// Annotations lists the chart markers, oldest first.
func (s *Store) Annotations(ctx context.Context) ([]Annotation, error) {
	rows, err := s.pool.Query(ctx, `select id,at,label,created_by from github_star_annotations where repo_id=$1 order by at, id`, s.repoID)
	if err != nil {
		return nil, fmt.Errorf("query star annotations: %w", err)
	}
	defer rows.Close()
	items := []Annotation{}
	for rows.Next() {
		var a Annotation
		if err := rows.Scan(&a.ID, &a.At, &a.Label, &a.CreatedBy); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

// AddAnnotation stores a marker.
func (s *Store) AddAnnotation(ctx context.Context, at time.Time, label string, createdBy int64) (Annotation, error) {
	label = strings.TrimSpace(label)
	if n := len([]rune(label)); n < 1 || n > maxLabelLength {
		return Annotation{}, fmt.Errorf("%w: label must be 1 to %d characters", ErrInvalid, maxLabelLength)
	}
	a := Annotation{At: at, Label: label}
	err := s.pool.QueryRow(ctx, `
		insert into github_star_annotations(repo_id,at,label,created_by) values ($1,$2,$3,nullif($4,0))
		returning id, created_by`, s.repoID, at, label, createdBy).Scan(&a.ID, &a.CreatedBy)
	if err != nil {
		return Annotation{}, fmt.Errorf("insert star annotation: %w", err)
	}
	return a, nil
}

// DeleteAnnotation removes a marker.
func (s *Store) DeleteAnnotation(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `delete from github_star_annotations where repo_id=$1 and id=$2`, s.repoID, id)
	if err != nil {
		return fmt.Errorf("delete star annotation: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// EraseUser deletes every event of a login (privacy erasure) and records the
// numeric user ids in a tombstone, in the same transaction, so later webhooks,
// reconciles and backfills skip them. The audit entry records the count but not
// the login. Snapshots and the live counters are left as they are.
func (s *Store) EraseUser(ctx context.Context, login string, actorID int64) (int64, error) {
	var deleted int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into github_star_erasures(repo_id,user_id)
			select distinct repo_id, user_id from github_star_events where repo_id=$1 and lower(login)=lower($2)
			on conflict do nothing`, s.repoID, login); err != nil {
			return fmt.Errorf("tombstone star user: %w", err)
		}
		tag, err := tx.Exec(ctx, `delete from github_star_events where repo_id=$1 and lower(login)=lower($2)`, s.repoID, login)
		if err != nil {
			return fmt.Errorf("erase star events: %w", err)
		}
		deleted = tag.RowsAffected()
		_, err = tx.Exec(ctx, `
			insert into audit_log(org_id,actor_user_id,action,target_type,target_id,metadata)
			select org_id,nullif($1::bigint,0),'github_stars.user_erased','github_star_repo',id,jsonb_build_object('events',$2::bigint)
			from github_star_repos where id=$3`,
			actorID, deleted, s.repoID)
		if err != nil {
			return fmt.Errorf("audit star erasure: %w", err)
		}
		return nil
	})
	return deleted, err
}

// Location returns the time zone aggregates are bucketed in.
func (s *Store) Location() *time.Location { return s.loc }

// FirstActivity returns the earliest star event or daily snapshot on record, so
// a default chart range does not start before the repository has any history.
func (s *Store) FirstActivity(ctx context.Context) (time.Time, bool, error) {
	var first, day *time.Time
	err := s.pool.QueryRow(ctx, `
		select (select min(occurred_at) from github_star_events where repo_id=$1),
			(select min(day) from github_star_snapshots where repo_id=$1)`,
		s.repoID).Scan(&first, &day)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read first star activity: %w", err)
	}
	if day != nil {
		if start := localday.Start(*day, s.loc); first == nil || start.Before(*first) {
			first = &start
		}
	}
	if first == nil {
		return time.Time{}, false, nil
	}
	return *first, true, nil
}
