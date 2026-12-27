// Package siteexport streams a complete, portable ZIP export for one site.
package siteexport

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/csvsafe"
	"supermetry/internal/dict"
	"supermetry/internal/imports"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/visitdays"
)

type Exporter struct {
	trackingMode privacy.Mode
	pool         *pgxpool.Pool
	now          func() time.Time
	places       chan struct{}
}

// SetClock replaces the clock that applies log retention; tests only.
func (e *Exporter) SetClock(now func() time.Time) { e.now = now }

func (e *Exporter) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func New(pool *pgxpool.Pool) *Exporter {
	places := 1
	if pool != nil && pool.Config().MaxConns >= 16 {
		places = 2
	}
	return &Exporter{pool: pool, places: make(chan struct{}, places)}
}

// ErrBusy means that other exports held every place for the whole wait.
var ErrBusy = errors.New("siteexport: other exports are running")

// Begin waits for a place to run an export: one, or two with at least 16
// connections. An export holds a connection most of its time, and may take long.
// It has its own places so that it takes none from the reports. With a wait of 0,
// only the end of ctx ends the wait. The caller calls release after Write.
func (e *Exporter) Begin(ctx context.Context, wait time.Duration) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var expired <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case e.places <- struct{}{}:
		return func() { <-e.places }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-expired:
		return nil, ErrBusy
	}
}

// SetTrackingMode sets the startup policy; anonymous exports fail before writing bytes.
func (e *Exporter) SetTrackingMode(mode privacy.Mode) { e.trackingMode = mode }

type dimension struct {
	file string
	code int16
	kind *dict.Kind
}

func kind(value dict.Kind) *dict.Kind { return &value }

var dimensions = []dimension{
	{file: "pages.csv", code: imports.DimPage, kind: kind(dict.Path)},
	{file: "entry_pages.csv", code: 7, kind: kind(dict.Path)},
	{file: "exit_pages.csv", code: 8, kind: kind(dict.Path)},
	{file: "sources.csv", code: 2, kind: kind(dict.Source)},
	{file: "countries.csv", code: 3},
	{file: "regions.csv", code: 9, kind: kind(dict.Region)},
	{file: "cities.csv", code: 10, kind: kind(dict.City)},
	{file: "browsers.csv", code: 4, kind: kind(dict.Browser)},
	{file: "operating_systems.csv", code: 5, kind: kind(dict.OS)},
	{file: "devices.csv", code: 6},
}

type attribution struct {
	file   string
	column string
	kind   dict.Kind
	totals string // the kind in detail_totals_day
}

var attributions = []attribution{
	{file: "utm_sources.csv", column: "utm_source_id", kind: dict.Source, totals: "utm_source"},
	{file: "utm_mediums.csv", column: "utm_medium_id", kind: dict.Medium, totals: "utm_medium"},
	{file: "utm_campaigns.csv", column: "campaign_id", kind: dict.Campaign, totals: "utm_campaign"},
	{file: "utm_contents.csv", column: "utm_content_id", kind: dict.UTMContent, totals: "utm_content"},
	{file: "utm_terms.csv", column: "utm_term_id", kind: dict.UTMTerm, totals: "utm_term"},
}

// Write writes the ZIP. After an error it leaves out the end of the archive, so
// that an incomplete one cannot be opened as a complete one.
func (e *Exporter) Write(ctx context.Context, output io.Writer, siteID int32, from, to time.Time) error {
	if e.trackingMode != privacy.Identified {
		return api.ErrAnonymousHistory
	}
	zw := zip.NewWriter(output)
	archive := &archive{zw: zw}
	if err := e.writeDaily(ctx, archive, siteID, from, to); err != nil {
		return err
	}
	for _, item := range dimensions[:4] {
		if err := e.writeDimension(ctx, archive, item, siteID, from, to); err != nil {
			return err
		}
	}
	for _, item := range attributions {
		if err := e.writeAttribution(ctx, archive, item, siteID, from, to); err != nil {
			return err
		}
	}
	for _, item := range dimensions[4:] {
		if err := e.writeDimension(ctx, archive, item, siteID, from, to); err != nil {
			return err
		}
	}
	// In one snapshot, so that each day is either in custom_events.csv or in the totals.
	var detailsFrom time.Time
	var grouped bool
	err := pgx.BeginTxFunc(ctx, e.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := writeCustom(ctx, tx, archive, siteID, from, to); err != nil {
			return err
		}
		var err error
		if detailsFrom, err = visitdays.From(ctx, tx, siteID, from, to); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select exists(select 1 from detail_totals_day t join day_close final using (site_id,day)
			where t.site_id=$1 and t.day between $2 and $3 and t.grouped
			  and (t.kind=$4 or final.detail_removed_at is not null))`, siteID, date(from), date(to), closer.SharedNames).Scan(&grouped); err != nil {
			return fmt.Errorf("look for grouped names: %w", err)
		}
		if detailsFrom.IsZero() {
			return nil
		}
		return writeCustomTotals(ctx, tx, archive, siteID, from, to)
	})
	if err != nil {
		return err
	}
	if err := e.writeApp(ctx, archive, siteID, from, to); err != nil {
		return err
	}
	if err := e.finish(ctx, archive, siteID, from, to, detailsFrom, grouped); err != nil {
		return err
	}
	return zw.Close()
}

// finish writes manifest.json, the last entry of every export.
func (e *Exporter) finish(ctx context.Context, archive *archive, siteID int32, from, to, detailsFrom time.Time, grouped bool) error {
	site := ManifestSite{ID: siteID}
	if err := e.pool.QueryRow(ctx, `select public_id,name,kind,timezone from sites where id=$1`, siteID).
		Scan(&site.PublicID, &site.Name, &site.Kind, &site.Timezone); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("load site for manifest: %w", err)
	}
	manifest := archive.manifest(e.clock(), site, from, to)
	if !detailsFrom.IsZero() {
		manifest.SchemaVersion, manifest.DetailsAvailableFrom = totalsVersion, date(detailsFrom)
	}
	manifest.NamesGrouped = grouped
	return archive.writeManifest(manifest)
}

var chosenDaysSQL = imports.ChosenDaysSQL("$1", "$2", "$3", "true", "true", "")

func (e *Exporter) writeDaily(ctx context.Context, archive *archive, siteID int32, from, to time.Time) error {
	query := chosenDaysSQL + `, combined as (
  select day,visitors::bigint,visits::bigint,pageviews::bigint,bounces::bigint,(duration_ms/1000)::bigint duration_s
  from rollup_day where site_id=$1 and day between $2 and $3
  union all
  select day,visitors,visits,pageviews,bounces,visit_duration_s
  from imported_day join chosen_import_days using(site_id,day,import_id)
  where site_id=$1 and day between $2 and $3
)
select day::text,sum(visitors)::bigint,sum(visits)::bigint,sum(pageviews)::bigint,
       sum(bounces)::bigint,sum(duration_s)::bigint
from combined group by day order by day`
	return e.writeRows(ctx, archive, "daily_totals.csv",
		[]string{"day", "visitors", "visits", "pageviews", "bounces", "visit_duration_s"}, query,
		siteID, date(from), date(to))
}

func (e *Exporter) writeDimension(ctx context.Context, archive *archive, item dimension, siteID int32, from, to time.Time) error {
	value := `case
when r.dim=3 then case when r.value_id=0 then '' else chr(r.value_id/256)||chr(r.value_id%256) end
when r.dim=6 then case r.value_id when 0 then 'desktop' when 1 then 'mobile' when 2 then 'tablet' else '' end
else coalesce((select value from dict where kind=$5 and id=r.value_id),'') end`
	kindID := int16(0)
	if item.kind != nil {
		kindID = int16(*item.kind)
	}
	query := chosenDaysSQL + fmt.Sprintf(`, combined as (
 select r.day,%s value,r.visitors::bigint,r.visits::bigint,r.pageviews::bigint,r.bounces::bigint,
        (r.duration_ms/1000)::bigint duration_s,0::bigint events
 from rollup_day_dim r where r.site_id=$1 and r.day between $2 and $3 and r.dim=$4
 union all
 select i.day,i.value,i.visitors,i.visits,i.pageviews,i.bounces,i.visit_duration_s,i.events
 from imported_day_dim i join chosen_import_days using(site_id,day,import_id)
 where i.site_id=$1 and i.day between $2 and $3 and i.dim=$4
   and (i.dim<>$6 or left(i.value,char_length($7))<>$7)
)
select day::text,value,sum(visitors)::bigint,sum(visits)::bigint,sum(pageviews)::bigint,
       sum(bounces)::bigint,sum(duration_s)::bigint,sum(events)::bigint
from combined group by day,value order by day,value`, value)
	return e.writeRows(ctx, archive, item.file,
		[]string{"day", "value", "visitors", "visits", "pageviews", "bounces", "visit_duration_s", "events"},
		query, siteID, date(from), date(to), item.code, kindID, imports.DimPage, imports.EventValuePrefix)
}

// writeAttribution counts the visits of each day. A day without single visits has the same
// numbers in detail_totals_day.
func (e *Exporter) writeAttribution(ctx context.Context, archive *archive, item attribution, siteID int32, from, to time.Time) error {
	query := fmt.Sprintf(`
select s.day::text as day,coalesce(d.value,'') as value,
 count(distinct s.visitor_id),count(*),sum(s.pageviews)::bigint,
 count(*) filter(where s.pageviews=1 and s.custom=0),(sum(s.duration_ms)/1000)::bigint,sum(s.custom)::bigint
from sessions_closed s
left join dict d on d.kind=$4 and d.id=s.%s
where s.site_id=$1 and s.day between $2 and $3 and s.%s<>0
  and not exists (select 1 from day_close final where final.site_id=s.site_id and final.day=s.day and final.detail_removed_at is not null)
group by s.day,d.value
union all
select t.day::text,t.key,t.visitors,t.visits,t.pageviews,t.bounces,t.duration_ms/1000,t.events
from detail_totals_day t join day_close final using (site_id,day)
where t.site_id=$1 and t.day between $2 and $3 and t.kind=$5 and t.key<>'' and final.detail_removed_at is not null
order by day,value`, item.column, item.column)
	return e.writeRows(ctx, archive, item.file,
		[]string{"day", "value", "visitors", "visits", "pageviews", "bounces", "visit_duration_s", "events"},
		query, siteID, date(from), date(to), int16(item.kind), item.totals)
}

func writeCustom(ctx context.Context, tx pgx.Tx, archive *archive, siteID int32, from, to time.Time) error {
	query := chosenDaysSQL + `select c.day::text,coalesce(n.value,''),coalesce(p.value,''),coalesce(c.props::text,'{}'),
 count(*),least(sum(c.revenue_micros),9223372036854775807)::bigint,coalesce(c.revenue_currency::text,'')
from custom_closed c
left join dict n on n.kind=$4 and n.id=c.name_id
left join dict p on p.kind=$5 and p.id=c.path_id
where c.site_id=$1 and c.day between $2 and $3
  and not exists (select 1 from day_close final where final.site_id=c.site_id and final.day=c.day and final.detail_removed_at is not null)
group by c.day,n.value,p.value,c.props,c.revenue_currency
union all
select i.day::text,substr(i.value,char_length($6)+1),'','{}',i.events,null,null
from imported_day_dim i join chosen_import_days using(site_id,day,import_id)
where i.site_id=$1 and i.day between $2 and $3 and i.dim=$7
  and left(i.value,char_length($6))=$6
order by 1,2,3,4`
	return writeRows(ctx, tx, archive, "custom_events.csv",
		[]string{"day", "event", "page", "props", "events", "revenue_micros", "revenue_currency"}, query,
		siteID, date(from), date(to), int16(dict.EventName), int16(dict.Path), imports.EventValuePrefix, imports.DimPage)
}

// writeCustomTotals has the events of the days that custom_events.csv has none of, because
// their single events are no longer kept. One row counts the events of a name without an
// amount, or with an amount in one currency, so the rows add up. Amounts can be under "Other"
// although their events have a name, so that no single order is told. Such a row has no events:
// they are in the row of the name.
func writeCustomTotals(ctx context.Context, tx pgx.Tx, archive *archive, siteID int32, from, to time.Time) error {
	const query = `
with stored as (
  select t.day,t.kind,t.key,t.grouped,t.currency,t.events,t.revenue_events,t.revenue_micros
  from detail_totals_day t join day_close final using (site_id,day)
  where t.site_id=$1 and t.day between $2 and $3 and t.kind in ('event','revenue_by_event') and final.detail_removed_at is not null
), amounts as (
  select r.day,r.key,r.currency,r.revenue_micros as micros,
         case when e.key is null then 0 else r.revenue_events end as events
  from stored r left join stored e on e.kind='event' and e.day=r.day and e.key=r.key and not e.grouped and not r.grouped
  where r.kind='revenue_by_event'
), counted as (
  select day,key,'' as currency,
         (events-coalesce((select sum(a.events) from amounts a where a.day=stored.day and a.key=stored.key),0))::bigint as events,null::bigint as micros
  from stored where kind='event'
  union all
  select day,key,currency,events,micros from amounts
)
select day::text,key,events,micros,currency from counted where events>0 or micros<>0 order by day,key,currency`
	return writeRows(ctx, tx, archive, customTotalsFile,
		[]string{"day", "event", "events", "revenue_micros", "revenue_currency"}, query, siteID, date(from), date(to))
}

func (e *Exporter) writeRows(ctx context.Context, archive *archive, name string, header []string, query string, args ...any) error {
	return writeRows(ctx, e.pool, archive, name, header, query, args...)
}

func writeRows(ctx context.Context, db querylimit.DB, archive *archive, name string, header []string, query string, args ...any) error {
	entry, err := archive.Create(name)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	entry.header = header
	w := csv.NewWriter(entry)
	if err := w.Write(header); err != nil {
		return fmt.Errorf("write %s header: %w", name, err)
	}
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query %s: %w", name, err)
	}
	defer rows.Close()
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		record := make([]string, len(values))
		for i, value := range values {
			record[i] = csvValue(value)
		}
		if err := w.Write(record); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		entry.rows++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate %s: %w", name, err)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("flush %s: %w", name, err)
	}
	return nil
}

func csvValue(value any) string {
	switch value := value.(type) {
	case nil:
		return ""
	case string:
		return csvsafe.Cell(value)
	case []byte:
		return csvsafe.Cell(string(value))
	case int64:
		return strconv.FormatInt(value, 10)
	case int32:
		return strconv.FormatInt(int64(value), 10)
	default:
		return fmt.Sprint(value)
	}
}

func date(value time.Time) string { return value.Format(time.DateOnly) }
