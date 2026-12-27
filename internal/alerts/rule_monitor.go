package alerts

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/appmonitors"
	"supermetry/internal/sites"
)

// MonitorSource lists the threshold crossings of cron monitors. The
// appmonitors Store implements it.
type MonitorSource interface {
	AlertEvents(ctx context.Context, q appmonitors.AlertQuery) ([]appmonitors.AlertEvent, error)
}

// WithMonitors sets the source monitor rules read; without one a monitor rule
// produces no candidates.
func (e *RuleEvaluator) WithMonitors(src MonitorSource) *RuleEvaluator {
	e.monitors = src
	return e
}

// monitorTriggerName maps a check-in status to the rule's "on" vocabulary.
func monitorTriggerName(status string) string {
	if status == appmonitors.StatusError {
		return "failed"
	}
	return status
}

// monitorCandidates turns the monitor crossings of the last day (or since the
// rule was created) into candidates. A crossing is recorded once by the
// monitor state machine, which applies the failure and recovery thresholds, so
// this only filters and keys: see AlertEvent.Key and failureKeys.
func (e *RuleEvaluator) monitorCandidates(ctx context.Context, alert Alert, site sites.Site, now time.Time) ([]Candidate, error) {
	if e.monitors == nil {
		return nil, nil
	}
	rule := alert.Rule
	trig := rule.Trigger.Monitor
	since := now.Add(-appLookback)
	if alert.CreatedAt.After(since) {
		since = alert.CreatedAt
	}
	q := appmonitors.AlertQuery{
		SiteID: site.ID, AlertID: alert.ID, Since: since, Limit: appCandidateLimit,
		Slugs: trig.Slugs, Environments: rule.Filters.Environments, Releases: rule.Filters.Releases,
	}
	for _, status := range []string{appmonitors.StatusError, appmonitors.StatusMissed, appmonitors.StatusTimeout} {
		if slices.Contains(trig.On, monitorTriggerName(status)) {
			q.Failures = append(q.Failures, status)
		}
	}
	events, err := e.monitors.AlertEvents(ctx, q)
	if err != nil {
		return nil, err
	}
	info, err := e.app.Site(ctx, site.ID)
	if err != nil {
		return nil, err
	}
	notifyResolve := rule.NotifyOnResolve == nil || *rule.NotifyOnResolve
	failures, err := e.failureKeys(ctx, alert.ID, events)
	if err != nil {
		return nil, err
	}
	// failed holds, per monitor in an outage, the key of its first failure notice
	// that was (or will be, this run) sent, or "" when none was; a recovery
	// resolves only that.
	failed := map[int64]string{}
	var out []Candidate
	for i, ev := range events {
		id := strconv.FormatInt(ev.MonitorID, 10)
		var key, status, severity, openedBy string
		var when time.Time
		switch {
		case ev.Ends():
			var known bool
			openedBy, known = failed[ev.MonitorID]
			delete(failed, ev.MonitorID)
			// A recovery that was not reported in time is dropped once a later failure
			// was: it would read as the end of an outage that is still going on.
			if !notifyResolve || slices.ContainsFunc(events[i+1:], func(later appmonitors.AlertEvent) bool {
				return !later.Ends() && later.MonitorID == ev.MonitorID && failures[later.Key()].fired
			}) {
				continue
			}
			if !known { // the outage began before these events
				if openedBy, err = e.openFailure(ctx, alert.ID, "monitor:"+id+":"); err != nil {
					return nil, err
				}
			}
			if openedBy == "" {
				continue
			}
			key, status, when = ev.Key(), ruleStatusResolve, ev.At
		default:
			openedBy = failed[ev.MonitorID]
			failed[ev.MonitorID] = openedBy
			when = ev.At
			if ev.ExpectedAt != nil {
				when = *ev.ExpectedAt
			}
			failure := failures[ev.Key()]
			key, status, severity = failure.key, ruleStatusFiring, "critical"
			if openedBy == "" && !failure.withheld {
				failed[ev.MonitorID] = key
			}
		}
		out = append(out, Candidate{
			Key: key, GroupKey: "monitor:" + id,
			Notification: Notification{
				Value: 1, Threshold: 1, From: when, To: now,
				App: &AppNotification{
					AppName: info.Name, Release: ev.Release, Metric: "cron_monitor",
					MonitorSlug: ev.Slug, MonitorEnvironment: ev.Environment, MonitorStatus: ev.Status,
					IssueURL: fmt.Sprintf("/app/%s/%s/settings/monitors", info.OrgSlug, info.SiteSlug),
				},
				Rule: &RuleNotification{ID: alert.ID, Name: alert.Name, TriggerType: TriggerMonitor, Severity: severity, Status: status, OpenedBy: openedBy},
			},
		})
	}
	return out, nil
}

// openFailure returns the key of the outage that the newest failure notice of a
// monitor was sent for, or "" when a recovery came after it or it was not sent.
func (e *RuleEvaluator) openFailure(ctx context.Context, alertID int64, prefix string) (string, error) {
	key, openedBy, err := e.dedup.LastFiredKey(ctx, alertID, prefix)
	if err != nil || key == "" || strings.HasSuffix(key, ":resolved") {
		return "", err
	}
	marker := suppressedKeyPrefix + key
	withheld, err := e.dedup.AppFired(ctx, alertID, []string{marker})
	if _, ok := withheld[marker]; ok || err != nil {
		return "", err
	}
	return cmp.Or(openedBy, key), nil
}

// monitorFailure is what a rule knows about one failure event.
type monitorFailure struct {
	key      string
	fired    bool // the key was committed
	withheld bool // committed without being sent (silenced, or no enabled channel)
}

// failureKeys looks up the failure events by their Key, which is also the key
// they fire with. Releases up to v0.1.39 used the expected time instead
// (slotKey), so that a second failure of the same slot was lost. A failure they
// have reported keeps that key: it is not reported again, and its recovery
// closes the incident opened with it.
func (e *RuleEvaluator) failureKeys(ctx context.Context, alertID int64, events []appmonitors.AlertEvent) (map[string]monitorFailure, error) {
	var keys []string
	for _, ev := range events {
		if !ev.Ends() {
			keys = append(keys, ev.Key(), suppressedKeyPrefix+ev.Key())
			if ev.OldAt != nil {
				keys = append(keys, slotKey(ev), suppressedKeyPrefix+slotKey(ev))
			}
		}
	}
	out := map[string]monitorFailure{}
	if len(keys) == 0 {
		return out, nil
	}
	seen, err := e.dedup.AppFired(ctx, alertID, keys)
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		if ev.Ends() {
			continue
		}
		f := monitorFailure{key: ev.Key()}
		// A failure after the notice is another one of the same slot.
		if ev.OldAt != nil {
			if at, ok := seen[slotKey(ev)]; ok && !ev.OldAt.After(at) {
				f.key = slotKey(ev)
			}
		}
		_, f.fired = seen[f.key]
		_, f.withheld = seen[suppressedKeyPrefix+f.key]
		out[ev.Key()] = f
	}
	return out, nil
}

// slotKey is for an event with OldAt.
func slotKey(ev appmonitors.AlertEvent) string {
	return fmt.Sprintf("monitor:%d:%d:%s", ev.MonitorID, cmp.Or(ev.ExpectedAt, ev.OldAt).Unix(), ev.Status)
}
