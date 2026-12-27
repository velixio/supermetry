package query

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/dict"
	platformgoals "supermetry/internal/platform/goals"
	"supermetry/internal/retention"
)

// detail_totals_day answers a report for closed days whose single visits are removed. Each
// kind is the answer of one request for one day, written with the SQL that the report uses
// while the visits are there. So a kept report shows the same numbers before and after.
//
// A request that has no kind is refused for such days: a part of the answer would look like
// all of it.
const (
	totalsAll               = "total"              // all visits, with their events
	totalsRevenue           = "revenue"            // events with an amount
	totalsRevenueAttributed = "revenue_attributed" // those with a source of their own
	totalsRevenueLeftOut    = "revenue_left_out"   // there are some without one
	totalsGoal              = "goal"               // visits that reach a goal
	totalsGoalRevenue       = "goal_revenue"       // amounts of the events that reach a goal
	totalsAllGoals          = "goals"              // visits that reach any goal, each once
	totalsRevenueBy         = "revenue_by_"        // and the dimension
)

const totalsVisitColumns = "visitors, visits, pageviews, bounces, duration_ms, engagement_ms, exits, engaged_n, scroll_sum, scroll_n, events, converted"
const totalsColumns = totalsVisitColumns + ", revenue_micros, revenue_events"

var (
	// The dimensions with a kind of their own, for visits or events and for revenue.
	totalsDimensions        = []string{"channel", "utm_source", "utm_medium", "utm_campaign", "utm_content", "utm_term", "event"}
	totalsRevenueDimensions = []string{"event", "source", "channel", "utm_campaign"}
)

// totalsKind is where detail_totals_day has the answer of a request.
type totalsKind struct {
	kind, currency string
	goalID         int64 // of a goal_id filter
}

// totalsKindOf returns the kind that answers req, which may also be split by day.
func totalsKindOf(req Normalized) (totalsKind, bool) {
	var result totalsKind
	for _, filter := range req.Filters {
		switch {
		case filter.Dimension == "revenue_currency" && (result.currency == "" || result.currency == filter.Values[0]):
			result.currency = filter.Values[0]
		case filter.Dimension == "goal_id" && result.goalID == 0:
			id, err := strconv.ParseInt(filter.Values[0], 10, 64)
			if err != nil {
				return totalsKind{}, false
			}
			result.goalID = id
		default:
			return totalsKind{}, false
		}
	}
	dimension := ""
	for _, name := range req.Dimensions {
		if name == "time" {
			continue
		}
		if dimension != "" {
			return totalsKind{}, false
		}
		dimension = name
	}
	revenue := hasRevenueMetric(req.Metrics)
	switch {
	case dimension == "goal" || dimension == "" && result.goalID != 0:
		if dimension == "goal" && result.goalID != 0 || req.EventAttribution {
			return totalsKind{}, false
		}
		result.kind = totalsGoal
		if revenue {
			result.kind = totalsGoalRevenue
		}
	case result.goalID != 0:
		return totalsKind{}, false
	case revenue && dimension == "":
		result.kind = totalsRevenue
		if req.EventAttribution {
			result.kind = totalsRevenueAttributed
		}
	case revenue && slices.Contains(totalsRevenueDimensions, dimension):
		result.kind = totalsRevenueBy + dimension
	case !revenue && !req.EventAttribution && dimension == "":
		result.kind = totalsAll
	case !revenue && slices.Contains(totalsDimensions, dimension):
		result.kind = dimension
	default:
		return totalsKind{}, false
	}
	return result, true
}

// goalDefinitionHash covers what a goal counts, not how it is called.
func goalDefinitionHash(goal platformgoals.Goal) []byte {
	encoded, _ := json.Marshal([]any{goal.Kind, goal.Match, goal.Value, goal.PropKey, goal.PropValue, goal.ScrollThreshold})
	sum := sha256.Sum256(encoded)
	return sum[:]
}

func allGoalsHash(definitions map[int64]platformgoals.Goal) []byte {
	hash := sha256.New()
	for _, id := range slices.Sorted(maps.Keys(definitions)) {
		fmt.Fprintf(hash, "%d:%x;", id, goalDefinitionHash(definitions[id]))
	}
	return hash.Sum(nil)
}

// Why there is no number for a goal although other reports have one for the same days.
var (
	errGoalChanged  = errors.New("the goal was added or changed after the details of this range were removed, so there is no number for it")
	errGoalsChanged = errors.New("a goal was added, changed or deleted after the details of this range were removed, so there is no number for all goals together")
)

// ErrFinalTotals refuses to count a day again whose single visits are removed.
var ErrFinalTotals = errors.New("the totals of the day are final, because its single visits are removed")

// WriteDetailTotals replaces the rows of detail_totals_day for one closed day of a site with
// what its visits and events say, and returns the version of the day that they belong to.
//
// It can take seconds, so it does not hold the lock of the job that closes days, which late
// events wait for as well. Until the day is marked nobody reads the rows, and only
// closer.MarkDetailsRemoved may mark it: that this version is still the one of the day does
// not say that nobody has deleted some of its visits.
func (e *Engine) WriteDetailTotals(ctx context.Context, siteID int32, day time.Time) (version int, err error) {
	conn, err := e.pool.Acquire(ctx)
	if err != nil {
		return 0, fmt.Errorf("write detail totals: %w", err)
	}
	defer conn.Release()
	// One writer for each project, and an erase of the project waits for it. The lock is not
	// one of the transaction, because the snapshot has to begin after it: a second writer
	// sees and replaces the rows of the first.
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1, $2)`, retention.TotalsLockClass, siteID); err != nil {
		return 0, fmt.Errorf("lock detail totals: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var unlocked bool
		if failed := conn.QueryRow(cleanup, `select pg_advisory_unlock($1, $2)`, retention.TotalsLockClass, siteID).Scan(&unlocked); failed != nil || !unlocked {
			_ = conn.Conn().Close(cleanup) // which ends the lock
		}
	}()
	// One snapshot, so that all rows and the version are of the same state of the day.
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		version, err = e.writeDetailTotals(ctx, tx, siteID, civilDate(day))
		return err
	})
	return version, err
}

// CountDetailTotals writes in tx what WriteDetailTotals does. It is for a transaction in which
// a temporary table hides detail_totals_day, see closer.DifferingTotals.
func (e *Engine) CountDetailTotals(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) error {
	_, err := e.writeDetailTotals(ctx, tx, siteID, civilDate(day))
	return err
}

func (e *Engine) writeDetailTotals(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) (version int, err error) {
	var removed bool
	err = tx.QueryRow(ctx, `select version, detail_removed_at is not null from day_close where site_id=$1 and day=$2 and status='done'`, siteID, dateParam(day)).Scan(&version, &removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("write detail totals: day %s of site %d is not closed", day.Format(time.DateOnly), siteID)
	}
	if err != nil {
		return 0, fmt.Errorf("write detail totals: %w", err)
	}
	if removed {
		return 0, fmt.Errorf("write detail totals: %w", ErrFinalTotals)
	}
	if _, err := tx.Exec(ctx, `delete from detail_totals_day where site_id=$1 and day=$2 and kind<>$3`, siteID, dateParam(day), closer.SharedNames); err != nil {
		return 0, fmt.Errorf("clear detail totals: %w", err)
	}

	visits := Normalized{SiteID: siteID, From: day, To: day, Metrics: []api.Metric{api.Events}}
	if e.goals != nil {
		if err := e.resolveGoalBreakdown(&visits); err != nil {
			return 0, err
		}
	}
	requests := []Normalized{visits}
	for _, dimension := range totalsDimensions {
		requests = append(requests, visits.by(dimension))
	}
	goalIDs := slices.Sorted(maps.Keys(visits.GoalDefinitions))
	for _, id := range goalIDs {
		requests = append(requests, visits.reaching(id))
	}

	rows, err := tx.Query(ctx, `select distinct revenue_currency::text from custom_closed where site_id=$1 and day=$2 and revenue_currency is not null order by 1`, siteID, dateParam(day))
	if err != nil {
		return 0, fmt.Errorf("read currencies: %w", err)
	}
	currencies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("read currencies: %w", err)
	}
	for _, currency := range currencies {
		revenue := visits
		revenue.Metrics = []api.Metric{api.TotalRevenue}
		revenue.RevenueCurrency = currency
		revenue.Filters = []api.Filter{{Dimension: "revenue_currency", Operator: api.Is, Values: []string{currency}}}
		requests = append(requests, revenue)
		for _, dimension := range totalsRevenueDimensions {
			requests = append(requests, revenue.by(dimension))
		}
		revenue.EventAttribution = true
		requests = append(requests, revenue)
		if err := writeLeftOut(ctx, tx, revenue); err != nil {
			return 0, err
		}
		revenue.EventAttribution = false
		for _, id := range goalIDs {
			if visits.GoalDefinitions[id].Kind == "event" {
				requests = append(requests, revenue.reaching(id))
			}
		}
	}
	hidden, err := findHiddenNames(ctx, tx, siteID, day)
	if err != nil {
		return 0, err
	}
	if err := writeHiddenNames(ctx, tx, siteID, day, hidden); err != nil {
		return 0, err
	}
	for _, req := range requests {
		if err := writeTotals(ctx, tx, req, hidden); err != nil {
			return 0, err
		}
	}
	if len(goalIDs) == 0 {
		return version, nil
	}
	return version, writeAllGoals(ctx, tx, visits.by("goal"))
}

func (n Normalized) by(dimension string) Normalized {
	n.Dimensions = []string{dimension}
	n.EventAttribution = needsEventAttribution(n.Dimensions, n.Filters, n.Metrics)
	return n
}

func (n Normalized) reaching(goalID int64) Normalized {
	n.Filters = append(slices.Clone(n.Filters), api.Filter{Dimension: "goal_id", Operator: api.Is, Values: []string{strconv.FormatInt(goalID, 10)}})
	return n
}

// writeTotals stores the answer of a request for one day under its kind.
func writeTotals(ctx context.Context, tx pgx.Tx, req Normalized, hidden hiddenNames) error {
	if len(req.Dimensions) == 1 {
		own, err := ownRows(ctx, tx, req, hidden)
		if err != nil {
			return err
		}
		req.ownRows = own
	}
	kind, ok := totalsKindOf(req)
	if !ok {
		return fmt.Errorf("write detail totals: no kind for %v", req.Dimensions)
	}
	querySQL, args, err := buildClosedSQL(req, Part{Route: RouteClosed, From: req.From, To: req.To})
	if err != nil {
		return fmt.Errorf("write detail totals %s: %w", kind.kind, err)
	}
	row := totalsInsert{req: req, kind: kind.kind, currency: kind.currency, key: "''", from: "(" + querySQL + ") answer(" + totalsColumns + ")", args: args}
	if kind.goalID != 0 {
		row.key = "'" + strconv.FormatInt(kind.goalID, 10) + "'"
		row.definition = goalDefinitionHash(req.GoalDefinitions[kind.goalID])
	}
	if len(req.Dimensions) == 1 {
		row.from = "(" + querySQL + ") answer(value, " + totalsColumns + ")"
		row.grouped = "answer.value is not distinct from '" + sharedRow + "'"
		value := "coalesce(answer.value,'')"
		if names := dimensionDefs[req.Dimensions[0]].kind; names != nil {
			// As in decodeDimension, 0 is no value and an id without a name stays an id.
			value = "case answer.value when '0' then '' else coalesce(names.value, answer.value) end"
			row.from += " left join dict names on names.kind=" + strconv.Itoa(int(*names)) + " and names.id=answer.value::int"
		}
		row.key = "case when " + row.grouped + " then '" + dict.OtherValue + "' else " + value + " end"
	}
	return row.write(ctx, tx)
}

// writeAllGoals stores how many visits reach any goal. That is not the sum of the goals.
func writeAllGoals(ctx context.Context, tx pgx.Tx, req Normalized) error {
	querySQL, args, err := buildClosedSQL(req, Part{Route: RouteClosed, From: req.From, To: req.To})
	if err != nil {
		return fmt.Errorf("write detail totals %s: %w", totalsAllGoals, err)
	}
	return totalsInsert{
		req: req, kind: totalsAllGoals, key: "''", definition: allGoalsHash(req.GoalDefinitions),
		from: "(" + querySQL + ") answer(value, " + totalsColumns + ") where answer.value=" + sqlLiteral(goalConversionTotalRow), args: args,
	}.write(ctx, tx)
}

// writeLeftOut stores whether the revenue by source leaves out events that were stored
// before events kept their own source (see nothingLeftOut).
func writeLeftOut(ctx context.Context, tx pgx.Tx, req Normalized) error {
	querySQL, args, err := buildUnattributedSQL(req, Part{Route: RouteClosed, From: req.From, To: req.To})
	if err != nil {
		return fmt.Errorf("write detail totals %s: %w", totalsRevenueLeftOut, err)
	}
	return totalsInsert{
		req: req, kind: totalsRevenueLeftOut, currency: req.RevenueCurrency, key: "''",
		from: "(values (" + strings.TrimSuffix(strings.Repeat("0,", 14), ",") + ")) answer(" + totalsColumns + ") where (" + querySQL + ")", args: args,
	}.write(ctx, tx)
}

type totalsInsert struct {
	req            Normalized
	kind, currency string
	key, from      string // SQL
	grouped        string // SQL, whether names share the row; none do by default
	definition     []byte
	args           []any
}

func (row totalsInsert) write(ctx context.Context, tx pgx.Tx) error {
	builder := &sqlBuilder{args: row.args}
	columns := totalsColumns
	if !hasRevenueMetric(row.req.Metrics) {
		// An event name may stay even when its only order must be grouped.
		columns = totalsVisitColumns + ", 0, 0"
	}
	statement := "insert into detail_totals_day(site_id, day, kind, currency, definition, key, grouped, " + totalsColumns + ") select " +
		builder.arg(row.req.SiteID) + "::int, " + builder.arg(dateParam(row.req.From)) + "::date, " + builder.arg(row.kind) + "::text, " +
		builder.arg(row.currency) + "::text, " + builder.arg(row.definition) + "::bytea, " + row.key + ", " + cmp.Or(row.grouped, "false") + ", " + columns + " from " + row.from
	if _, err := tx.Exec(ctx, statement, builder.args...); err != nil {
		return fmt.Errorf("write detail totals %s: %w", row.kind, err)
	}
	return nil
}

// queryDetailTotals answers a request for days whose single visits are removed.
func (e *Engine) queryDetailTotals(ctx context.Context, req Normalized, part Part) ([]resultRow, error) {
	kind, ok := totalsKindOf(req)
	if !ok {
		return nil, part.refusal(nil)
	}
	byGoal := containsDimension(req.Dimensions, "goal")
	if byGoal && len(req.GoalDefinitions) == 0 {
		return nil, nil
	}
	if err := e.requireTotals(ctx, req, part, kind, byGoal); err != nil {
		return nil, err
	}

	builder := &sqlBuilder{}
	where := "site_id=" + builder.arg(req.SiteID) + " and day between " + builder.arg(dateParam(part.From)) + "::date and " + builder.arg(dateParam(part.To)) + "::date" +
		" and kind=" + builder.arg(kind.kind) + " and currency=" + builder.arg(kind.currency)
	if kind.goalID != 0 {
		where += " and key=" + builder.arg(strconv.FormatInt(kind.goalID, 10))
	}
	var goals []string
	if byGoal {
		for _, id := range slices.Sorted(maps.Keys(req.GoalDefinitions)) {
			if goal := req.GoalDefinitions[id]; kind.kind == totalsGoal || goal.Currency == "" || goal.Currency == req.RevenueCurrency {
				goals = append(goals, strconv.FormatInt(id, 10))
			}
		}
		where += " and key=any(" + builder.arg(goals) + ")"
	}
	dimensions := make([]string, len(req.Dimensions))
	for index, dimension := range req.Dimensions {
		dimensions[index] = "key"
		if dimension == "time" {
			dimensions[index] = "to_char(day, 'YYYY-MM-DD')"
			where += " and (visits>0 or events>0)" // a report has no row for a day without any
		}
	}
	var sums []string
	for _, column := range strings.Split(totalsColumns, ", ") {
		sum := "coalesce(sum(" + column + "),0)::int8"
		switch {
		case column == "revenue_micros":
			sum = "least(coalesce(sum(revenue_micros),0),9223372036854775807)::int8"
		case byGoal && slices.Contains([]string{"engaged_n", "scroll_sum", "scroll_n"}, column):
			sum = "0::int8" // as in buildGoalBreakdownSQL
		}
		sums = append(sums, sum)
	}
	rows, err := e.executeAggregate(ctx, aggregateSQL(dimensions, sums, "detail_totals_day", where), builder.args, req.Dimensions, resolvedDimensions)
	if err != nil {
		return nil, fmt.Errorf("query detail totals: %w", err)
	}
	if !byGoal {
		return rows, nil
	}
	for id := range req.GoalDefinitions {
		rows = append(rows, resultRow{dimensions: []string{strconv.FormatInt(id, 10)}})
	}
	if kind.kind == totalsGoal {
		builder = &sqlBuilder{}
		var reached int64
		if err := e.read(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, "select coalesce(sum(converted),0)::int8 from detail_totals_day where site_id="+builder.arg(req.SiteID)+
				" and day between "+builder.arg(dateParam(part.From))+"::date and "+builder.arg(dateParam(part.To))+"::date and kind="+builder.arg(totalsAllGoals), builder.args...).Scan(&reached)
		}); err != nil {
			return nil, fmt.Errorf("query detail totals of all goals: %w", err)
		}
		rows = append(rows, resultRow{dimensions: []string{goalConversionTotalRow}, sums: Sums{Converted: reached}})
	}
	return rows, nil
}

// namesGrouped reports whether days of parts keep only some of the names that the request is
// split by, or that it asks for. The others are under "Other" there, so a row of the answer can
// be too low.
func (e *Engine) namesGrouped(ctx context.Context, req Normalized, parts []Part) (grouped bool, err error) {
	for _, part := range parts {
		var kind totalsKind
		var keys []string // nil for all
		switch part.Route {
		case RouteDetailTotals:
			var ok bool
			if kind, ok = totalsKindOf(req); !ok || len(req.Dimensions) == 0 {
				continue
			}
		case RouteRollup:
			if len(req.Dimensions) == 0 || req.Dimensions[0] == "time" {
				continue
			}
			kind.kind, keys = closer.SharedNames, []string{strconv.Itoa(int(rollupDimensionCodes[req.Dimensions[0]]))}
		case RouteCube:
			if !containsDimension(req.Dimensions, "source") && !filterHasDimension(req.Filters, "source") {
				continue
			}
			kind.kind, keys = closer.SharedNames, []string{strconv.Itoa(int(closer.SharedSource))}
		default:
			continue
		}
		if err := e.read(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select exists(select 1 from detail_totals_day where site_id=$1 and kind=$2 and day between $3 and $4 and currency=$5 and grouped and ($6::text[] is null or key=any($6)))`,
				req.SiteID, kind.kind, dateParam(part.From), dateParam(part.To), kind.currency, keys).Scan(&grouped)
		}); err != nil {
			return false, fmt.Errorf("look for grouped names: %w", err)
		}
		if grouped {
			return true, nil
		}
	}
	return false, nil
}

// requireTotals makes sure that every day of part has what the request needs. A goal that
// was added or changed after a day has no number for it, so the request is refused.
func (e *Engine) requireTotals(ctx context.Context, req Normalized, part Part, kind totalsKind, byGoal bool) error {
	builder := &sqlBuilder{}
	days := "site_id=" + builder.arg(req.SiteID) + " and day between " + builder.arg(dateParam(part.From)) + "::date and " + builder.arg(dateParam(part.To)) + "::date"
	goal := "false"
	switch {
	case byGoal:
		goal = "kind=" + builder.arg(totalsAllGoals) + " and definition=" + builder.arg(allGoalsHash(req.GoalDefinitions))
	case kind.goalID != 0:
		goal = "kind=" + builder.arg(totalsGoal) + " and key=" + builder.arg(strconv.FormatInt(kind.goalID, 10)) + " and definition=" + builder.arg(goalDefinitionHash(req.GoalDefinitions[kind.goalID]))
	}
	var written, defined int
	if err := e.read(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "select count(*) filter (where kind="+builder.arg(totalsAll)+"), count(*) filter (where "+goal+") from detail_totals_day where "+days, builder.args...).Scan(&written, &defined)
	}); err != nil {
		return fmt.Errorf("check detail totals: %w", err)
	}
	want := daysInclusive(part.From, part.To)
	if written != want {
		return fmt.Errorf("site %d has detail totals for %d of the %d days from %s to %s whose single visits are removed", req.SiteID, written, want, part.From.Format(time.DateOnly), part.To.Format(time.DateOnly))
	}
	if (byGoal || kind.goalID != 0) && defined != want {
		if byGoal {
			return part.refusal(errGoalsChanged)
		}
		return part.refusal(errGoalChanged)
	}
	return nil
}

// refusal says from when on the single visits are there to answer a request, and why the
// totals do not, if that is not what every report has.
func (p Part) refusal(why error) error {
	return &api.RawRangeError{AvailableFrom: p.VisitsFrom, Cause: why}
}

// buildLeftOutSQL is buildUnattributedSQL for days whose single visits are removed.
func buildLeftOutSQL(req Normalized, part Part) (string, []any, error) {
	builder := &sqlBuilder{}
	return "select exists(select 1 from detail_totals_day where site_id=" + builder.arg(req.SiteID) +
		" and day between " + builder.arg(dateParam(part.From)) + "::date and " + builder.arg(dateParam(part.To)) + "::date" +
		" and kind=" + builder.arg(totalsRevenueLeftOut) + " and currency=" + builder.arg(req.RevenueCurrency) + ")", builder.args, nil
}
