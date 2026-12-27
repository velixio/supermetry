package appquery

import (
	"context"
	"fmt"
	"math"
)

// ReleaseComparison puts two releases side by side. Delta is B minus A; a
// rate delta is nil when either side has no rate.
type ReleaseComparison struct {
	A     ReleaseDetail `json:"a"`
	B     ReleaseDetail `json:"b"`
	Delta struct {
		CrashFreeSessions *float64 `json:"crash_free_sessions"`
		CrashFreeUsers    *float64 `json:"crash_free_users"`
		NewIssues         int64    `json:"new_issues"`
	} `json:"delta"`
	// OnlyInB lists issues with events in B and none in A.
	OnlyInB []TopIssue `json:"only_in_b"`
	// DataAvailableFrom is set if the range starts before the data that is kept.
	DataAvailableFrom string `json:"data_available_from,omitempty"`
}

func rateDelta(a, b *float64) *float64 {
	if a == nil || b == nil {
		return nil
	}
	v := *b - *a
	return &v
}

// CompareReleases reads both releases over the same range and filters.
func (q *Querier) CompareReleases(ctx context.Context, scope Scope, f Filter, a, b string) (ReleaseComparison, error) {
	w, err := q.window(scope, f)
	if err != nil {
		return ReleaseComparison{}, err
	}
	q, done, err := q.begin(ctx)
	if err != nil {
		return ReleaseComparison{}, err
	}
	defer done()
	var out ReleaseComparison
	if out.A, err = q.ReleaseDetail(ctx, scope, f, a); err != nil {
		return ReleaseComparison{}, err
	}
	if out.B, err = q.ReleaseDetail(ctx, scope, f, b); err != nil {
		return ReleaseComparison{}, err
	}
	out.DataAvailableFrom = out.A.DataAvailableFrom
	out.Delta.CrashFreeSessions = rateDelta(out.A.Health.CrashFreeSessions, out.B.Health.CrashFreeSessions)
	out.Delta.CrashFreeUsers = rateDelta(out.A.Health.CrashFreeUsers, out.B.Health.CrashFreeUsers)
	if err := q.comparisonIssues(ctx, w, &out); err != nil {
		return ReleaseComparison{}, err
	}
	out.Delta.NewIssues = out.B.Health.NewIssues - out.A.Health.NewIssues
	return out, nil
}

// Without dimensions the release lists cover issue history. With dimensions
// only retained events can tell which issues belong in each list. Rank after
// filtering and count before limiting, using the same events for both sides.
func (q *Querier) comparisonIssues(ctx context.Context, w window, out *ReleaseComparison) error {
	filtered := w.f.Environment != "" || w.f.Platform != ""
	out.OnlyInB = []TopIssue{}
	if filtered {
		for _, side := range []*ReleaseDetail{&out.A, &out.B} {
			side.NewIssues, side.RegressedIssues = []TopIssue{}, []TopIssue{}
			side.Health.NewIssues, side.Health.RegressedIssues = 0, 0
		}
	}
	rows, err := q.db.Query(ctx, `
with seen as materialized (
  select release, issue_id, sum(occurrences)::bigint as events
  from app_events
  where site_id = $1 and ts >= $2 and ts < $3 and release in ($4, $7)
    and ($5 = '' or environment = $5) and ($6 = '' or platform = $6)
    and issue_id is not null and kind <> 'session'
  group by release, issue_id
), lists as (
  select 'only' as list, b.* from seen b
  where b.release = $7 and not exists (select from seen a where a.release = $4 and a.issue_id = b.issue_id)
  union all
  select 'new', s.* from seen s join app_issues i on i.id = s.issue_id
  where $8 and i.first_release = s.release
  union all
  select 'regressed', s.* from seen s
  where $8 and exists (select from app_issue_activity a where a.site_id = $1 and a.issue_id = s.issue_id
    and a.kind = 'regressed' and a.data->>'release' = s.release)
), ranked as (
  select l.*, i.title, count(*) over (partition by list, release) as total,
    row_number() over (partition by list, release order by events desc, issue_id) as pos
  from lists l join app_issues i on i.id = l.issue_id and i.site_id = $1 and i.merged_into is null
)
select list, release, issue_id, title, events, total from ranked where pos <= $9 order by pos`,
		w.scope.SiteID, w.start, w.end, out.A.Release, w.f.Environment, w.f.Platform, out.B.Release, filtered, maxReleaseIssues)
	if err != nil {
		return fmt.Errorf("read comparison issues: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var list, release string
		var issue TopIssue
		var total int64
		if err := rows.Scan(&list, &release, &issue.ID, &issue.Title, &issue.Events, &total); err != nil {
			return err
		}
		if list == "only" {
			out.OnlyInB = append(out.OnlyInB, issue)
			continue
		}
		for _, side := range []*ReleaseDetail{&out.A, &out.B} {
			if side.Release != release {
				continue
			}
			if list == "new" {
				side.NewIssues = append(side.NewIssues, issue)
				side.Health.NewIssues = total
			} else {
				side.RegressedIssues = append(side.RegressedIssues, issue)
				side.Health.RegressedIssues = total
			}
		}
	}
	return rows.Err()
}

// Regression search parameters.
const (
	defaultMinDrop        = 0.01
	regressionMinSessions = 100
)

// RegressionHit is the newest release whose crash-free sessions fell by at
// least the threshold against the release before it.
type RegressionHit struct {
	Release                   string     `json:"release"`
	Previous                  string     `json:"previous"`
	CrashFreeSessions         float64    `json:"crash_free_sessions"`
	PreviousCrashFreeSessions float64    `json:"previous_crash_free_sessions"`
	NewIssues                 []TopIssue `json:"new_issues"`
}

// FindRegressionRelease walks the releases newest first and returns the first
// whose crash-free sessions are at least minDrop (default 0.01) below its
// predecessor's. Releases with fewer than 100 sessions in the range are left
// out, so a tiny release neither triggers nor masks a regression. It returns
// nil when nothing regressed.
func (q *Querier) FindRegressionRelease(ctx context.Context, scope Scope, f Filter, minDrop float64) (*RegressionHit, error) {
	if _, err := q.window(scope, f); err != nil {
		return nil, err
	}
	q, done, err := q.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if minDrop <= 0 {
		minDrop = defaultMinDrop
	}
	f.Release = ""
	rows, err := q.Releases(ctx, scope, f)
	if err != nil {
		return nil, err
	}
	eligible := rows[:0:0]
	for _, r := range rows {
		if r.CrashFreeSessions != nil && r.Sessions >= regressionMinSessions {
			eligible = append(eligible, r)
		}
	}
	for i := 0; i+1 < len(eligible); i++ {
		cur, prev := eligible[i], eligible[i+1]
		if *prev.CrashFreeSessions-*cur.CrashFreeSessions < minDrop-1e-9 || math.IsNaN(minDrop) {
			continue
		}
		issues, err := q.releaseIssues(ctx, scope.SiteID, cur.Release, false, 20)
		if err != nil {
			return nil, err
		}
		return &RegressionHit{Release: cur.Release, Previous: prev.Release,
			CrashFreeSessions: *cur.CrashFreeSessions, PreviousCrashFreeSessions: *prev.CrashFreeSessions, NewIssues: issues}, nil
	}
	return nil, nil
}
