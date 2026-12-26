package appquery

import (
	"context"
	"fmt"
	"strings"
)

// tagSample is the part of the groups in the base of breakdownsQuery that is
// counted to choose how the tags of an issue are counted: one of so many.
const tagSample = 64

// sharedBy is how many events such a group has on average, at least, if the
// tags are counted by combination.
const sharedBy = 4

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
	return q.breakdownsBy(ctx, args, into, q.sharedTags)
}

// breakdownsBy asks sharedTags which of the two ways to count tags is faster.
// The numbers are the same.
func (q *Querier) breakdownsBy(ctx context.Context, args []any, into map[string][]Breakdown, sharedTags func(context.Context, []any) (bool, error)) error {
	for _, dim := range breakdownDims {
		into[dim] = []Breakdown{}
	}
	restore, err := q.setForBreakdowns(ctx)
	if err != nil {
		return err
	}
	shared, err := sharedTags(ctx, args)
	if err != nil {
		return err
	}
	if err := q.readBreakdowns(ctx, append(args[:len(args):len(args)], shared), into); err != nil {
		return err
	}
	if err := restore(); err != nil || shared {
		return err
	}
	return q.tagBreakdowns(ctx, args, into)
}

// Keep the sampling expression behind offset 0 so PostgreSQL evaluates it
// only once per event. Unsampled events form one group with null tags, which
// contributes to the number of events but not to count(tags).
var sharedTagsQuery = func() string {
	hash := "jsonb_hash(tags) # case when install_hash <> '' then get_byte(install_hash, 0) else 0 end"
	columns := append([]string{"tags", "install_hash"}, breakdownDims...)
	var keys, positions []string
	for _, dim := range breakdownDims {
		hash = "hashtextextended(" + dim + ", " + hash + ")"
	}
	for i, column := range columns {
		keys = append(keys, "case when sampled then "+column+" end as "+column)
		positions = append(positions, fmt.Sprint(i+1))
	}
	return `
select coalesce(sum(n), 0)::bigint, count(tags) from (
  select ` + strings.Join(keys, ", ") + `, count(*) as n
  from (
    select ` + strings.Join(columns, ", ") + `, (` + hash + `) % ` + fmt.Sprint(tagSample) + ` = 0 as sampled
    from app_events where ` + eventWhere + ` and issue_id = $7 offset 0) events
  group by ` + strings.Join(positions, ", ") + `) counted`
}()

// sharedTags reports whether enough events share a combination and install
// to count tags by combination. All events of the period are read, because
// a part of it can differ from the rest.
func (q *Querier) sharedTags(ctx context.Context, args []any) (bool, error) {
	var events, groups int64
	if err := q.db.QueryRow(ctx, sharedTagsQuery, args...).Scan(&events, &groups); err != nil {
		return false, fmt.Errorf("count the tags of an issue: %w", err)
	}
	return groups*tagSample*sharedBy <= events, nil
}

// setForBreakdowns gives the next statements settings of their own and returns
// the function that sets them back, because all statements of a request share a
// transaction. The planner cannot know how many combinations there are and
// would join them in nested loops. With the default of 4MB for work_mem the
// groups of a big issue go to disk, which takes twice as long; more than 16MB
// is not worth it, because every step of every worker may use that much.
func (q *Querier) setForBreakdowns(ctx context.Context) (restore func() error, err error) {
	set := func(jit, nestloop, mergejoin, tupleCost, memory string) error {
		var ignored [5]string
		if err := q.db.QueryRow(ctx, `select set_config('jit', $1, true), set_config('enable_nestloop', $2, true),
  set_config('enable_mergejoin', $3, true), set_config('parallel_tuple_cost', $4, true), set_config('work_mem', $5, true)`, jit, nestloop, mergejoin, tupleCost, memory).
			Scan(&ignored[0], &ignored[1], &ignored[2], &ignored[3], &ignored[4]); err != nil {
			return fmt.Errorf("change settings: %w", err)
		}
		return nil
	}
	var jit, nestloop, mergejoin, tupleCost, memory, more string
	if err := q.db.QueryRow(ctx, `select current_setting('jit'), current_setting('enable_nestloop'),
  current_setting('enable_mergejoin'), current_setting('parallel_tuple_cost'), current_setting('work_mem'),
  case when pg_size_bytes(current_setting('work_mem')) < pg_size_bytes('16MB') then '16MB' else current_setting('work_mem') end`).
		Scan(&jit, &nestloop, &mergejoin, &tupleCost, &memory, &more); err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	return func() error { return set(jit, nestloop, mergejoin, tupleCost, memory) }, set("off", "off", "off", "0.01", more)
}

func (q *Querier) readBreakdowns(ctx context.Context, args []any, into map[string][]Breakdown) error {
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
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read breakdowns: %w", err)
	}
	return nil
}
