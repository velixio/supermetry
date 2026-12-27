package closer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/dict"
)

// Two kinds of rows of detail_totals_day hold no totals. Query writes HiddenNames with the other
// rows of a day: which names the day must not keep, as HiddenName has them. The mark takes these
// names out of the rollups too, deletes the rows, and leaves SharedNames: the dimensions that now
// have names under "Other", so that a report can say so and UnmarkDetails knows what to restore.
const (
	HiddenNames = "hidden_name"
	SharedNames = "shared_names"
)

// HiddenName is the key of a row of HiddenNames.
func HiddenName(kind dict.Kind, id int32) string { return fmt.Sprintf("%d:%d", kind, id) }

// SharedSource is the dimension of cube_day in SharedNames. The others are those of rollup_day_dim.
const SharedSource int16 = 0

// hiddenKinds are the dimensions that lose names, with the kind of the names. verified_page_day
// is not among them: its pages are only those that the operator has listed one by one.
var hiddenKinds = map[int16]dict.Kind{
	SharedSource: dict.Source, 1: dict.Path, 2: dict.Source, 7: dict.Path, 8: dict.Path,
	11: dict.Source, 17: dict.Medium, 18: dict.Campaign,
}

// storedNamesSQL has the names that the rollups of day $2 of site $1 have.
const storedNamesSQL = `
select r.dim, r.value_id, r.visitors, d.value
from (
  select dim, value_id, visitors::bigint from rollup_day_dim where site_id=$1 and day=$2 and dim in (1,2,7,8,11,17,18)
  union all
  select 0::smallint, source_id, sum(v_src) from cube_day where site_id=$1 and day=$2 group by source_id
) r join dict d on d.id=r.value_id and d.kind=case when r.dim in (1,7,8) then 0 when r.dim=17 then 3 when r.dim=18 then 4 else 2 end`

// visitNamesSQL has the names of a visit s by dimension.
const visitNamesSQL = `(values (0::smallint,s.source_id),(2,s.source_id),(7,s.entry_path),(8,s.exit_path),(11,s.utm_source_id),(17,s.utm_medium_id),(18,s.campaign_id)) names(dim,value_id)`

// shareDimensionsSQL takes the rows of the names $4 of the dimensions $3 out of rollup_day_dim and
// returns the ones that stand for them, with the ids $5. $6 are the pages of dimension 1.
//
// Page views, durations and so on are those of the rows. Visitors are not: one who came with two
// of the names is one visitor, so they are counted from the visits. The same is true for
// the visits of a page. exact says that the visits have the same sums as the rows. Where they do
// not, because a person has accepted that, or a visit is there twice, the counted numbers stay
// within what the rows allow. It also returns the rows that are gone but for an earlier "Other", and
// what is added to that one, for moveSums.
var shareDimensionsSQL = `
with hidden as materialized (
  select * from unnest($3::int2[],$4::int[],$5::int[]) h(dim,value_id,other)
), gone as (
  delete from rollup_day_dim r using hidden h
  where r.site_id=$1 and r.day=$2 and r.dim=h.dim and r.value_id=h.value_id returning r.*, h.other
), stored as (
  select dim, other, sum(visitors) as visitors, max(visitors) as most_visitors, sum(visits) as visits, max(visits) as most_visits,
         sum(pageviews) as pageviews, sum(bounces) as bounces, sum(duration_ms) as duration_ms, max(duration_ms) as most_duration_ms,
         sum(engagement_ms) as engagement_ms, sum(engaged_n) as engaged_n, max(engaged_n) as most_engaged_n,
         sum(scroll_sum) as scroll_sum, sum(scroll_n) as scroll_n
  from gone group by dim, other
), pages as (
  select s.visitor_id, s.session_id, s.duration_ms, s.pageviews=1 and s.custom=0 as bounce, seen.pageviews, seen.engagement_ms, seen.engaged
  from sessions_closed s cross join lateral (
    select count(*) as pageviews, sum(step.engagement_ms) as engagement_ms, coalesce(bool_or(step.engagement_ms>0),false) as engaged
    from unnest(s.seq,s.seq_engage) step(code,engagement_ms) where step.code>0 and step.code>>2=any($6::int[])
  ) seen
  where s.site_id=$1 and s.day=$2 and cardinality($6::int[])>0 and seen.pageviews>0
), counted as (
  select names.dim, count(distinct s.visitor_id) as visitors, count(*) as visits, sum(s.pageviews) as pageviews,
         count(*) filter (where s.pageviews=1 and s.custom=0) as bounces, sum(s.duration_ms) as duration_ms, sum(s.engagement_ms) as engagement_ms, 0::bigint as engaged_n
  from sessions_closed s cross join lateral ` + visitNamesSQL + ` join hidden using (dim,value_id)
  where s.site_id=$1 and s.day=$2 and not (names.dim in (7,8) and s.pageviews=0)
  group by names.dim
  union all
  select 1, count(distinct visitor_id), count(distinct session_id), sum(pageviews), count(*) filter (where bounce), sum(duration_ms), sum(engagement_ms),
         count(distinct session_id) filter (where engaged)
  from pages having count(*)>0
), merged as (
  select $1::int as site_id, $2::date as day, s.dim, s.other as value_id,
         greatest(s.most_visitors,least(s.visitors,coalesce(c.visitors,s.visitors))) as visitors,
         case when s.dim=1 then greatest(s.most_visits,least(s.visits,coalesce(c.visits,s.visits))) else s.visits end as visits,
         s.pageviews, s.bounces,
         case when s.dim=1 then greatest(s.most_duration_ms,least(s.duration_ms,coalesce(c.duration_ms,s.duration_ms))) else s.duration_ms end as duration_ms,
         s.engagement_ms, greatest(s.most_engaged_n,least(s.engaged_n,coalesce(c.engaged_n,s.engaged_n))) as engaged_n, s.scroll_sum, s.scroll_n,
         coalesce((c.pageviews,c.bounces,c.engagement_ms)=(s.pageviews,s.bounces,s.engagement_ms)
           and (s.dim=1 or (c.visits,c.duration_ms)=(s.visits,s.duration_ms)),false) as exact
  from stored s left join counted c using (dim)
), added as (
  select m.dim, m.value_id, ` + eachCounter(`m.%[1]s-coalesce(g.%[1]s,0) as %[1]s`, ", ") + `
  from merged m left join gone g on g.dim=m.dim and g.value_id=m.value_id
)
select coalesce(jsonb_agg(to_jsonb(merged)-'exact'),'[]')::text, coalesce(bool_and(exact),true),
  (select coalesce(jsonb_agg(to_jsonb(g)),'[]')::text from gone g where g.value_id<>g.other), (select coalesce(jsonb_agg(to_jsonb(a)),'[]')::text from added a) from merged`

// eachCounter writes a piece of SQL for each counter of a rollup of names.
func eachCounter(format, between string) string {
	var all []string
	for _, column := range strings.Split(sumColumns, ",") {
		all = append(all, fmt.Sprintf(format, column))
	}
	return strings.Join(all, between)
}

// summedDays are the tables with sums of days: how they name the days, and those that hold day $2.
var summedDays = []struct{ table, days, holding string }{
	{"rollup_block_dim", "k,start_day", `select k,start_day,k as level from rollup_block_done join (` + blocksOfDaySQL + `) held using (k,start_day) where site_id=$1`},
	{"rollup_month_dim", "month", `select month,0 as level from rollup_month_done where site_id=$1 and month=date_trunc('month',$2::date::timestamp)::date`},
}

// namedRows reads rows of rollup_day_dim from JSON.
func namedRows(argument string) string {
	return `jsonb_to_recordset(` + argument + `::text::jsonb) named(dim smallint,value_id integer,` + eachCounter(`%s bigint`, ",") + `)`
}

// moveSumsSQL moves the rows $3 into "Other" ($4), or back. A person may have accepted
// a block or month with less than the day has. Remember only the rows we had to cap,
// by position among the names that the visits will give back. "Other" can gain less
// than the names lose, for example when one visitor used several names.
func moveSumsSQL(table, days, holding string, sharing bool) string {
	away, added := "parts", "shared"
	parts := `
  select held.*, n.dim, n.value_id, n.pos, ` + eachCounter(`least(coalesce(w.%[1]s,0),n.%[1]s) as %[1]s`, ", ") + `,
         w.value_id is null or ` + eachCounter(`w.%[1]s<n.%[1]s`, " or ") + ` as capped
  from held cross join names n left join ` + table + ` w on w.site_id=$1 and ` + sameColumns("w", "held", days) + ` and w.dim=n.dim and w.value_id=n.value_id`
	save := `
caps as (
  select dim, jsonb_object_agg(concat_ws(':',level,pos), jsonb_build_object(` + eachCounter(`'%[1]s',%[1]s`, ", ") + `)) as limits
  from parts where capped group by dim
), saved as (
  update detail_totals_day t set sum_caps=coalesce(t.sum_caps,'{}'::jsonb)||caps.limits from caps
  where t.site_id=$1 and t.day=$2 and t.kind=$5 and t.key=caps.dim::text
),`
	if !sharing {
		away, added = added, away
		save = ""
		parts = `
  select held.*, n.dim, n.value_id, ` + eachCounter(`coalesce((cap.val->>'%[1]s')::bigint,n.%[1]s) as %[1]s`, ", ") + `
  from held cross join names n
  left join detail_totals_day t on t.site_id=$1 and t.day=$2 and t.kind=$5 and t.key=n.dim::text
  cross join lateral (select t.sum_caps->(concat_ws(':',held.level,n.pos)) as val) cap`
	}
	return `
with held as (` + holding + `), names as (
  select *, row_number() over (partition by dim order by value_id) as pos from ` + namedRows("$3") + `
), parts as materialized (` + parts + `
),` + save + `
room as (
  select ` + days + `, dim, ` + eachCounter(`sum(%[1]s) as %[1]s`, ", ") + ` from parts group by ` + days + `, dim
), shared as (
  select ` + days + `, dim, value_id, ` + eachCounter(`least(named.%[1]s,room.%[1]s) as %[1]s`, ", ") + `
  from room join ` + namedRows("$4") + ` using (dim)
), taken as materialized (
  select ` + days + `, dim, value_id, ` + eachCounter(`greatest(whole.%[1]s-away.%[1]s,0) as left_%[1]s`, ", ") + `
  from ` + table + ` whole join ` + away + ` away using (` + days + `,dim,value_id) where whole.site_id=$1
), less as (
  update ` + table + ` whole set ` + eachCounter(`%[1]s=taken.left_%[1]s`, ", ") + ` from taken
  where whole.site_id=$1 and ` + sameColumns("whole", "taken", days+",dim,value_id") + ` and (` + eachCounter(`taken.left_%s>0`, " or ") + `)
), gone as (
  delete from ` + table + ` whole using taken
  where whole.site_id=$1 and ` + sameColumns("whole", "taken", days+",dim,value_id") + ` and not (` + eachCounter(`taken.left_%s>0`, " or ") + `)
)
insert into ` + table + ` as whole (site_id, ` + days + `, dim, value_id, ` + sumColumns + `)
select $1, ` + days + `, dim, value_id, ` + sumColumns + ` from ` + added + ` where ` + eachCounter(`%s>0`, " or ") + `
on conflict (site_id, ` + days + `, dim, value_id) do update set ` + eachCounter(`%[1]s=whole.%[1]s+excluded.%[1]s`, ", ")
}

func sameColumns(left, right, columns string) string {
	var all []string
	for _, column := range strings.Split(columns, ",") {
		all = append(all, left+"."+column+"="+right+"."+column)
	}
	return strings.Join(all, " and ")
}

// moveSums does that in the blocks and the month that hold a day.
func moveSums(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, names, other string, sharing bool) error {
	for _, sums := range summedDays {
		if _, err := tx.Exec(ctx, moveSumsSQL(sums.table, sums.days, sums.holding, sharing), siteID, day, names, other, SharedNames); err != nil {
			return fmt.Errorf("change the names in %s: %w", sums.table, err)
		}
	}
	return nil
}

// After sharing, only other days can account for a hidden name still in a sum.
// Include HiddenNames even if the day has lost the corresponding dimension row.
var excessNamesSQL = `
with names as (
  select dim,value_id from ` + namedRows("$3") + `
  union
  select dim,split_part(t.key,':',2)::int from detail_totals_day t
  join (values (0,1),(0,7),(0,8),(2,2),(2,11),(3,17),(4,18)) kinds(kind,dim)
    on split_part(t.key,':',1)=kinds.kind::text
  where t.site_id=$1 and t.day=$2 and t.kind='` + HiddenNames + `'
), remaining as (
  select start_day as first_day, start_day+(1<<k) as until_day, dim,value_id, ` + sumColumns + `
  from rollup_block_dim join (` + summedDays[0].holding + `) held using (k,start_day) join names using (dim,value_id)
  where site_id=$1
  union all
  select month, (month+interval '1 month')::date, dim,value_id, ` + sumColumns + `
  from rollup_month_dim join (` + summedDays[1].holding + `) held using (month) join names using (dim,value_id)
  where site_id=$1
)
select distinct first_day,until_day from remaining r
cross join lateral (
  select ` + eachCounter("coalesce(sum(%[1]s),0) as %[1]s", ", ") + `
  from rollup_day_dim d where d.site_id=$1 and d.day>=r.first_day and d.day<r.until_day and d.day<>$2
    and d.dim=r.dim and d.value_id=r.value_id
) days where ` + eachCounter("r.%[1]s>days.%[1]s", " or ")

func checkRemainingNames(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, names string) error {
	var excess bool
	var missing []time.Time
	err := tx.QueryRow(ctx, `with excess as (`+excessNamesSQL+`)
select exists (select from excess), array(
  select distinct c.day from excess e join day_close c on c.day>=e.first_day and c.day<e.until_day
  where c.site_id=$1 and c.day<>$2 and c.status='done' and c.detail_removed_at is null
    and not exists (select from rollup_day_dim where site_id=c.site_id and day=c.day)
    and exists (select from sessions_closed where site_id=c.site_id and day=c.day)
)`, siteID, day, names).Scan(&excess, &missing)
	if err != nil || !excess {
		return err
	}
	if len(missing) == 0 {
		return errNamesDiffer
	}

	// Another day can have lost its rollups but still have its visits. Count
	// those in a savepoint, without changing the accepted totals of that day.
	check, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer check.Rollback(ctx)
	for _, on := range missing {
		for _, sql := range []string{rollupSessionDimensionsSQL, rollupPathSQL} {
			if _, err := check.Exec(ctx, sql, on, []int32{siteID}); err != nil {
				return err
			}
		}
	}
	if err := check.QueryRow(ctx, "select exists ("+excessNamesSQL+")", siteID, day, names).Scan(&excess); err != nil {
		return err
	}
	if excess {
		return errNamesDiffer
	}
	return check.Rollback(ctx)
}

// shareSourcesSQL is shareDimensionsSQL for the sources $3 of cube_day, whose id is then $4. A
// visitor of several of them counts with the country, browser and so on of the first visit.
const shareSourcesSQL = `
with gone as (
  delete from cube_day where site_id=$1 and day=$2 and source_id=any($3::int[]) returning *
), stored as (
  select country, browser_id, os_id, device, sum(v_vd) as v_vd, sum(v_src) as v_src, sum(visits) as visits, sum(pageviews) as pageviews, sum(bounces) as bounces,
         sum(duration_ms) as duration_ms, sum(engagement_ms) as engagement_ms, sum(scroll_sum) as scroll_sum, sum(scroll_n) as scroll_n
  from gone group by country, browser_id, os_id, device
), counted as (
  select country, browser_id, os_id, device, count(*) as visits, count(*) filter (where first) as v_src
  from (
    select country, browser_id, os_id, device,
           row_number() over (partition by visitor_id order by coalesce(started_at,day::timestamptz), session_id)=1 as first
    from sessions_closed where site_id=$1 and day=$2 and source_id=any($3::int[])
  ) v group by country, browser_id, os_id, device
), merged as (
  select $1::int as site_id, $2::date as day, $4::int as source_id, s.country, s.browser_id, s.os_id, s.device, s.v_vd,
         least(s.v_src,coalesce(c.v_src,s.v_src)) as v_src, s.visits, s.pageviews, s.bounces, s.duration_ms, s.engagement_ms, s.scroll_sum, s.scroll_n,
         coalesce(c.visits=s.visits,false) as exact
  from stored s left join counted c using (country, browser_id, os_id, device)
)
select coalesce(jsonb_agg(to_jsonb(merged)-'exact'),'[]')::text, coalesce(bool_and(exact),true), '[]', '[]' from merged`

// dimensionSumsSQL has the sums over all names of the dimensions $3 of day $2 of site $1 that are the
// same however names share rows.
const dimensionSumsSQL = `select coalesce(string_agg(sums,' ' order by sums collate "C"),'') from (
  select concat_ws('/',dim,sum(pageviews),sum(bounces),sum(engagement_ms),sum(scroll_sum),sum(scroll_n),
    case when dim<>1 then sum(visits) end,case when dim<>1 then sum(duration_ms) end) as sums
  from rollup_day_dim where site_id=$1 and day=$2 and dim=any($3::int2[]) group by dim
  union all
  select concat_ws('/','cube',country,browser_id,os_id,device,sum(v_vd),sum(visits),sum(pageviews),sum(bounces),sum(duration_ms),sum(engagement_ms),sum(scroll_sum),sum(scroll_n))
  from cube_day where site_id=$1 and day=$2 and 0=any($3::int2[]) group by country, browser_id, os_id, device
) s`

func dimensionSums(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, dims []int16) (sums string, err error) {
	if err := tx.QueryRow(ctx, dimensionSumsSQL, siteID, day, dims).Scan(&sums); err != nil {
		return "", fmt.Errorf("sum up the names of a day: %w", err)
	}
	return sums, nil
}

// errNamesDiffer says that the rollups of a day do not have what its visits have.
var errNamesDiffer = errors.New("the names of the day do not match its visits")

// hideNames puts the names that a day must not keep into one row "Other" of rollup_day_dim and
// cube_day: those that HiddenNames has, and all that RuleFor hides without counting. All sums of
// the day stay. It notes which dimensions have changed unless this is a dry run.
//
// The numbers of the day move in the blocks and the month that hold it as well.
//
// It needs the visits. If they do not have what the rows have, it is errNamesDiffer; with accepted,
// a person has decided for the rows as they are. dryRun is for DifferingTotals, where temporary
// tables hide the real ones and nothing else can be written.
func hideNames(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, accepted, dryRun bool) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("hide names in the rollups: %w", err)
		}
	}()
	// The plan for any list of names looks at the whole list for each row.
	if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan`); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select key from detail_totals_day where site_id=$1 and day=$2 and kind=$3`, siteID, day, HiddenNames)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	hidden := make(map[string]bool, len(keys))
	for _, key := range keys {
		hidden[key] = true
	}

	names, others := map[int16][]int32{}, map[dict.Kind]int32{}
	var fewDims []int16 // names with few visitors that the list does not have
	var fewNames []int32
	if rows, err = tx.Query(ctx, storedNamesSQL, siteID, day); err != nil {
		return err
	}
	var dim int16
	var id int32
	var visitors int64
	var value string
	if _, err := pgx.ForEachRow(rows, []any{&dim, &id, &visitors, &value}, func() error {
		kind := hiddenKinds[dim]
		if value == dict.OtherValue {
			others[kind] = id
			return nil
		}
		switch rule := RuleFor(kind, value); {
		case hidden[HiddenName(kind, id)] || rule == HideName:
			names[dim] = append(names[dim], id)
		case accepted && visitors < RareVisitors && rule == CountUsers:
			fewDims, fewNames = append(fewDims, dim), append(fewNames, id)
		}
		return nil
	}); err != nil {
		return err
	}
	if len(fewDims) > 0 {
		// The visits decide which names are rare. Of a name without any nothing else is known.
		if rows, err = tx.Query(ctx, `select few.dim, few.value_id from unnest($3::int2[],$4::int[]) few(dim,value_id)
			except select names.dim, names.value_id from sessions_closed s cross join lateral `+visitNamesSQL+` where s.site_id=$1 and s.day=$2
			except select 1, step.code>>2 from sessions_closed s cross join lateral unnest(s.seq) step(code) where s.site_id=$1 and s.day=$2 and step.code>0`, siteID, day, fewDims, fewNames); err != nil {
			return err
		}
		if _, err := pgx.ForEachRow(rows, []any{&dim, &id}, func() error {
			names[dim] = append(names[dim], id)
			return nil
		}); err != nil {
			return err
		}
	}
	if len(names) == 0 && (dryRun || len(hidden) == 0) {
		return nil
	}

	var changed []int16
	var dims []int16 // one for each name, as ids and other
	var ids, other []int32
	for dim, hide := range names {
		kind := hiddenKinds[dim]
		if _, known := others[kind]; !known {
			if others[kind], err = otherName(ctx, tx, kind, dryRun); err != nil {
				return err
			}
		}
		names[dim] = append(hide, others[kind])
		changed = append(changed, dim)
		if dim == SharedSource {
			continue
		}
		for _, id := range names[dim] {
			dims, ids, other = append(dims, dim), append(ids, id), append(other, others[kind])
		}
	}
	slices.Sort(changed)
	if !dryRun {
		if err := noteSharedNames(ctx, tx, siteID, day, changed); err != nil {
			return err
		}
	}
	before, err := dimensionSums(ctx, tx, siteID, day, changed)
	if err != nil {
		return err
	}
	removed := "[]"
	share := func(table, sql string, args ...any) error {
		var merged, gone, added string
		var exact bool
		if err := tx.QueryRow(ctx, sql, append([]any{siteID, day}, args...)...).Scan(&merged, &exact, &gone, &added); err != nil {
			return err
		}
		if !exact && !accepted {
			return errNamesDiffer
		}
		if _, err := tx.Exec(ctx, `insert into `+table+` select * from jsonb_populate_recordset(null::`+table+`,$1::text::jsonb)`, merged); err != nil {
			return err
		}
		if dryRun || table == "cube_day" { // which nothing adds up
			return nil
		}
		removed = gone
		return moveSums(ctx, tx, siteID, day, gone, added, true)
	}
	if len(dims) > 0 {
		pages := names[1]
		if pages == nil {
			pages = []int32{}
		}
		if err := share("rollup_day_dim", shareDimensionsSQL, dims, ids, other, pages); err != nil {
			return err
		}
	}
	if sources := names[SharedSource]; len(sources) > 0 {
		if err := share("cube_day", shareSourcesSQL, sources, others[dict.Source]); err != nil {
			return err
		}
	}
	after, err := dimensionSums(ctx, tx, siteID, day, changed)
	if err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("%w: the sums would change", errNamesDiffer)
	}
	if dryRun {
		return nil
	}
	return checkRemainingNames(ctx, tx, siteID, day, removed)
}

// otherName returns the id of "Other" for a kind of names. A dry run cannot add it: no row has it
// then, so any other id will do.
func otherName(ctx context.Context, tx pgx.Tx, kind dict.Kind, dryRun bool) (id int32, err error) {
	find := func() error {
		return tx.QueryRow(ctx, `select id from dict where kind=$1 and value=$2`, kind, dict.OtherValue).Scan(&id)
	}
	if err = find(); !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	if dryRun {
		return -1, nil
	}
	if _, err := tx.Exec(ctx, `insert into dict(kind,value) values ($1,$2) on conflict (kind,value) do nothing`, kind, dict.OtherValue); err != nil {
		return 0, err
	}
	return id, find()
}

// hideNamesForGood is hideNames for a day that is being marked. It notes which dimensions have changed.
func hideNamesForGood(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, accepted bool) error {
	if err := hideNames(ctx, tx, siteID, day, accepted, false); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from detail_totals_day where site_id=$1 and day=$2 and kind=$3`, siteID, day, HiddenNames); err != nil {
		return fmt.Errorf("forget the names to hide: %w", err)
	}
	return nil
}

func noteSharedNames(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, changed []int16) error {
	if _, err := tx.Exec(ctx, `
insert into detail_totals_day(site_id,day,kind,key,grouped,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,exits,engaged_n,scroll_sum,scroll_n,events,converted,revenue_micros,revenue_events)
select $1,$2,$3,dim::text,true,0,0,0,0,0,0,0,0,0,0,0,0,0,0 from unnest($4::int2[]) dim
where not exists (select 1 from detail_totals_day where site_id=$1 and day=$2 and kind=$3 and key=dim::text)`, siteID, day, SharedNames, changed); err != nil {
		return fmt.Errorf("note which names share a row: %w", err)
	}
	return nil
}

// sharedBeforeSQL has the names of rollup_day_dim that share a row or do not any more: the ones that are
// only in the table now, and what "Other" had more than now.
var sharedBeforeSQL = `
with day as materialized (select * from rollup_day_dim where site_id=$1 and day=$2 and dim=any($3::int2[])),
other as (
  select b.dim, b.value_id, ` + eachCounter(`b.%[1]s-coalesce(d.%[1]s,0) as %[1]s`, ", ") + `
  from shared_before b left join day d using (dim,value_id) where (b.dim,b.value_id) in (select * from unnest($3::int2[],$4::int[]))
), same as (
  select count(*) as names from shared_before b join day d using (dim,value_id)
  where (b.dim,b.value_id) not in (select * from unnest($3::int2[],$4::int[])) and (` + eachCounter(`b.%s`, ",") + `)=(` + eachCounter(`d.%s`, ",") + `)
)
select (select coalesce(jsonb_agg(to_jsonb(o)),'[]')::text from other o),
  (select coalesce(jsonb_agg(to_jsonb(d)),'[]')::text from day d where not exists (select 1 from shared_before b where b.dim=d.dim and b.value_id=d.value_id)),
  (select names from same)=(select count(*) from shared_before)-(select count(*) from other)`

// showNames takes hideNamesForGood back: it counts the dimensions of dims again from the visits. If
// that changes more than the names that share a row, a person has accepted the stored numbers, and
// they stay as they are.
func showNames(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, dims []int16) error {
	if len(dims) == 0 {
		return nil
	}
	siteIDs := []int32{siteID}
	before, err := dimensionSums(ctx, tx, siteID, day, dims)
	if err != nil {
		return err
	}
	attempt, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer attempt.Rollback(ctx) //nolint:errcheck // after Commit it does nothing
	if slices.Contains(dims, SharedSource) {
		if _, err := attempt.Exec(ctx, `delete from cube_day where day=$1 and site_id=any($2)`, day, siteIDs); err != nil {
			return fmt.Errorf("delete cube_day: %w", err)
		}
		if _, err := attempt.Exec(ctx, cubeDaySQL, day, siteIDs); err != nil {
			return fmt.Errorf("build cube_day: %w", err)
		}
	}
	same := true
	if named := withoutDimension(dims, SharedSource); len(named) > 0 {
		others := make([]int32, len(named))
		for index, dim := range named {
			if others[index], err = otherName(ctx, attempt, hiddenKinds[dim], false); err != nil {
				return fmt.Errorf("find the shared rows: %w", err)
			}
		}
		if _, err := attempt.Exec(ctx, `create temporary table shared_before on commit drop as select * from rollup_day_dim where site_id=`+strconv.Itoa(int(siteID))+
			` and day='`+day.Format(time.DateOnly)+`' and dim in (`+dimensionList(named)+`)`); err != nil {
			return fmt.Errorf("note the shared rows: %w", err)
		}
		if err := rebuildDayDimensions(ctx, attempt, day, siteIDs, named); err != nil {
			return err
		}
		var other, names string
		if err := attempt.QueryRow(ctx, sharedBeforeSQL, siteID, day, named, others).Scan(&other, &names, &same); err != nil {
			return fmt.Errorf("compare the names of a day: %w", err)
		}
		if err := moveSums(ctx, attempt, siteID, day, names, other, false); err != nil {
			return err
		}
		if _, err := attempt.Exec(ctx, `drop table shared_before`); err != nil {
			return fmt.Errorf("forget the shared rows: %w", err)
		}
	}
	after, err := dimensionSums(ctx, attempt, siteID, day, dims)
	if err != nil {
		return err
	}
	if after != before || !same {
		slog.WarnContext(ctx, `names stay under "Other", because the visits of the day do not give the totals that a person has accepted`, "site_id", siteID, "day", day.Format(time.DateOnly))
		return attempt.Rollback(ctx)
	}
	if err := forgetSharedNames(ctx, attempt, day, siteIDs, nil); err != nil {
		return err
	}
	return attempt.Commit(ctx)
}

// A failed attempt to restore the names must leave the note for the next mark.
func forgetSharedNames(ctx context.Context, tx pgx.Tx, day time.Time, siteIDs []int32, dims []int16) error {
	_, err := tx.Exec(ctx, `delete from detail_totals_day where site_id=any($1) and day=$2 and kind=$3
		and ($4::int2[] is null or key=any($4::int2[]::text[]))`, siteIDs, day, SharedNames, dims)
	return err
}

func dimensionList(dims []int16) string {
	all := make([]string, len(dims))
	for index, dim := range dims {
		all[index] = strconv.Itoa(int(dim))
	}
	return strings.Join(all, ",")
}

// sharedDimensions returns the dimensions of SharedNames of a day.
func sharedDimensions(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (dims []int16, err error) {
	rows, err := tx.Query(ctx, `select key from detail_totals_day where site_id=$1 and day=$2 and kind=$3`, siteID, day, SharedNames)
	if err != nil {
		return nil, fmt.Errorf("read which names share a row: %w", err)
	}
	var key string
	_, err = pgx.ForEachRow(rows, []any{&key}, func() error {
		dim, err := strconv.ParseInt(key, 10, 16)
		dims = append(dims, int16(dim))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read which names share a row: %w", err)
	}
	return dims, nil
}
