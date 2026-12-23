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
