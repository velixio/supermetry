package appquery

import (
	"context"
	"fmt"
	"strings"
)

// tagSample is how many of the latest events of an issue are looked at to
// choose how its tags are counted. Tests make it smaller.
var tagSample = 10000

// breakdownBits is the length of the bit masks of breakdownsQuery: one bit for
// every value that can be in the answer.
var breakdownBits = (len(breakdownDims) + maxTagKeys) * breakdownTop

// breakdownsQuery counts the events and the installs of the most frequent
// values of every breakdown in one pass over the events of an issue.
//
// Most events of an issue share a few combinations of values. So the events
// are first grouped by combination and install. The sums per value and the top
// values follow from the combinations alone. For the installs each combination
// gets a mask with one bit per top value. An install has the bits of all its
// combinations, and the installs are counted per mask. That needs no sort of
// all installs for every value, as count(distinct) does.
//
// $8 says whether the tags are counted too.
var breakdownsQuery = func() string {
	dims := strings.Join(breakdownDims, ", ")
	var values, same []string
	for i, dim := range breakdownDims {
		values = append(values, fmt.Sprintf("(%d, k.%s)", i, dim))
		same = append(same, "k."+dim+" = b."+dim)
	}
	bits := fmt.Sprintf("bit(%d)", breakdownBits)
	return `
with base as materialized (
  select ` + dims + `, case when $8::boolean then tags else '{}'::jsonb end as tags, install_hash, sum(occurrences) as n
  from app_events where ` + eventWhere + ` and issue_id = $7
  group by ` + dims + `, 7, install_hash
), combinations as materialized (
  select row_number() over () as id, c.* from (
    select ` + dims + `, tags, sum(n) as n from base group by ` + dims + `, tags) c
), vals as materialized (
  select k.id, v.dim, '' as key, v.value, k.n
  from combinations k, lateral (values ` + strings.Join(values, ", ") + `) v(dim, value) where v.value <> ''
  union all
  select k.id, ` + fmt.Sprint(len(breakdownDims)) + `, t.key, t.value, k.n from combinations k, jsonb_each_text(k.tags) t
), top as materialized (
  select (row_number() over ())::int - 1 as pos, dim, key, value, events from (
    select *, dense_rank() over (partition by dim order by key) as key_no from (
      select dim, key, value, sum(n)::bigint as events,
             row_number() over (partition by dim, key order by sum(n) desc, value) as rn
      from vals group by dim, key, value) ranked
    where rn <= ` + fmt.Sprint(breakdownTop) + `) keyed
  where key_no <= ` + fmt.Sprint(maxTagKeys) + `
), masks as materialized (
  select v.id, bit_or(set_bit(repeat('0', ` + fmt.Sprint(breakdownBits) + `)::` + bits + `, t.pos, 1)) as mask
  from vals v join top t on t.dim = v.dim and t.key = v.key and t.value = v.value group by v.id
), users as materialized (
  select mask, count(*) as n from (
    select b.install_hash, bit_or(m.mask) as mask
    from base b join combinations k on ` + strings.Join(same, " and ") + ` and k.tags = b.tags join masks m on m.id = k.id
    where b.install_hash is not null group by b.install_hash) installs
  group by mask
)
select dim, key, value, events, coalesce((select sum(u.n) from users u where get_bit(u.mask, pos) = 1), 0)::bigint
from top order by dim, key, events desc, value`
}()

// issueBreakdowns fills into with the most frequent values of every fixed
// column and of up to maxTagKeys tags. args are evArgs and the issue.
func (q *Querier) issueBreakdowns(ctx context.Context, args []any, into map[string][]Breakdown) error {
	for _, dim := range breakdownDims {
		into[dim] = []Breakdown{}
	}
	// When nearly every event has tags of its own, for example the number of a
	// request, there are no combinations to share, and counting the tags value
	// by value is faster.
	var sampled, distinct int64
	if err := q.db.QueryRow(ctx, `
select count(*), count(distinct tags) from (
  select tags from app_events where `+eventWhere+` and issue_id = $7 order by ts desc limit `+fmt.Sprint(tagSample)+`) latest`, args...).
		Scan(&sampled, &distinct); err != nil {
		return fmt.Errorf("read tags of the latest events: %w", err)
	}
	shared := distinct*2 <= sampled || sampled < int64(tagSample)
	if err := q.readBreakdowns(ctx, append(args[:len(args):len(args)], shared), into); err != nil {
		return err
	}
	if shared {
		return nil
	}
	return q.tagBreakdowns(ctx, args, into)
}

// readBreakdowns runs breakdownsQuery with settings of its own. The planner
// cannot know how many combinations there are and would join them in nested
// loops, and the groups of a big issue do not fit into the default memory. The
// places for reports bound how many of these run at once.
func (q *Querier) readBreakdowns(ctx context.Context, args []any, into map[string][]Breakdown) error {
	const set = `select set_config('work_mem', $1, true), set_config('jit', $2, true), set_config('enable_nestloop', $3, true),
  set_config('enable_mergejoin', $4, true), set_config('parallel_tuple_cost', $5, true)`
	var before, ignored [5]string
	if err := q.db.QueryRow(ctx, `select current_setting('work_mem'), current_setting('jit'), current_setting('enable_nestloop'),
  current_setting('enable_mergejoin'), current_setting('parallel_tuple_cost')`).
		Scan(&before[0], &before[1], &before[2], &before[3], &before[4]); err != nil {
		return fmt.Errorf("read settings: %w", err)
	}
	if err := q.db.QueryRow(ctx, set, "64MB", "off", "off", "off", "0.01").
		Scan(&ignored[0], &ignored[1], &ignored[2], &ignored[3], &ignored[4]); err != nil {
		return fmt.Errorf("change settings: %w", err)
	}
	rows, err := q.db.Query(ctx, breakdownsQuery, args...)
	if err != nil {
		return fmt.Errorf("read breakdowns: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var dim int
		var key string
		var b Breakdown
		if err := rows.Scan(&dim, &key, &b.Value, &b.Events, &b.Users); err != nil {
			return err
		}
		name := "tag:" + key
		if dim < len(breakdownDims) {
			name = breakdownDims[dim]
		}
		into[name] = append(into[name], b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read breakdowns: %w", err)
	}
	// The statements after this one share the transaction.
	if err := q.db.QueryRow(ctx, set, before[0], before[1], before[2], before[3], before[4]).
		Scan(&ignored[0], &ignored[1], &ignored[2], &ignored[3], &ignored[4]); err != nil {
		return fmt.Errorf("restore settings: %w", err)
	}
	return nil
}
