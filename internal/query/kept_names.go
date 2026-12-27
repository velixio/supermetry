package query

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/dict"
)

// totalsNames is how many names a kind has on one day, for each currency. A report shows no
// more rows. Intake stops at 10,000 names of a kind a day, and each server counts for itself.
var totalsNames = 1000

// hiddenNames are the ids of dict that get no row of their own in the totals of a day.
type hiddenNames map[dict.Kind]map[int32]bool

// nameColumns are where visits and events have the names of a kind.
var nameColumns = []struct {
	table string
	kind  dict.Kind
	name  string
}{
	{"sessions_closed", dict.Source, "source_id"}, {"sessions_closed", dict.Source, "utm_source_id"}, {"sessions_closed", dict.Medium, "utm_medium_id"},
	{"sessions_closed", dict.Campaign, "campaign_id"}, {"sessions_closed", dict.UTMContent, "utm_content_id"}, {"sessions_closed", dict.UTMTerm, "utm_term_id"},
	{"custom_closed", dict.EventName, "name_id"}, {"custom_closed", dict.Source, "event_source_id"}, {"custom_closed", dict.Source, "event_utm_source_id"},
	{"custom_closed", dict.Medium, "event_raw_utm_medium_id"}, {"custom_closed", dict.Campaign, "event_utm_campaign_id"},
	{"custom_closed", dict.UTMContent, "event_utm_content_id"}, {"custom_closed", dict.UTMTerm, "event_utm_term_id"},
}

// pagesSQL has the pages of a visit: those it opened, and where it began and ended, which can be on the
// day before.
const pagesSQL = "unnest(seq||array[entry_path<<2,exit_path<<2]) page(code)"

// findHiddenNames returns the names and pages of a day that could lead to a person: those that
// closer.RuleFor hides, and of those it wants counted the ones that fewer than closer.RareVisitors used
// in the retention period that begins with the day. Of that period all visits are there when the day is
// old enough to lose its own. What was before it does not count, since it can be gone already, and then
// writing the totals of the day once more would give something else.
//
// A visitor of a website is another one on each day, as in all reports, unless it is identified.
func findHiddenNames(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (hiddenNames, error) {
	through, err := closer.NamesThrough(ctx, tx, siteID, day)
	if err != nil {
		return nil, err
	}
	// The plan of a statement for any list of names looks at the whole list for each row.
	for _, setting := range []string{`set local plan_cache_mode = force_custom_plan`, `set local work_mem = '128MB'`} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("look for rare names: %w", err)
		}
	}
	hidden := hiddenNames{}
	hide := func(kind dict.Kind, id int32) {
		if hidden[kind] == nil {
			hidden[kind] = map[int32]bool{}
		}
		hidden[kind][id] = true
	}
	rare := map[dict.Kind][]int32{}
	if err := usedNames(ctx, tx, siteID, day, day, nil, func(kind dict.Kind, id int32, name string, visitors int64) {
		switch rule := closer.RuleFor(kind, name); {
		case rule == closer.HideName:
			hide(kind, id)
		case rule == closer.CountUsers && visitors < closer.RareVisitors:
			rare[kind] = append(rare[kind], id)
		}
	}); err != nil {
		return nil, err
	}
	rarest := func(to time.Time, names map[dict.Kind][]int32) (map[dict.Kind][]int32, error) {
		left := map[dict.Kind][]int32{}
		return left, usedNames(ctx, tx, siteID, day, to, names, func(kind dict.Kind, id int32, _ string, visitors int64) {
			if visitors < closer.RareVisitors {
				left[kind] = append(left[kind], id)
			}
		})
	}
	// There are many pages, and only few of them need a count.
	var pages []int32
	if err := usedPages(ctx, tx, siteID, day, func(id int32, path string) {
		switch closer.RuleFor(dict.Path, path) {
		case closer.HideName:
			hide(dict.Path, id)
		case closer.CountUsers:
			pages = append(pages, id)
		}
	}); err != nil {
		return nil, err
	}
	if len(pages) > 0 {
		left, err := rarest(day, map[dict.Kind][]int32{dict.Path: pages})
		if err != nil {
			return nil, err
		}
		if len(left[dict.Path]) > 0 {
			rare[dict.Path] = left[dict.Path]
		}
	}
	// Most names have enough visitors after a few days, so few are left for the long way.
	for to := day; len(rare) > 0 && to.Before(through); {
		to = day.AddDate(0, 0, 4*daysInclusive(day, to)-1)
		if to.After(through) {
			to = through
		}
		if rare, err = rarest(to, rare); err != nil {
			return nil, err
		}
	}
	for kind, ids := range rare {
		for _, id := range ids {
			hide(kind, id)
		}
	}
	return hidden, nil
}

// writeHiddenNames notes the hidden names that rollups have as well, so that the mark hides the same
// ones there, see closer.HiddenNames.
func writeHiddenNames(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, hidden hiddenNames) error {
	var keys []string
	for _, kind := range []dict.Kind{dict.Path, dict.Source, dict.Medium, dict.Campaign} {
		for id := range hidden[kind] {
			keys = append(keys, closer.HiddenName(kind, id))
		}
	}
	if _, err := tx.Exec(ctx, "insert into detail_totals_day(site_id, day, kind, key, "+totalsColumns+") select $1, $2::date, $3, key"+strings.Repeat(", 0", strings.Count(totalsColumns, ",")+1)+
		" from unnest($4::text[]) key", siteID, dateParam(day), closer.HiddenNames, keys); err != nil {
		return fmt.Errorf("note the names to hide: %w", err)
	}
	return nil
}

// usedPages calls each for the pages of the visits of a day.
func usedPages(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time, each func(id int32, path string)) error {
	rows, err := tx.Query(ctx, `select d.id, d.value from (select distinct code>>2 as id from sessions_closed cross join lateral `+pagesSQL+`
  where site_id=$1 and day=$2 and code>0) used join dict d on d.kind=$3 and d.id=used.id`, siteID, dateParam(day), dict.Path)
	if err != nil {
		return fmt.Errorf("read the pages of a day: %w", err)
	}
	var id int32
	var path string
	if _, err := pgx.ForEachRow(rows, []any{&id, &path}, func() error {
		each(id, path)
		return nil
	}); err != nil {
		return fmt.Errorf("read the pages of a day: %w", err)
	}
	return nil
}

// usedNames calls each for the names that visits or events of the days have, with the number of
// their visitors. With only it does so for those ids, and leaves out the names themselves. Pages are
// only counted with only.
func usedNames(ctx context.Context, tx pgx.Tx, siteID int32, from, to time.Time, only map[dict.Kind][]int32, each func(kind dict.Kind, id int32, name string, visitors int64)) error {
	builder := &sqlBuilder{}
	of := "site_id=" + builder.arg(siteID) + " and day between " + builder.arg(dateParam(from)) + "::date and " + builder.arg(dateParam(to)) + "::date"
	lists := map[dict.Kind]string{}
	for kind, ids := range only {
		lists[kind] = builder.arg(ids) + "::int[]"
	}
	var used []string
	for _, column := range nameColumns {
		condition := column.name + "<>0"
		if only != nil {
			if lists[column.kind] == "" {
				continue
			}
			condition = column.name + "=any(" + lists[column.kind] + ")"
		}
		used = append(used, "select "+strconv.Itoa(int(column.kind))+", "+column.name+", day, visitor_id, session_id from "+column.table+" where "+of+" and "+condition)
	}
	if lists[dict.Path] != "" {
		used = append(used, "select "+strconv.Itoa(int(dict.Path))+", code>>2, day, visitor_id, session_id from sessions_closed cross join lateral "+pagesSQL+" where "+of+" and code>0 and code>>2=any("+lists[dict.Path]+")")
	}
	name, join := "''", ""
	if only == nil {
		name, join = "coalesce(d.value,'')", " left join dict d on d.kind=counted.kind and d.id=counted.id"
	}
	// Only sessions that used the name can identify its visitors. A visitor with
	// conflicting profiles cannot establish another distinct person.
	rows, err := tx.Query(ctx, `with used(kind,id,day,visitor_id,session_id) as (
  `+strings.Join(used, " union all ")+`
), people as (
  select u.kind, u.id, u.visitor_id, min(s.profile_id) as first_profile, max(s.profile_id) as last_profile
  from used u left join (select day,visitor_id,session_id,profile_id from sessions_closed where `+of+` and profile_id is not null) s using (day,visitor_id,session_id)
  group by u.kind, u.id, u.visitor_id
), counted as (
  select kind, id, greatest(count(distinct first_profile) filter (where first_profile=last_profile),
    bool_or(first_profile is not null)::int) + count(*) filter (where first_profile is null) as visitors
  from people group by kind,id
) select counted.kind::int2, counted.id, `+name+`, counted.visitors from counted`+join, builder.args...)
	if err != nil {
		return fmt.Errorf("count the visitors of names: %w", err)
	}
	var kind int16
	var id int32
	var value string
	var visitors int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &value, &visitors}, func() error {
		each(dict.Kind(kind), id, value, visitors)
		return nil
	}); err != nil {
		return fmt.Errorf("count the visitors of names: %w", err)
	}
	return nil
}

// ownRows returns the values of a breakdown of one day that keep a row of their own, or nil
// when all do. The others share the row "Other", so the sum of a day stays what it was:
//
//   - names of hidden;
//   - names beyond totalsNames, those with the least;
//   - for revenue, every value with a single order, also "no campaign" and a channel, because
//     its amount would be that of the order. If "Other" then has one order itself, the value
//     with the next fewest joins it. If the day has only one order, it is under "Other".
func ownRows(ctx context.Context, tx pgx.Tx, req Normalized, hidden hiddenNames) ([]string, error) {
	kind, revenue := dimensionDefs[req.Dimensions[0]].kind, hasRevenueMetric(req.Metrics)
	if kind == nil && !revenue {
		return nil, nil // channels are not names
	}
	part := Part{Route: RouteClosed, From: req.From, To: req.To}
	querySQL, args, err := buildClosedSQL(req, part)
	if err != nil {
		return nil, fmt.Errorf("count names: %w", err)
	}
	other := "value='" + dict.OtherValue + "'"
	if kind != nil {
		other = "value=(select id::text from dict where kind=" + strconv.Itoa(int(*kind)) + " and value='" + dict.OtherValue + "')"
	}
	order := "visits+events desc"
	if revenue {
		order = "revenue_micros desc, events desc"
	}
	type row struct {
		value  string
		other  bool
		orders int64
	}
	rows, err := tx.Query(ctx, "select value, coalesce("+other+",false) from ("+querySQL+") answer(value, "+totalsColumns+") order by "+order+`, length(value), value collate "C"`, args...)
	if err != nil {
		return nil, fmt.Errorf("count names: %w", err)
	}
	all, err := pgx.CollectRows(rows, func(collected pgx.CollectableRow) (r row, err error) {
		err = collected.Scan(&r.value, &r.other)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("count names: %w", err)
	}
	if revenue {
		orders, err := ordersByName(ctx, tx, req, part)
		if err != nil {
			return nil, err
		}
		for index := range all {
			all[index].orders = orders[all[index].value]
		}
	}

	var own, shared []row
	names := 0
	for _, r := range all {
		switch {
		case r.other || r.orders == 1:
			shared = append(shared, r)
		case kind == nil || r.value == "0": // no name
			own = append(own, r)
		default:
			if id, err := strconv.ParseInt(r.value, 10, 32); err != nil {
				return nil, fmt.Errorf("count names: %w", err)
			} else if hidden[*kind][int32(id)] {
				shared = append(shared, r)
				continue
			}
			own = append(own, r)
			names++
		}
	}
	for index := len(own) - 1; names >= totalsNames; index-- { // one place is for "Other"
		if r := own[index]; r.value != "0" {
			own, shared = slices.Delete(own, index, index+1), append(shared, r)
			names--
		}
	}
	single := int64(0)
	for _, r := range shared {
		single += r.orders
	}
	if single == 1 {
		next := -1
		for index, r := range own {
			if r.orders > 0 && (next < 0 || r.orders <= own[next].orders) {
				next = index
			}
		}
		if next >= 0 {
			own, shared = slices.Delete(own, next, next+1), append(shared, own[next])
		}
	}
	if len(shared) == 0 || len(shared) == 1 && shared[0].other {
		return nil, nil
	}
	values := make([]string, len(own))
	for index, r := range own {
		values[index] = r.value
	}
	return values, nil
}

// ordersByName counts the events that change the revenue of a day, by the value of the
// dimension of req. A refund does so as well: beside it, one order is not to be told.
func ordersByName(ctx context.Context, tx pgx.Tx, req Normalized, part Part) (map[string]int64, error) {
	querySQL, args, err := customClosedSQL(req, part, []string{"count(*) filter (where c.revenue_micros<>0)"})
	if err != nil {
		return nil, fmt.Errorf("count orders: %w", err)
	}
	rows, err := tx.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, fmt.Errorf("count orders: %w", err)
	}
	orders := map[string]int64{}
	var value string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&value, &count}, func() error {
		orders[value] = count
		return nil
	}); err != nil {
		return nil, fmt.Errorf("count orders: %w", err)
	}
	return orders, nil
}
