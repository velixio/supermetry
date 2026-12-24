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
	AlertEvents(ctx context.Context, siteID int32, since time.Time, limit int) ([]appmonitors.AlertEvent, error)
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
// this only filters and keys: see eventKey and failureKeys.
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
	events, err := e.monitors.AlertEvents(ctx, site.ID, since, appCandidateLimit)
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
		if len(trig.Slugs) > 0 && !slices.Contains(trig.Slugs, ev.Slug) {
			continue
		}
		if len(rule.Filters.Environments) > 0 && !slices.Contains(rule.Filters.Environments, ev.Environment) {
			continue
		}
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
				return !later.Ends() && later.MonitorID == ev.MonitorID && failures[eventKey(later)].fired
			}) {
				continue
			}
			if !known { // the outage began before the time these events are from
				if openedBy, err = e.openFailure(ctx, alert.ID, "monitor:"+id+":"); err != nil {
					return nil, err
				}
			}
			if openedBy == "" {
				continue
			}
			key, status, when = eventKey(ev), ruleStatusResolve, ev.At
		default:
			openedBy = failed[ev.MonitorID]
			failed[ev.MonitorID] = openedBy
			if !slices.Contains(trig.On, monitorTriggerName(ev.Status)) {
				continue
			}
			when = ev.At
			if ev.ExpectedAt != nil {
				when = *ev.ExpectedAt
			}
			failure := failures[eventKey(ev)]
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

// failureKeys looks up the failure events by their eventKey, which is also the key
// they fire with. Releases up to v0.1.38 used the expected time instead
// (slotKey), so that a second failure of the same slot was lost. A failure they
// have reported keeps that key: it is not reported again, and its recovery
// closes the incident opened with it.
func (e *RuleEvaluator) failureKeys(ctx context.Context, alertID int64, events []appmonitors.AlertEvent) (map[string]monitorFailure, error) {
	var keys []string
	for _, ev := range events {
		if !ev.Ends() {
			keys = append(keys, eventKey(ev), suppressedKeyPrefix+eventKey(ev))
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
		f := monitorFailure{key: eventKey(ev)}
		// A failure after the notice is another one of the same slot.
		if ev.OldAt != nil {
			if at, ok := seen[slotKey(ev)]; ok && !ev.OldAt.After(at) {
				f.key = slotKey(ev)
			}
		}
		_, f.fired = seen[f.key]
		_, f.withheld = seen[suppressedKeyPrefix+f.key]
		out[eventKey(ev)] = f
	}
	return out, nil
}

// eventKey has the id of the event, because several events of a monitor can have the
// same time: monitor:<id>:event<event id>:<status, or resolved for an end>. An event
// with OldAt keeps the key that earlier releases gave it, with microseconds for a
// failure and seconds for an end.
func eventKey(ev appmonitors.AlertEvent) string {
	switch {
	case ev.OldAt != nil && ev.Ends():
		return fmt.Sprintf("monitor:%d:%d:resolved", ev.MonitorID, ev.OldAt.Unix())
	case ev.OldAt != nil:
		return fmt.Sprintf("monitor:%d:%d:%s", ev.MonitorID, ev.OldAt.UnixMicro(), ev.Status)
	case ev.Ends():
		return fmt.Sprintf("monitor:%d:event%d:resolved", ev.MonitorID, ev.ID)
	}
	return fmt.Sprintf("monitor:%d:event%d:%s", ev.MonitorID, ev.ID, ev.Status)
}

// slotKey is for an event with OldAt.
func slotKey(ev appmonitors.AlertEvent) string {
	return fmt.Sprintf("monitor:%d:%d:%s", ev.MonitorID, cmp.Or(ev.ExpectedAt, ev.OldAt).Unix(), ev.Status)
}
