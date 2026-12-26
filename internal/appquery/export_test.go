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

// SetTagSample changes how many events decide how the tags of an issue are
// counted, and returns the function that sets it back.
func SetTagSample(n int) func() {
	old := tagSample
	tagSample = n
	return func() { tagSample = old }
}

// PlannerSettings returns the settings that readBreakdowns changes, before and
// after it in the same transaction.
func (q *Querier) PlannerSettings(ctx context.Context, scope Scope, id int64, f Filter) (before, after string, err error) {
	w, err := q.window(scope, f)
	if err != nil {
		return "", "", err
	}
	q, done, err := q.begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer done()
	const settings = `select concat_ws(' ', current_setting('work_mem'), current_setting('jit'), current_setting('enable_nestloop'),
  current_setting('enable_mergejoin'), current_setting('parallel_tuple_cost'))`
	if err := q.db.QueryRow(ctx, settings).Scan(&before); err != nil {
		return "", "", err
	}
	if err := q.issueBreakdowns(ctx, append(w.evArgs(), id), map[string][]Breakdown{}); err != nil {
		return "", "", err
	}
	err = q.db.QueryRow(ctx, settings).Scan(&after)
	return before, after, err
}
