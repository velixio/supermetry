package appquery

import "context"

// CompatibilityByHealth computes the counts of Compatibility with healthBy,
// which also counts the sessions. The rows have no top issues and no order.
func (q *Querier) CompatibilityByHealth(ctx context.Context, scope Scope, f Filter) ([]CompatRow, error) {
	w, err := q.window(scope, f)
	if err != nil {
		return nil, err
	}
	q, done, err := q.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	groups, err := q.healthBy(ctx, w, "", "platform", "os_version", "arch", "device_class")
	if err != nil {
		return nil, err
	}
	var rows []CompatRow
	for _, g := range groups {
		rows = append(rows, CompatRow{Platform: g.keys[0], OSVersion: g.keys[1], Arch: g.keys[2], DeviceClass: g.keys[3],
			Events: g.Events, Crashes: g.Crashes, Installs: g.Installs, CrashFreeUsers: g.crashFreeUsers()})
	}
	return rows, nil
}

// onIssue runs read with the arguments of the statements for one issue.
func (q *Querier) onIssue(ctx context.Context, scope Scope, id int64, f Filter, read func(*Querier, []any) error) error {
	w, err := q.window(scope, f)
	if err != nil {
		return err
	}
	q, done, err := q.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	return read(q, append(w.evArgs(), id))
}

// BreakdownsBy counts the tags of an issue in one of the two ways.
func (q *Querier) BreakdownsBy(ctx context.Context, scope Scope, id int64, f Filter, shared bool) (map[string][]Breakdown, error) {
	into := map[string][]Breakdown{}
	return into, q.onIssue(ctx, scope, id, f, func(q *Querier, args []any) error {
		return q.breakdownsBy(ctx, args, into, func(context.Context, []any) (bool, error) { return shared, nil })
	})
}

// SharedTags returns which way an issue gets.
func (q *Querier) SharedTags(ctx context.Context, scope Scope, id int64, f Filter) (shared bool, err error) {
	err = q.onIssue(ctx, scope, id, f, func(q *Querier, args []any) error {
		shared, err = q.sharedTags(ctx, args)
		return err
	})
	return shared, err
}

// PlannerSettings returns the settings of the planner before and after the
// breakdowns, in the same transaction.
func (q *Querier) PlannerSettings(ctx context.Context, scope Scope, id int64, f Filter) (before, after string, err error) {
	const settings = `select string_agg(name || '=' || setting, ' ' order by name) from pg_settings where category like 'Query Tuning%' or name = 'work_mem'`
	err = q.onIssue(ctx, scope, id, f, func(q *Querier, args []any) error {
		if err := q.db.QueryRow(ctx, settings).Scan(&before); err != nil {
			return err
		}
		if err := q.issueBreakdowns(ctx, args, map[string][]Breakdown{}); err != nil {
			return err
		}
		return q.db.QueryRow(ctx, settings).Scan(&after)
	})
	return before, after, err
}
