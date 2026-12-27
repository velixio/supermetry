package closer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// comparedTables are the totals of a day that closing it writes, and the stored totals that
// WriteDetailTotals writes.
var comparedTables = []string{"rollup_day", "rollup_day_dim", "cube_day", "visitor_day", "verified_page_day", "detail_totals_day"}

// RawEvents is the name for raw rows that the totals are not proven to have, see DifferingTotals.
const RawEvents = "events"

// Comparison is what DifferingTotals has found, all in the same state of the database.
type Comparison struct {
	Differ  []string // tables with other numbers than the visits, or RawEvents
	Version int      // of the day
	Seen    string   // see Seen
	Stored  bool     // detail_totals_day has rows of the day
}

// DifferingTotals builds all totals of a closed day once more from its visits, next to the
// stored ones, and says which tables do not have the same, row by row. It
// also compares the blocks and the month that hold the day with their parts, because a day
// without its visits is never counted again. With raw rows that are not proven to be counted,
// "events" is one of the names. It also tries whether names can be hidden in the rollups
// without changing a sum, see hideNames. writeDetails writes detail_totals_day in the transaction it gets.
//
// It changes nothing: temporary tables with the names of the real ones take what the
// statements write. A statement that would write to a real table is an error.
func DifferingTotals(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time, writeDetails func(context.Context, pgx.Tx) error) (found Comparison, err error) {
	day = date(day)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return Comparison{}, fmt.Errorf("compare totals: %w", err)
	}
	defer conn.Release()
	// A statement that this connection has prepared before goes on with the real table, also
	// when a temporary one hides it.
	if err := conn.Conn().DeallocateAll(ctx); err != nil {
		return Comparison{}, fmt.Errorf("compare totals: %w", err)
	}
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		// Before the temporary tables hide the real ones. No statement after them is the same.
		var notCounted int64
		var sums []string
		if found.Version, found.Seen, notCounted, sums, err = seen(ctx, tx, siteID, day); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select exists (select 1 from detail_totals_day where site_id=$1 and day=$2 and kind='total')`, siteID, day).Scan(&found.Stored); err != nil {
			return fmt.Errorf("look for the stored totals: %w", err)
		}
		stored := map[string]string{}
		for _, table := range comparedTables {
			var name string
			if err := tx.QueryRow(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.oid=$1::text::regclass`, table).Scan(&name); err != nil {
				return fmt.Errorf("find %s: %w", table, err)
			}
			stored[table] = name
			if _, err := tx.Exec(ctx, `create temporary table `+table+` (like `+name+` including defaults) on commit drop`); err != nil {
				return fmt.Errorf("prepare the comparison of %s: %w", table, err)
			}
		}
		for _, setting := range []string{`set transaction read only`, `set local enable_nestloop = off`, `set local enable_mergejoin = off`, `set local work_mem = '128MB'`} {
			if _, err := tx.Exec(ctx, setting); err != nil {
				return err
			}
		}
		siteIDs := []int32{siteID}
		for _, sql := range []string{rollupDaySQL, rollupSessionDimensionsSQL, rollupPathSQL, cubeDaySQL, visitorDaySQL} {
			if _, err := tx.Exec(ctx, sql, day, siteIDs); err != nil {
				return fmt.Errorf("count the visits again: %w", err)
			}
		}
		if err := rebuildVerifiedPageDay(ctx, tx, day, siteIDs); err != nil {
			return err
		}
		// Writing the totals leaves the notes of an earlier mark in place.
		if _, err := tx.Exec(ctx, `insert into pg_temp.detail_totals_day select * from `+stored["detail_totals_day"]+` where site_id=$1 and day=$2 and kind=$3`, siteID, day, SharedNames); err != nil {
			return err
		}
		if err := writeDetails(ctx, tx); err != nil {
			return err
		}
		for _, table := range comparedTables {
			rows := `(select * from ` + stored[table] + ` where site_id=$1 and day=$2)`
			counted := `(select * from pg_temp.` + table + `)`
			var other bool
			if err := tx.QueryRow(ctx, `select exists (`+rows+` except all `+counted+`) or exists (`+counted+` except all `+rows+`)`, siteID, day).Scan(&other); err != nil {
				return fmt.Errorf("compare %s: %w", table, err)
			}
			if other {
				found.Differ = append(found.Differ, table)
			}
		}
		if notCounted > 0 {
			found.Differ = append(found.Differ, RawEvents)
		}
		found.Differ = append(found.Differ, sums...)
		// What the mark will do with the names, here with the temporary tables. If something
		// differs already, a person decides about that first.
		if err := hideNames(ctx, tx, siteID, day, false, true); errors.Is(err, errNamesDiffer) {
			if !slices.Contains(found.Differ, "rollup_day_dim") {
				found.Differ = append(found.Differ, "rollup_day_dim")
			}
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return Comparison{}, fmt.Errorf("compare the totals of site %d on %s: %w", siteID, day.Format(time.DateOnly), err)
	}
	return found, nil
}

// sumDifferences compares each block that holds the day with its two halves, and the month with its
// days. For each of the two it returns a check sum of every name whose numbers are not the
// same, or "" if there is none. It stays the same when a day in them moves numbers to another name.
func sumDifferences(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (blocks, month string, err error) {
	if err := tx.QueryRow(ctx, sumDifferencesSQL, siteID, day).Scan(&blocks, &month); err != nil {
		return "", "", fmt.Errorf("compare the blocks and the month: %w", err)
	}
	return blocks, month, nil
}

var sumDifferencesSQL = `
with done as materialized (
  select d.k, d.start_day from rollup_block_done d join (` + blocksOfDaySQL + `) held using (k,start_day) where d.site_id=$1
), month_done as materialized (
  select month from rollup_month_done where site_id=$1 and month=date_trunc('month',$2::date::timestamp)::date
), numbers as (
  select k, true as whole, dim, value_id, ` + sumColumns + ` from rollup_block_dim join done using (k,start_day) where site_id=$1
  union all
  select done.k, false, dim, value_id, ` + eachCounter("-%s", ", ") + ` from done join rollup_block_dim half
    on half.site_id=$1 and half.k=done.k-1 and half.start_day=any(array[done.start_day,done.start_day+(1<<(done.k-1))])
  union all
  select done.k, false, dim, value_id, ` + eachCounter("-%s", ", ") + ` from done join rollup_day_dim on site_id=$1 and day=any(array[start_day,start_day+1]) where done.k=1
  union all
  select 0::smallint, true, dim, value_id, ` + sumColumns + ` from rollup_month_dim join month_done using (month) where site_id=$1
  union all
  select 0::smallint, false, dim, value_id, ` + eachCounter("-%s", ", ") + ` from month_done join rollup_day_dim on site_id=$1 and day>=month and day<(month+interval '1 month')::date
), differ as (
  select k, encode(sha256(convert_to(jsonb_build_array(k,dim,value_id,bool_or(whole),bool_and(whole),` + eachCounter("sum(%s)", ",") + `)::text,'UTF8')),'hex') as row
  from numbers group by k, dim, value_id
  having bool_or(whole)=bool_and(whole) or ` + eachCounter("sum(%s)<>0", " or ") + `
)
select ` + checkSumWhere("k>0") + `, ` + checkSumWhere("k=0") + ` from differ`

func checkSumWhere(condition string) string {
	return `coalesce(encode(sha256(convert_to(string_agg(row,'' order by row collate "C") filter (where ` + condition + `),'UTF8')),'hex'),'')`
}

// checksumColumns are the totals of a day that its check sum covers. A check sum is compared
// years later by another version: a column that comes later belongs here only with a new
// checksumVersion, and sums of the earlier one have to stay comparable.
// Keep the null slot for sum_caps. Caps belong to blocks and months and can go
// when another day is closed, without changing any total of this day.
var checksumColumns = []struct{ table, columns string }{
	{"rollup_day", "visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n"},
	{"rollup_day_dim", "dim,value_id,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n,engaged_n"},
	{"cube_day", "source_id,country,browser_id,os_id,device,v_vd,v_src,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n"},
	{"visitor_day", "country,browser_id,os_id,device,visitors,visits,pageviews,bounces,duration_ms,engagement_ms"},
	{"verified_page_day", "path_sanitizer_version,path_policy_id,path_id,visitors,visits,pageviews"},
	{"detail_totals_day", "kind,currency,key,grouped,encode(definition,'hex'),visitors,visits,pageviews,bounces,duration_ms,engagement_ms,exits,engaged_n,scroll_sum,scroll_n,events,converted,revenue_micros,revenue_events,null::jsonb"},
}

const checksumVersion = "1"

// checksumSQL is the check sum of all totals of day $2 of site $1.
var checksumSQL = checksumOf()

func checksumOf(leftOut ...string) string {
	sql := ""
	for _, part := range checksumColumns {
		if slices.Contains(leftOut, part.table) {
			continue
		}
		if sql != "" {
			sql += " union all "
		}
		sql += `select encode(sha256(convert_to(jsonb_build_array('` + part.table + `',` + part.columns + `)::text,'UTF8')),'hex') as row from ` + part.table + ` where site_id=$1 and day=$2`
	}
	return `select '` + checksumVersion + `:'||encode(sha256(convert_to(coalesce(string_agg(row,'' order by row collate "C"),''),'UTF8')),'hex') from (` + sql + `) rows`
}

// blocksOfDaySQL has the starts of the blocks that hold day $2, by level. A day is counted from
// 1970-01-01, see containingDayBlock.
var blocksOfDaySQL = fmt.Sprintf(`select k::smallint as k, date '1970-01-01'+(((($2::date-date '1970-01-01')>>k)<<k)) as start_day from generate_series(1,%d) k`, maxDayBlockLevel)

// doneSQL has which blocks and month that hold day $2 of site $1 are complete.
var doneSQL = `select coalesce(string_agg(done,',' order by done collate "C"),'') from (
  select 'month' as done from rollup_month_done where site_id=$1 and month=date_trunc('month',$2::date::timestamp)::date
  union all select 'block '||k from rollup_block_done join (` + blocksOfDaySQL + `) w using (k,start_day) where site_id=$1
) d`

const sumColumns = `visitors,visits,pageviews,bounces,duration_ms,engagement_ms,engaged_n,scroll_sum,scroll_n`

// seenSQL is the version of day $2 of site $1 and a check sum of what a person decides about: the
// totals that closing the day writes, how the blocks and the month that hold it differ from their
// parts ($4), and the visits that are there. $3 is how many of them no total is proven to have.
// detail_totals_day is not part of it, because those of a day that keeps its visits are deleted.
// Neither are the numbers of the other days: marking one of them moves its names to "Other".
var seenSQL = `select d.version, encode(sha256(convert_to(concat_ws('/', (` + checksumOf("detail_totals_day") + `), (` + doneSQL + `), (` + visitCountsSQL + `), $3::bigint, $4::text),'UTF8')),'hex')
from day_close d where d.site_id=$1 and d.day=$2`

// Seen returns the version of a closed day and a check sum of its totals and visits. As long as
// both are the same, a decision about the day is about what somebody has seen. The check sum also
// changes when a later day completes a block that holds this one.
func Seen(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (version int, sum string, err error) {
	version, sum, _, _, err = seen(ctx, tx, siteID, day)
	return version, sum, err
}

// seen also returns how many visits no total is proven to have, and which sums differ from their parts.
func seen(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (version int, sum string, notCounted int64, differ []string, err error) {
	if notCounted, err = notCountedVisits(ctx, tx, siteID, day); err != nil {
		return 0, "", 0, nil, err
	}
	blocks, month, err := sumDifferences(ctx, tx, siteID, date(day))
	if err != nil {
		return 0, "", 0, nil, err
	}
	if blocks != "" {
		differ = append(differ, "rollup_block_dim")
	}
	if month != "" {
		differ = append(differ, "rollup_month_dim")
	}
	if err := tx.QueryRow(ctx, seenSQL, siteID, date(day), notCounted, blocks+"/"+month).Scan(&version, &sum); err != nil {
		return 0, "", 0, nil, fmt.Errorf("sum up what a day has: %w", err)
	}
	return version, sum, notCounted, differ, nil
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// TotalsChecksum returns the check sum of all totals of a day. It is equal as long as none of
// them changes.
func TotalsChecksum(ctx context.Context, db rowQuerier, siteID int32, day time.Time) (sum string, err error) {
	if err := db.QueryRow(ctx, checksumSQL, siteID, date(day)).Scan(&sum); err != nil {
		return "", fmt.Errorf("sum up the totals of a day: %w", err)
	}
	return sum, nil
}
