// Package heatmap queries the privacy-preserving click and scroll aggregates.
package heatmap

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/dict"
	"supermetry/internal/localday"
	"supermetry/internal/retention"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/visitdays"
)

const (
	maxCells = 20_000
)

// Service reads heatmap aggregates without exposing raw click coordinates.
type Service struct {
	reads    Reader
	registry sites.Registry
	now      func() time.Time
}

// Reader runs a database read with a place and the time limit of the website
// reports. The analytics engine is one.
type Reader interface {
	Read(ctx context.Context, fn func(pgx.Tx) error) error
	// RawClasses lists the retention classes that hold raw rows of the site.
	RawClasses(ctx context.Context, site sites.Site) ([]int16, error)
}

// New constructs a heatmap query service.
func New(reads Reader, registry sites.Registry) *Service {
	return &Service{reads: reads, registry: registry, now: time.Now}
}

// Query returns click cells and the share of sampled pageviews reaching each
// ten-percent scroll band.
func (s *Service) Query(ctx context.Context, req api.HeatmapRequest) (api.HeatmapResponse, error) {
	response := emptyResponse()
	if s == nil || s.reads == nil || s.registry == nil {
		return response, errors.New("heatmap query service is not configured")
	}
	site, ok := s.registry.Site(req.SiteId)
	if !ok {
		return response, inputError(fmt.Sprintf("unknown site %d", req.SiteId))
	}
	normalized, err := normalize(req, site)
	if err != nil {
		return response, err
	}
	if normalized.classes, err = s.reads.RawClasses(ctx, site); err != nil {
		return response, err
	}

	err = s.reads.Read(ctx, func(tx pgx.Tx) error {
		var pathID int32
		err := tx.QueryRow(ctx, `select id from dict where kind=$1 and value=$2`, dict.Path, normalized.path).Scan(&pathID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("resolve heatmap path: %w", err)
		}

		if err := queryCells(ctx, tx, normalized, retention.HeatmapStart(s.now()), pathID, &response); err != nil {
			return err
		}
		if err := queryScroll(ctx, tx, normalized, pathID, &response); err != nil {
			return err
		}
		if err := markMissingScroll(ctx, tx, normalized, &response); err != nil {
			return err
		}
		return markMissingClicks(ctx, tx, normalized, s.now(), &response)
	})
	if err != nil {
		return emptyResponse(), err
	}
	return response, nil
}

type normalizedRequest struct {
	siteID        int32
	classes       []int16
	from          time.Time
	to            time.Time
	fromTimestamp time.Time
	toTimestamp   time.Time
	path          string
	device        int16
}

func inputError(detail string) error { return &api.QueryInputError{Detail: detail} }

func normalize(req api.HeatmapRequest, site sites.Site) (normalizedRequest, error) {
	if req.DateRange.From.Time.IsZero() || req.DateRange.To.Time.IsZero() {
		return normalizedRequest{}, inputError("heatmap date_range.from and date_range.to are required")
	}
	from := civilDate(req.DateRange.From.Time)
	to := civilDate(req.DateRange.To.Time)
	if from.After(to) {
		return normalizedRequest{}, inputError("heatmap date_range.from must not be after date_range.to")
	}
	if req.Path == "" {
		return normalizedRequest{}, inputError("heatmap path is required")
	}
	if len(req.Path) > 2048 {
		return normalizedRequest{}, inputError("heatmap path must not exceed 2048 bytes")
	}
	device, ok := deviceCode(req.Device)
	if !ok {
		return normalizedRequest{}, inputError(fmt.Sprintf("unknown heatmap device %q", req.Device))
	}
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	start, end := localday.Range(from, to, location)
	return normalizedRequest{
		siteID:        req.SiteId,
		from:          from,
		to:            to,
		fromTimestamp: start,
		toTimestamp:   end,
		path:          req.Path,
		device:        device,
	}, nil
}

// queryCells counts the clicks from start on, so that what is counted does not
// depend on whether the retention job has run already.
func queryCells(ctx context.Context, tx pgx.Tx, req normalizedRequest, start time.Time, pathID int32, response *api.HeatmapResponse) error {
	from := req.from
	if from.Before(start) {
		from = start
	}
	// The dashboard detects omissions from the total, so read it in the
	// same snapshot as the cells, before the limit.
	rows, err := tx.Query(ctx, `
select gx,gy,sum(clicks)::bigint,sum(sum(clicks)) over ()::bigint
from heatmap_cells
where site_id=$1 and day between $2 and $3 and path_id=$4 and device=$5
group by gx,gy
order by sum(clicks) desc,gx,gy
limit $6`, req.siteID, from, req.to, pathID, req.device, maxCells)
	if err != nil {
		return fmt.Errorf("query heatmap cells: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cell api.HeatmapCell
		if err := rows.Scan(&cell.Gx, &cell.Gy, &cell.Clicks, &response.Totals.Clicks); err != nil {
			return fmt.Errorf("scan heatmap cell: %w", err)
		}
		response.Cells = append(response.Cells, cell)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate heatmap cells: %w", err)
	}
	return nil
}

// markMissingClicks reports the first day with clicks when the range starts
// before it. Clicks expire on their own schedule, so the map is answered
// instead of refused.
func markMissingClicks(ctx context.Context, tx pgx.Tx, req normalizedRequest, now time.Time, response *api.HeatmapResponse) error {
	available := retention.HeatmapStart(now)
	if !req.from.Before(available) {
		return nil
	}
	var createdAt time.Time
	var timezone string
	err := tx.QueryRow(ctx, `select created_at, timezone from sites where id=$1`, req.siteID).Scan(&createdAt, &timezone)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("query heatmap site start: %w", err)
	}
	if err == nil && !sites.StartDay(createdAt, timezone).Before(available) {
		return nil
	}
	response.ClicksAvailableFrom = &openapi_types.Date{Time: available}
	return nil
}

// markMissingScroll leaves out the scroll depth when a day of the range has no single visits
// any more: that of the other days would look like all of it. The clicks are still right.
func markMissingScroll(ctx context.Context, tx pgx.Tx, req normalizedRequest, response *api.HeatmapResponse) error {
	available, err := visitdays.From(ctx, tx, req.siteID, req.from, req.to)
	if err != nil || available.IsZero() {
		return err
	}
	response.ScrollAvailableFrom = &openapi_types.Date{Time: available}
	response.ScrollBands, response.Totals.PageviewsSampled = emptyResponse().ScrollBands, 0
	return nil
}

var scrollSQL = `
with closed_samples as (
  select sequence.scroll_pct
  from sessions_closed s
  cross join lateral unnest(s.seq,s.seq_scroll) as sequence(code,scroll_pct)
  where s.site_id=$1 and s.day between $5 and $6 and s.device=$8
    and sequence.code > 0 and sequence.code >> 2 = $7
), hot_pageviews as materialized (
  select session_id,ts,path_id,device
  from events
  where site_id=$1 and retention_class=any($2)
    and ts >= $3 and ts < $4 and local_day between $5 and $6 and kind=0
    and local_day not in (select day from day_close where site_id=$1 and status='done')
), hot_matches as (
  select session_id,ts from hot_pageviews where path_id=$7 and device=$8
), page_events as (
  select $1::integer as site_id,session_id,ts,0::smallint as kind,path_id,device,0::smallint as scroll_pct,0 as in_session
  from hot_pageviews
  where session_id in (select session_id from hot_matches)
  union all
  select site_id,session_id,ts,kind,path_id,0::smallint,scroll_pct,0
  from events
  where site_id=$1 and retention_class=any($2) and kind=2
    and ` + visitdays.VisibleSQL("$1", visitdays.EventDaySQL("events")) + `
    and ts >= (select min(ts) from hot_matches)
    and session_id in (select session_id from hot_matches)
), ` + session.PageReportsSQL + `, hot_samples as (
  select max(scroll_pct) as scroll_pct
  from (
    select session_id,max(ts) filter (where kind=0) as ts,max(scroll_pct) as scroll_pct
    from page_reports
    where page>0
    group by session_id,page
    having bool_or(kind=0 and path_id=$7 and device=$8)
  ) views
  group by session_id,ts
), sampled as (
  select scroll_pct,count(*) as pageviews
  from (
    select scroll_pct from closed_samples
    union all
    select scroll_pct from hot_samples
  ) samples
  group by scroll_pct
), totals as (
  select coalesce(sum(pageviews),0)::bigint as pageviews from sampled
)
select band::integer,
       case when totals.pageviews=0 then 0::float8
            else coalesce(sum(sampled.pageviews) filter (where sampled.scroll_pct >= band),0)::float8 / totals.pageviews end,
       totals.pageviews
from generate_series(10,100,10) band
cross join totals
left join sampled on true
group by band,totals.pageviews
order by band`

func queryScroll(ctx context.Context, tx pgx.Tx, req normalizedRequest, pathID int32, response *api.HeatmapResponse) error {
	return scanScroll(ctx, tx, scrollSQL, req, pathID, response)
}

func scanScroll(ctx context.Context, tx pgx.Tx, query string, req normalizedRequest, pathID int32, response *api.HeatmapResponse) error {
	rows, err := tx.Query(ctx, query, req.siteID, req.classes, req.fromTimestamp, req.toTimestamp, req.from, req.to, pathID, req.device)
	if err != nil {
		return fmt.Errorf("query heatmap scroll bands: %w", err)
	}
	defer rows.Close()
	response.ScrollBands = response.ScrollBands[:0]
	for rows.Next() {
		var band api.ScrollBand
		if err := rows.Scan(&band.Band, &band.Share, &response.Totals.PageviewsSampled); err != nil {
			return fmt.Errorf("scan heatmap scroll band: %w", err)
		}
		response.ScrollBands = append(response.ScrollBands, band)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate heatmap scroll bands: %w", err)
	}
	return nil
}

func emptyResponse() api.HeatmapResponse {
	bands := make([]api.ScrollBand, 10)
	for i := range bands {
		bands[i].Band = int32((i + 1) * 10)
	}
	return api.HeatmapResponse{Cells: []api.HeatmapCell{}, ScrollBands: bands}
}

func deviceCode(device api.HeatmapDevice) (int16, bool) {
	switch device {
	case api.HeatmapDeviceDesktop:
		return 0, true
	case api.HeatmapDeviceMobile:
		return 1, true
	case api.HeatmapDeviceTablet:
		return 2, true
	default:
		return 0, false
	}
}

func civilDate(value time.Time) time.Time {
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
}
