package sitesvc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/localday"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/store"
	"supermetry/internal/querylimit"
	"supermetry/internal/realtime"
	"supermetry/internal/session"
	coresites "supermetry/internal/sites"
	"supermetry/internal/visitdays"
)

const (
	OverviewMaxLimit = 200
	overviewCacheTTL = 5 * time.Second
)

type OverviewPeriod string

const (
	Overview24Hours OverviewPeriod = "24h"
	Overview7Days   OverviewPeriod = "7d"
	Overview30Days  OverviewPeriod = "30d"
)

type OverviewOrganization struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type OverviewPoint struct {
	Start    time.Time `json:"start"`
	Visitors int64     `json:"visitors"`
}

type OverviewApp struct {
	Events  int64   `json:"events"`
	Crashes int64   `json:"crashes"`
	Series  []int64 `json:"series"`
}

type OverviewSite struct {
	retentionDays    int
	HasData          bool                    `json:"has_data"`
	App              *OverviewApp            `json:"app,omitempty"`
	ID               int32                   `json:"id"`
	OrgID            int64                   `json:"org_id"`
	PublicID         string                  `json:"public_id"`
	Slug             string                  `json:"slug"`
	Kind             string                  `json:"kind"`
	IsDemo           bool                    `json:"is_demo"`
	Name             string                  `json:"name"`
	Domain           string                  `json:"domain"`
	Timezone         string                  `json:"timezone"`
	IconURL          string                  `json:"icon_url,omitempty"`
	Organization     OverviewOrganization    `json:"organization"`
	Role             authz.Role              `json:"role"`
	CreatedAt        time.Time               `json:"created_at"`
	Visitors         int64                   `json:"visitors"`
	PreviousVisitors int64                   `json:"previous_visitors"`
	ChangePercent    *float64                `json:"change_percent"`
	Sparkline        []OverviewPoint         `json:"sparkline"`
	LiveVisitors     int                     `json:"live_visitors"`
	LastEventAt      *time.Time              `json:"last_event_at"`
	InstallStatus    coresites.InstallStatus `json:"install_status"`
	TrackingSnippet  string                  `json:"tracking_snippet"`
	Highlights       []Highlight             `json:"highlights"`
}

type overviewCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        int32     `json:"id"`
}

type overviewCacheEntry struct {
	expires time.Time
	values  map[int32]overviewFigures
}

type overviewFigures struct {
	app                OverviewApp
	stored             bool // see loadStoredData
	visitors, previous int64
	points             []OverviewPoint

	// Facts for the status line; see highlights.go.
	topSource                      string
	topSourceVisitors, sourceTotal int64
	newIssues                      int64
	crashFree, crashFreePrevious   *float64
}

type Overview struct {
	store    *store.Store
	reads    Reader
	sessions session.Store
	now      func() time.Time
	mu       sync.Mutex
	cache    map[string]overviewCacheEntry
}

func NewOverview(data *store.Store, sessions session.Store) *Overview {
	return &Overview{store: data, sessions: sessions, now: time.Now, cache: make(map[string]overviewCacheEntry)}
}

// Reader runs a read with a place among the reports and the time limit; the
// query engine is one.
type Reader interface {
	Read(ctx context.Context, fn func(pgx.Tx) error) error
}

// SetReader makes the figures of the sites wait for a place. Without it they use
// the pool.
func (s *Overview) SetReader(reads Reader) { s.reads = reads }

func (s *Overview) read(ctx context.Context, fn func(querylimit.DB) error) error {
	if s.reads == nil {
		return fn(s.store.Pool)
	}
	return s.reads.Read(ctx, func(tx pgx.Tx) error { return fn(tx) })
}

func (s *Overview) SetClock(now func() time.Time) { s.now = now }

func ParseOverviewPeriod(value string) (OverviewPeriod, error) {
	period := OverviewPeriod(value)
	switch period {
	case Overview24Hours, Overview7Days, Overview30Days:
		return period, nil
	default:
		return "", fmt.Errorf("%w: period must be 24h, 7d, or 30d", ErrInvalid)
	}
}

func (s *Overview) List(ctx context.Context, userID int64, period OverviewPeriod, cursor string, limit int) ([]OverviewSite, string, error) {
	if s == nil || s.store == nil || userID <= 0 {
		return nil, "", ErrForbidden
	}
	if _, err := ParseOverviewPeriod(string(period)); err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > OverviewMaxLimit {
		return nil, "", fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalid, OverviewMaxLimit)
	}
	after, hasAfter, err := decodeOverviewCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	now := s.now().UTC()
	items, err := s.readableSites(ctx, userID, after, hasAfter, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		last := items[limit-1]
		next = encodeOverviewCursor(overviewCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		items = items[:limit]
	}
	figures, err := s.figures(ctx, items, period, now)
	if err != nil {
		return nil, "", err
	}
	s.setLiveVisitors(items, now)
	for index := range items {
		figure := figures[items[index].ID]
		if items[index].Kind == highlightKindApp {
			items[index].App = &figure.app
		}
		items[index].HasData = figure.stored || items[index].LastEventAt != nil || figure.visitors > 0 || figure.previous > 0 || items[index].LiveVisitors > 0 || figure.app.Events > 0
		items[index].Visitors = figure.visitors
		items[index].PreviousVisitors = figure.previous
		items[index].Sparkline = append([]OverviewPoint(nil), figure.points...)
		if figure.previous != 0 {
			change := (float64(figure.visitors-figure.previous) / float64(figure.previous)) * 100
			items[index].ChangePercent = &change
		}
		items[index].InstallStatus = coresites.InstallStatusAt(items[index].LastEventAt, now)
		items[index].Highlights = buildHighlights(highlightInput{
			Kind: items[index].Kind, Now: now, LastEventAt: items[index].LastEventAt,
			Visitors: figure.visitors, Previous: figure.previous, NewIssues: figure.newIssues,
			CrashFreeCurrent: figure.crashFree, CrashFreePrevious: figure.crashFreePrevious,
			TopSource: figure.topSource, TopSourceVisitors: figure.topSourceVisitors, SourceTotal: figure.sourceTotal,
		})
	}
	return items, next, nil
}

func (s *Overview) setLiveVisitors(items []OverviewSite, now time.Time) {
	source, ok := s.sessions.(session.LiveSource)
	if !ok {
		for i := range items {
			items[i].LiveVisitors = realtime.RichSnapshot(s.sessions, items[i].ID, now).ActiveVisitors
		}
		return
	}
	queries := make([]session.LiveQuery, len(items))
	for i := range items {
		queries[i].SiteID = items[i].ID
	}
	live := make(map[int32]int, len(items))
	for _, snapshot := range source.LiveSnapshots(queries, realtime.LiveWindow, now) {
		live[snapshot.SiteID] = snapshot.ActiveVisitors
	}
	for i := range items {
		items[i].LiveVisitors = live[items[i].ID]
	}
}

func (s *Overview) readableSites(ctx context.Context, userID int64, after overviewCursor, hasAfter bool, limit int) ([]OverviewSite, error) {
	query := `
select s.id,s.org_id,s.public_id,s.slug,s.kind,s.is_demo,s.name,s.allowed_hosts,s.timezone,
       coalesce(s.settings->>'icon_url',''),o.id,o.name,o.slug,m.role,s.created_at,
       le.last_event_at, s.retention_class
from memberships m
join orgs o on o.id=m.org_id and o.deleted_at is null
join sites s on s.org_id=m.org_id and s.deleted_at is null
left join site_last_event le on le.site_id=s.id
where m.user_id=$1 and (m.site_ids is null or s.id=any(m.site_ids))`
	args := []any{userID}
	if hasAfter {
		query += ` and (s.created_at,s.id)>($2,$3) order by s.created_at,s.id limit $4`
		args = append(args, after.CreatedAt, after.ID, limit)
	} else {
		query += ` order by s.created_at,s.id limit $2`
		args = append(args, limit)
	}
	rows, err := s.store.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list readable sites: %w", err)
	}
	defer rows.Close()
	items := make([]OverviewSite, 0, limit)
	for rows.Next() {
		var item OverviewSite
		var hosts []string
		if err := rows.Scan(&item.ID, &item.OrgID, &item.PublicID, &item.Slug, &item.Kind, &item.IsDemo, &item.Name, &hosts, &item.Timezone,
			&item.IconURL, &item.Organization.ID, &item.Organization.Name, &item.Organization.Slug,
			&item.Role, &item.CreatedAt, &item.LastEventAt, &item.retentionDays); err != nil {
			return nil, err
		}
		if len(hosts) > 0 {
			item.Domain = strings.TrimPrefix(hosts[0], "*.")
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// oldestDay is the first local day the project still keeps. It is worked out here
// because PostgreSQL may not know every timezone name that Go knows.
func oldestDay(site OverviewSite, now time.Time) time.Time {
	if site.retentionDays <= 0 {
		return time.Time{}
	}
	location, err := time.LoadLocation(site.Timezone)
	if err != nil {
		location = time.UTC
	}
	local := now.AddDate(0, 0, -site.retentionDays).In(location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}

func (s *Overview) figures(ctx context.Context, sites []OverviewSite, period OverviewPeriod, now time.Time) (map[int32]overviewFigures, error) {
	ids := overviewIDs(sites)
	retention := make([]int, len(sites))
	for i, site := range sites {
		retention[i] = site.retentionDays
	}
	keyBytes, _ := json.Marshal(struct {
		IDs       []int32
		Period    OverviewPeriod
		Retention []int
	}{ids, period, retention})
	key := string(keyBytes)
	s.mu.Lock()
	if cached, ok := s.cache[key]; ok && now.Before(cached.expires) {
		values := cloneOverviewFigures(cached.values)
		s.mu.Unlock()
		return values, nil
	}
	s.mu.Unlock()

	values := make(map[int32]overviewFigures, len(sites))
	for _, site := range sites {
		location, err := time.LoadLocation(site.Timezone)
		if err != nil {
			location = time.UTC
		}
		points := 24
		if period == Overview7Days {
			points = 7
		} else if period == Overview30Days {
			points = 30
		}
		localNow := now.In(location)
		hour := localNow.Truncate(time.Minute).Add(-time.Duration(localNow.Minute()) * time.Minute)
		today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
		figure := overviewFigures{points: make([]OverviewPoint, points)}
		if site.Kind == highlightKindApp {
			figure.app.Series = make([]int64, points)
		}
		for i := range figure.points {
			at := hour.Add(time.Duration(i-(points-1)) * time.Hour)
			if period != Overview24Hours {
				at = localday.Start(today.AddDate(0, 0, i-(points-1)), location)
			}
			figure.points[i].Start = at
		}
		values[site.ID] = figure
	}
	if len(ids) != 0 {
		err := s.read(ctx, func(db querylimit.DB) error {
			var err error
			if period == Overview24Hours {
				err = loadHourlyFigures(ctx, db, ids, values)
			} else {
				err = loadDailyFigures(ctx, db, ids, values)
			}
			if err != nil {
				return err
			}
			if err := loadStoredData(ctx, db, sites, values, now); err != nil {
				return err
			}
			return loadHighlightFigures(ctx, db, sites, values, now, period)
		})
		if err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	if len(s.cache) >= 512 {
		for cachedKey, cached := range s.cache {
			if !now.Before(cached.expires) {
				delete(s.cache, cachedKey)
			}
		}
		if len(s.cache) >= 512 {
			for cachedKey := range s.cache {
				delete(s.cache, cachedKey)
				break
			}
		}
	}
	s.cache[key] = overviewCacheEntry{expires: now.Add(overviewCacheTTL), values: cloneOverviewFigures(values)}
	s.mu.Unlock()
	return values, nil
}

// loadStoredData says which projects hold data of any period they still keep. The
// answer is as old as the other figures of the page, at most overviewCacheTTL, so
// that a project never claims data while its figures are still from before.
func loadStoredData(ctx context.Context, db querylimit.DB, sites []OverviewSite, values map[int32]overviewFigures, now time.Time) error {
	oldest := make([]time.Time, len(sites))
	byID := make(map[int32]time.Time, len(sites))
	for i, site := range sites {
		oldest[i] = time.Unix(0, 0)
		if site.retentionDays > 0 {
			oldest[i] = now.Add(-time.Duration(site.retentionDays) * 24 * time.Hour)
		}
		byID[site.ID] = oldestDay(site, now)
	}
	rows, err := db.Query(ctx, `
select s.id,
       exists (select 1 from imports i where i.site_id=s.id and i.status='completed')
       or exists (select 1 from rollup_day d where d.site_id=s.id and d.visitors>0)
       or case s.kind
            when 'app' then
              exists (select 1 from app_events e where e.site_id=s.id and e.ts >= w.oldest)
            when 'pixel' then
              exists (select 1 from pixels p where p.site_id=s.id and
                      (p.total_views>0 or exists (select 1 from pixel_views_daily v where v.pixel_id=p.id)))
            else false
          end,
       case when s.kind='app' then (select max(r.day) from app_release_daily r where r.site_id=s.id) end
from unnest($1::int[], $2::timestamptz[]) as w(site_id, oldest)
join sites s on s.id=w.site_id`, overviewIDs(sites), oldest)
	if err != nil {
		return fmt.Errorf("query stored data: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int32
		var stored bool
		var lastRelease *time.Time
		if err := rows.Scan(&id, &stored, &lastRelease); err != nil {
			return err
		}
		figure := values[id]
		figure.stored = stored || lastRelease != nil && !lastRelease.Before(byID[id])
		values[id] = figure
	}
	return rows.Err()
}

func loadHourlyFigures(ctx context.Context, db querylimit.DB, ids []int32, values map[int32]overviewFigures) error {
	starts := make([]time.Time, len(ids))
	for i, id := range ids {
		starts[i] = values[id].points[0].Start
	}
	// Credit a visitor to their first visit in each local day and comparison
	// window, so that the hours add up even when a visitor returns. The range of
	// all projects keeps the planner from opening every stored day.
	from := slices.MinFunc(starts, time.Time.Compare).Add(-24 * time.Hour)
	to := slices.MaxFunc(starts, time.Time.Compare).Add(24 * time.Hour)
	rows, err := db.Query(ctx, `
select w.site_id, floor(extract(epoch from v.first_visit - w.since) / 3600)::int as bucket, count(*)
from unnest($1::int[], $2::timestamptz[]) as w(site_id, since)
cross join lateral (
  select min(s.start) as first_visit
  from sessions s
  where s.site_id=w.site_id and s.start >= w.since - interval '24 hours' and s.start < w.since + interval '24 hours'
    and s.start >= $3 and s.start < $4
    and `+visitdays.VisibleSQL("w.site_id", "s.local_day")+`
  group by s.local_day, s.visitor_id, (s.start >= w.since)
) v
group by w.site_id, bucket`, ids, starts, from, to)
	if err != nil {
		return fmt.Errorf("query hourly overview: %w", err)
	}
	return scanOverviewFigures(rows, values)
}

func loadDailyFigures(ctx context.Context, db querylimit.DB, ids []int32, values map[int32]overviewFigures) error {
	n := len(ids) * 2 * len(values[ids[0]].points)
	sites := make([]int32, 0, n)
	buckets := make([]int32, 0, n)
	days := make([]time.Time, 0, n)
	starts := make([]time.Time, 0, n)
	ends := make([]time.Time, 0, n)
	for _, id := range ids {
		points := values[id].points
		first := points[0].Start
		day := time.Date(first.Year(), first.Month(), first.Day()-len(points), 0, 0, 0, 0, time.UTC)
		from := localday.Start(day, first.Location())
		for i := -len(points); i < len(points); i++ {
			sites = append(sites, id)
			buckets = append(buckets, int32(i))
			days = append(days, day)
			starts = append(starts, from)
			day = day.AddDate(0, 0, 1)
			from = localday.Start(day, first.Location())
			ends = append(ends, from)
		}
	}
	// A closed day with no rollup is empty. Only probe sessions for open
	// days, using the (site_id, start) prefix of the primary key.
	rows, err := db.Query(ctx, `
select w.site_id, w.bucket, coalesce(r.visitors,
  case when dc.site_id is not null then 0 else (
    select count(distinct s.visitor_id) from sessions s
    where s.site_id=w.site_id and s.start >= w.since and s.start < w.until_at and s.local_day=w.day
      and s.start >= $6 and s.start < $7
  ) end)
from unnest($1::int[], $2::int[], $3::date[], $4::timestamptz[], $5::timestamptz[])
  as w(site_id, bucket, day, since, until_at)
left join rollup_day r on r.site_id=w.site_id and r.day=w.day
left join day_close dc on dc.site_id=w.site_id and dc.day=w.day and dc.status='done'`, sites, buckets, days, starts, ends,
		slices.MinFunc(starts, time.Time.Compare), slices.MaxFunc(ends, time.Time.Compare))
	if err != nil {
		return fmt.Errorf("query daily overview: %w", err)
	}
	return scanOverviewFigures(rows, values)
}

// Negative buckets belong to the previous period.
func scanOverviewFigures(rows pgx.Rows, values map[int32]overviewFigures) error {
	defer rows.Close()
	for rows.Next() {
		var siteID, bucket int32
		var visitors int64
		if err := rows.Scan(&siteID, &bucket, &visitors); err != nil {
			return err
		}
		figure := values[siteID]
		if bucket < 0 {
			figure.previous += visitors
		} else {
			figure.points[bucket].Visitors = visitors
			figure.visitors += visitors
		}
		values[siteID] = figure
	}
	return rows.Err()
}

func overviewIDs(sites []OverviewSite) []int32 {
	ids := make([]int32, len(sites))
	for index := range sites {
		ids[index] = sites[index].ID
	}
	return ids
}

func cloneOverviewFigures(source map[int32]overviewFigures) map[int32]overviewFigures {
	clone := make(map[int32]overviewFigures, len(source))
	for id, figure := range source {
		figure.app.Series = slices.Clone(figure.app.Series)
		figure.points = append([]OverviewPoint(nil), figure.points...)
		clone[id] = figure
	}
	return clone
}

func encodeOverviewCursor(cursor overviewCursor) string {
	encoded, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeOverviewCursor(value string) (overviewCursor, bool, error) {
	if value == "" {
		return overviewCursor{}, false, nil
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return overviewCursor{}, false, fmt.Errorf("%w: cursor is invalid", ErrInvalid)
	}
	var cursor overviewCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.CreatedAt.IsZero() || cursor.ID <= 0 {
		return overviewCursor{}, false, fmt.Errorf("%w: cursor is invalid", ErrInvalid)
	}
	return cursor, true, nil
}
