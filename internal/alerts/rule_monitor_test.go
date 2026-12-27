package alerts

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appmonitors"
	"supermetry/internal/sites"
)

const (
	monitorCheckin1 = "11111111-1111-4111-8111-111111111111"
	monitorCheckin2 = "22222222-2222-4222-8222-222222222222"
)

func monitorRule(f *ruleFixture, on ...string) Rule {
	return Rule{
		Trigger: Trigger{Type: TriggerMonitor, Monitor: &MonitorTrigger{Slugs: []string{"nightly"}, On: on}},
		Actions: chanAction(f.channelID),
	}
}

// A missed slot fires once (a re-run adds nothing), and the late check-in that
// completes the slot sends one resolve and no second failure.
func TestMonitorRuleMissedThenRecovered(t *testing.T) {
	f := newRuleFixture(t)
	ctx := context.Background()
	alert := f.newRule(t, "Nightly job", monitorRule(f, "missed"))
	store := appmonitors.NewStore(f.pool, func() time.Time { return f.now })
	run := func() {
		t.Helper()
		if err := f.evaluator().WithMonitors(store).Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	start := f.now.Add(time.Minute)
	cfg := &appmonitors.Config{ScheduleType: appmonitors.ScheduleInterval, Schedule: "1 hour", MarginMinutes: 1}
	if err := store.Record(ctx, appmonitors.CheckIn{SiteID: f.siteID, Slug: "nightly", Environment: "production", ID: monitorCheckin1, Status: appmonitors.StatusOK, At: start, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	f.now = start.Add(time.Hour + 3*time.Minute)
	if missed, _, err := store.Sweep(ctx, f.now); err != nil || missed != 1 {
		t.Fatalf("sweep missed=%d err=%v", missed, err)
	}
	run()
	run()
	if len(f.deliverer.notifications) != 1 {
		t.Fatalf("deliveries after a miss = %d, want 1", len(f.deliverer.notifications))
	}
	n := f.deliverer.notifications[0]
	if n.Rule == nil || n.Rule.ID != alert.ID || n.Rule.Status != "firing" || n.Rule.TriggerType != TriggerMonitor ||
		n.App == nil || n.App.MonitorSlug != "nightly" || n.App.MonitorStatus != appmonitors.StatusMissed {
		t.Fatalf("notification = %+v / %+v", n, n.App)
	}
	if f.firedKeys(t, alert.ID) != 1 {
		t.Fatalf("keys = %d", f.firedKeys(t, alert.ID))
	}

	f.now = f.now.Add(7 * time.Minute) // the job finally ran, well before the next slot
	if err := store.Record(ctx, appmonitors.CheckIn{SiteID: f.siteID, Slug: "nightly", Environment: "production", ID: monitorCheckin2, Status: appmonitors.StatusOK, At: f.now}); err != nil {
		t.Fatal(err)
	}
	run()
	run()
	if len(f.deliverer.notifications) != 2 {
		t.Fatalf("deliveries after recovery = %d, want 2", len(f.deliverer.notifications))
	}
	if r := f.deliverer.notifications[1].Rule; r == nil || r.Status != "resolved" {
		t.Fatalf("second notification = %+v", f.deliverer.notifications[1].Rule)
	}
}

func TestMonitorRuleHonoursOnAndSlugs(t *testing.T) {
	f := newRuleFixture(t)
	ctx := context.Background()
	f.newRule(t, "Timeouts only", monitorRule(f, "timeout"))
	other := monitorRule(f, "missed")
	other.Trigger.Monitor.Slugs = []string{"someone-else"}
	f.newRule(t, "Other monitor", other)
	store := appmonitors.NewStore(f.pool, func() time.Time { return f.now })
	start := f.now.Add(time.Minute)
	cfg := &appmonitors.Config{ScheduleType: appmonitors.ScheduleInterval, Schedule: "1 hour", MarginMinutes: 1}
	if err := store.Record(ctx, appmonitors.CheckIn{SiteID: f.siteID, Slug: "nightly", Environment: "production", ID: monitorCheckin1, Status: appmonitors.StatusOK, At: start, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	f.now = start.Add(2 * time.Hour)
	if _, _, err := store.Sweep(ctx, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.evaluator().WithMonitors(store).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.deliverer.notifications) != 0 {
		t.Fatalf("deliveries = %d, want none for a rule that does not match", len(f.deliverer.notifications))
	}
}

// monitorRecoveryScenario records an hourly job that goes quiet and then
// checks in again. failAt is when the miss is swept and evaluated, recoverAt
// when the late ok arrives and is evaluated.
func monitorRecoveryScenario(t *testing.T, f *ruleFixture, newEval func() *RuleEvaluator, store *appmonitors.Store, start, failAt, recoverAt time.Time, beforeRecover func()) {
	t.Helper()
	ctx := context.Background()
	cfg := &appmonitors.Config{ScheduleType: appmonitors.ScheduleInterval, Schedule: "1 hour", MarginMinutes: 1}
	if err := store.Record(ctx, appmonitors.CheckIn{SiteID: f.siteID, Slug: "nightly", Environment: "production", ID: monitorCheckin1, Status: appmonitors.StatusOK, At: start, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	f.now = failAt
	if missed, _, err := store.Sweep(ctx, f.now); err != nil || missed != 1 {
		t.Fatalf("sweep missed=%d err=%v", missed, err)
	}
	if err := newEval().Run(ctx); err != nil {
		t.Fatal(err)
	}
	if beforeRecover != nil {
		beforeRecover()
	}
	f.now = recoverAt
	if err := store.Record(ctx, appmonitors.CheckIn{SiteID: f.siteID, Slug: "nightly", Environment: "production", ID: monitorCheckin2, Status: appmonitors.StatusOK, At: f.now}); err != nil {
		t.Fatal(err)
	}
	if err := newEval().Run(ctx); err != nil {
		t.Fatal(err)
	}
}

// A miss inside a silence is never sent, so the recovery after the silence
// must not send a "resolved" for a failure nobody was told about.
func TestMonitorRecoveryAfterSilencedMissSendsNothing(t *testing.T) {
	f := newRuleFixture(t)
	ctx := context.Background()
	base := f.now.Truncate(time.Hour).Add(time.Hour)
	end := base.Add(time.Hour)
	if _, err := f.service.CreateSilence(ctx, f.principal, f.siteID, SilenceInput{Kind: SilenceKindSilence, StartsAt: &base, EndsAt: &end}); err != nil {
		t.Fatal(err)
	}
	alert := f.newRule(t, "Nightly job", monitorRule(f, "missed"))
	store := appmonitors.NewStore(f.pool, func() time.Time { return f.now })
	monitorRecoveryScenario(t, f, func() *RuleEvaluator { return f.silenceEval(nil).WithMonitors(store) }, store,
		base.Add(-10*time.Minute), base.Add(55*time.Minute), end.Add(10*time.Minute), nil)
	if f.deliverer.calls != 0 || f.suppressedRows(t, alert.ID) != 1 {
		t.Fatalf("deliveries=%d suppressed=%d, want 0 and 1 (the miss, logged once)", f.deliverer.calls, f.suppressedRows(t, alert.ID))
	}
}

// The same holds when the rule's only channel is disabled at the time of the
// miss (and enabled again before the recovery): nothing was sent, so nothing
// is resolved.
func TestMonitorRecoveryAfterUndeliveredMissSendsNothing(t *testing.T) {
	f := newRuleFixture(t)
	alert := f.newRule(t, "Nightly job", monitorRule(f, "missed"))
	if _, err := f.pool.Exec(context.Background(), `update notification_channels set enabled=false where id=$1`, f.channelID); err != nil {
		t.Fatal(err)
	}
	store := appmonitors.NewStore(f.pool, func() time.Time { return f.now })
	start := f.now.Add(time.Minute)
	monitorRecoveryScenario(t, f, func() *RuleEvaluator { return f.evaluator().WithMonitors(store) }, store,
		start, start.Add(time.Hour+3*time.Minute), start.Add(time.Hour+10*time.Minute), func() {
			if _, err := f.pool.Exec(context.Background(), `update notification_channels set enabled=true where id=$1`, f.channelID); err != nil {
				t.Fatal(err)
			}
		})
	if f.deliverer.calls != 0 {
		t.Fatalf("deliveries = %d, want 0", f.deliverer.calls)
	}
	_ = alert
}

// monitorStep is one thing that happens to the monitor "nightly", at a time after
// the start of the test.
type monitorStep struct {
	at time.Duration
	// do is ok, error or start, with the name of a run when it has more than one of
	// them; or sweep, rule, silence (one hour), disable, enable, delete.
	do string
	// quiet leaves out the run of the rule after it.
	quiet bool
}

// monitorPlay lets a weekly job and a rule for it live through a list of steps.
type monitorPlay struct {
	*ruleFixture
	store *appmonitors.Store
	rule  Rule
	begin time.Time
	alert Alert
	ids   map[string]string // the check-in ids of the named runs
	// maxRuntime is 20 minutes unless set.
	maxRuntime int
}

func newMonitorPlay(t *testing.T, on ...string) *monitorPlay {
	f := newRuleFixture(t)
	// A Tuesday: the slot, Monday at 2:00, is 138 hours away.
	day := f.now.Truncate(24 * time.Hour)
	for day.Weekday() != time.Tuesday {
		day = day.AddDate(0, 0, 1)
	}
	return &monitorPlay{ruleFixture: f, rule: monitorRule(f, on...), begin: day.Add(8 * time.Hour), maxRuntime: 20,
		ids: map[string]string{}, store: appmonitors.NewStore(f.pool, func() time.Time { return f.now })}
}

func (p *monitorPlay) do(t *testing.T, step monitorStep) {
	t.Helper()
	ctx := context.Background()
	p.now = p.begin.Add(step.at)
	var err error
	do, name, named := strings.Cut(step.do, " ")
	switch do {
	case "ok", "error", "start":
		id := appmonitors.NewUUID()
		if named {
			if p.ids[name] == "" {
				p.ids[name] = id
			}
			id = p.ids[name]
		}
		status := do
		if status == "start" {
			status = appmonitors.StatusInProgress
		}
		err = p.store.Record(ctx, appmonitors.CheckIn{SiteID: p.siteID, Slug: "nightly", Environment: "production", ID: id, Status: status, At: p.now,
			Config: &appmonitors.Config{ScheduleType: appmonitors.ScheduleCrontab, Schedule: "0 2 * * 1", MarginMinutes: 1, MaxRuntimeMinutes: p.maxRuntime}})
	case "sweep":
		_, _, err = p.store.Sweep(ctx, p.now)
	case "rule":
		p.alert = p.newRule(t, "Weekly job", p.rule)
		_, err = p.pool.Exec(ctx, `update alerts set created_at=$2 where id=$1`, p.alert.ID, p.now)
	case "silence":
		from, to := p.now, p.now.Add(time.Hour)
		_, err = p.service.CreateSilence(ctx, p.principal, p.siteID, SilenceInput{Kind: SilenceKindSilence, StartsAt: &from, EndsAt: &to})
	case "disable", "enable":
		off := do == "disable"
		_, err = p.store.Update(ctx, p.siteID, p.monitor(t).ID, appmonitors.Patch{Disabled: &off})
	case "delete":
		err = p.store.Delete(ctx, p.siteID, p.monitor(t).ID)
	default:
		t.Fatalf("unknown step %q", step.do)
	}
	if err != nil {
		t.Fatalf("%s: %v", step.do, err)
	}
}

func (p *monitorPlay) monitor(t *testing.T) appmonitors.Monitor {
	t.Helper()
	all, err := p.store.ListMonitors(context.Background(), p.siteID)
	if err != nil || len(all) != 1 {
		t.Fatalf("monitors = %+v, %v", all, err)
	}
	return all[0]
}

func (p *monitorPlay) runRule(t *testing.T) {
	t.Helper()
	if err := p.silenceEval(nil).WithMonitors(p.store).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// play runs the rule after each step and every half hour, until a day after the
// last step. It returns what the rule sent: see sent.
func (p *monitorPlay) play(t *testing.T, steps []monitorStep) string {
	t.Helper()
	at := steps[0].at
	for end := steps[len(steps)-1].at + 27*time.Hour; at <= end; at += 30 * time.Minute {
		for len(steps) > 0 && steps[0].at <= at {
			step := steps[0]
			steps = steps[1:]
			if p.do(t, step); !step.quiet {
				p.runRule(t)
			}
		}
		p.now = p.begin.Add(at)
		p.runRule(t)
	}
	return p.sent(t)
}

// playMinutes sweeps at each full minute and runs the rule ten seconds later, as the
// server does, from the first step to ten minutes after the last. The steps "stop"
// and "go" stop and start the server.
func (p *monitorPlay) playMinutes(t *testing.T, steps []monitorStep) string {
	t.Helper()
	running := true
	for at, end := steps[0].at, steps[len(steps)-1].at+10*time.Minute; at <= end; at += 10 * time.Second {
		for len(steps) > 0 && steps[0].at <= at {
			switch steps[0].do {
			case "stop", "go":
				running = steps[0].do == "go"
			default:
				p.do(t, steps[0])
			}
			steps = steps[1:]
		}
		p.now = p.begin.Add(at)
		if running && at%time.Minute == 0 {
			p.do(t, monitorStep{at: at, do: "sweep"})
		}
		if running && at%time.Minute == 10*time.Second {
			p.runRule(t)
		}
	}
	return p.sent(t)
}

// sent returns what the rule sent, in order: firing, resolved, or off for the end of
// an incident because monitoring was turned off. Each end must have the PagerDuty key
// of the failure before it.
func (p *monitorPlay) sent(t *testing.T) string {
	t.Helper()
	var sent []string
	open := ""
	for _, n := range p.deliverer.notifications {
		what := n.Rule.Status
		if what == ruleStatusFiring {
			open = pagerDutyDedupKey(n)
		} else if key := pagerDutyDedupKey(n); n.Rule.OpenedBy == "" || open != "" && key != open {
			t.Errorf("a recovery has the PagerDuty key %q, its failure %q", key, open)
		}
		if what == ruleStatusResolve && n.App.MonitorStatus == appmonitors.StatusDisabled {
			what = "off"
		}
		sent = append(sent, what)
	}
	return strings.Join(sent, " ")
}

func TestMonitorOutagesAreReportedOnce(t *testing.T) {
	const h, m, ms = time.Hour, time.Minute, time.Millisecond
	for _, tt := range []struct {
		name  string
		on    string
		steps []monitorStep
		want  string
	}{
		{"rule created during an outage", "failed",
			[]monitorStep{{at: 0, do: "error"}, {at: 10 * time.Minute, do: "rule"}, {at: 30 * time.Minute, do: "ok"}, {at: h, do: "error"}}, "firing"},
		{"the first outage is of a kind the rule does not report", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "start"}, {at: h, do: "sweep"}, {at: 4 * h, do: "ok"}, {at: 10 * h, do: "error"}}, "firing"},
		{"the first outage began in a silence", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "silence"}, {at: 10 * time.Minute, do: "error"}, {at: 3 * h, do: "ok"}, {at: 10 * h, do: "error"}}, "firing"},
		{"the same, and the second outage ends", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "silence"}, {at: 10 * time.Minute, do: "error"}, {at: 3 * h, do: "ok"}, {at: 10 * h, do: "error"}, {at: 40 * h, do: "ok"}}, "firing resolved"},
		{"two failures before the same slot", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "ok"}, {at: h, do: "error"}, {at: 2 * h, do: "ok"}, {at: 3 * h, do: "error"}, {at: 4 * h, do: "ok"}}, "firing resolved firing resolved"},
		{"a missed job runs almost 48 hours late", "missed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "ok"}, {at: 138*h + 5*time.Minute, do: "sweep"}, {at: 186 * h, do: "ok"}}, "firing resolved"},
		{"a missed job starts late and hangs", "missed timeout failed",
			[]monitorStep{{at: 135 * h, do: "error"}, {at: 135*h + 5*m, do: "rule"}, {at: 135*h + 10*m, do: "ok"}, {at: 138*h + 2*m, do: "sweep"}, {at: 138*h + 10*m, do: "start"}, {at: 138*h + 33*m, do: "sweep"}}, "firing"},
		{"the same before the rule runs again", "missed timeout failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "ok"}, {at: 138*h + 31*m, do: "sweep", quiet: true}, {at: 138*h + 32*m, do: "start", quiet: true}, {at: 138*h + 55*m, do: "sweep"}}, "firing"},
		{"the late run times out after another one worked", "missed timeout failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "ok"}, {at: 138*h + 2*m, do: "sweep"}, {at: 138*h + 10*m, do: "start A"}, {at: 138*h + 20*m, do: "ok B"}, {at: 138*h + 33*m, do: "sweep"}}, "firing resolved firing"},
		{"the late run fails after another one worked", "missed timeout failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "ok"}, {at: 138*h + 2*m, do: "sweep"}, {at: 138*h + 10*m, do: "start A"}, {at: 138*h + 20*m, do: "ok B"}, {at: 138*h + 25*m, do: "error A"}, {at: 140 * h, do: "ok"}}, "firing resolved firing resolved"},
		{"a failure is stored in an older missed run", "missed timeout failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 135 * h, do: "error"}, {at: 137*h + 55*m, do: "start A"}, {at: 138*h + 2*m, do: "sweep"}, {at: 138*h + 5*m, do: "ok A"},
				{at: 138*h + 10*m, do: "start B"}, {at: 138*h + 15*m, do: "error B"}, {at: 140 * h, do: "ok"}}, "firing resolved firing resolved"},
		{"disabled while it fails, then enabled and works", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "disable"}, {at: 2 * h, do: "disable"}, {at: 3 * h, do: "enable"}, {at: 4 * h, do: "ok"}}, "firing off"},
		{"enabled again while it still fails", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "disable"}, {at: 2 * h, do: "error"}, {at: 3 * h, do: "enable"}, {at: 4 * h, do: "error"}, {at: 5 * h, do: "ok"}}, "firing off firing resolved"},
		{"disabled two days after it began to fail", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: 48 * h, do: "disable"}, {at: 48*h + m, do: "delete"}}, "firing off"},
		{"deleted while it fails, then created again", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "delete"}, {at: 2 * h, do: "error"}, {at: 3 * h, do: "ok"}}, "firing off firing resolved"},
		{"disabled and deleted while it works", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "ok"}, {at: 2 * h, do: "disable"}, {at: 3 * h, do: "delete"}}, "firing resolved"},
		{"disabled during a failure the rule does not report", "missed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "disable"}}, ""},
		{"disabled during a failure in a silence", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "silence"}, {at: 10 * m, do: "error"}, {at: 3 * h, do: "disable"}}, ""},
		{"a new outage begins in the run that ends the old one, and lasts two days", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "ok", quiet: true}, {at: h + 5*m, do: "error"}, {at: 49 * h, do: "ok"}}, "firing resolved firing resolved"},
		{"two outages in one second", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: h, do: "error", quiet: true}, {at: h + 100*ms, do: "ok", quiet: true}, {at: h + 200*ms, do: "error", quiet: true}, {at: h + 300*ms, do: "ok"}}, "firing resolved firing resolved"},
		{"two outages end in one second", "failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: h, do: "error"}, {at: 2 * h, do: "ok"}, {at: 2*h + 200*ms, do: "error"}, {at: 2*h + 300*ms, do: "delete"}}, "firing resolved firing off"},
		{"two outages, the second one with the time of the first", "missed timeout failed",
			[]monitorStep{{at: 0, do: "rule"}, {at: h, do: "start A"}, {at: 2 * h, do: "sweep", quiet: true}, {at: 2*h + 5*time.Second, do: "ok", quiet: true},
				{at: h, do: "start B", quiet: true}, {at: 2 * h, do: "sweep"}, {at: 3 * h, do: "ok"}}, "firing resolved firing resolved"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := newMonitorPlay(t, strings.Fields(tt.on)...).play(t, tt.steps); got != tt.want {
				t.Fatalf("sent %q, want %q", got, tt.want)
			}
		})
	}
}

// The sweep and the rule run once a minute, as on a server.
func TestMonitorFailuresNoticedLate(t *testing.T) {
	const h, m, s = time.Hour, time.Minute, time.Second
	const slot = 138 * h
	for _, tt := range []struct {
		name       string
		maxRuntime int
		steps      []monitorStep
		want       string
	}{
		{"a late run times out just after another one worked", 20,
			[]monitorStep{{at: slot, do: "sweep"}, {at: slot + 10*m, do: "start A"}, {at: slot + 30*m + 40*s, do: "ok B"}}, "firing resolved firing"},
		{"the same, and the next run works", 20,
			[]monitorStep{{at: slot, do: "sweep"}, {at: slot + 10*m, do: "start A"}, {at: slot + 30*m + 40*s, do: "ok B"}, {at: slot + 50*m, do: "ok"}}, "firing resolved firing resolved"},
		{"a run times out just after another one worked", 20,
			[]monitorStep{{at: slot - h, do: "error"}, {at: slot - 50*m, do: "start A"}, {at: slot - 30*m + 20*s, do: "ok B"}}, "firing resolved firing"},
		{"the server is stopped when the run times out", 20,
			[]monitorStep{{at: slot - 3*h, do: "error"}, {at: slot - 3*h + 5*m, do: "start A"}, {at: slot - 3*h + 10*m, do: "ok B"}, {at: slot - 3*h + 10*m + 5*s, do: "stop"}, {at: slot - h, do: "go"}}, "firing resolved firing"},
		{"the server is stopped for longer than a day", 20,
			[]monitorStep{{at: slot - 40*h, do: "start A"}, {at: slot - 40*h + 5*m, do: "stop"}, {at: slot - 10*h, do: "go"}, {at: slot - 9*h, do: "ok"}}, "firing resolved"},
		{"a late run works longer than the maximum runtime after the miss", 20,
			[]monitorStep{{at: slot, do: "sweep"}, {at: slot + 10*m, do: "start A"}, {at: slot + 15*m, do: "ok B"}, {at: slot + 29*m, do: "ok A"}}, "firing resolved"},
		{"the server is stopped for three days", 20,
			[]monitorStep{{at: slot - 100*h, do: "start A"}, {at: slot - 100*h + 5*m, do: "stop"}, {at: slot - 28*h, do: "go"}, {at: slot - 27*h, do: "ok"}}, "firing resolved"},
		{"the same, a run is missed too", 20,
			[]monitorStep{{at: slot - 30*h, do: "start A"}, {at: slot - 30*h + 5*m, do: "stop"}, {at: slot + 42*h, do: "go"}, {at: slot + 43*h, do: "ok"}}, "firing resolved"},
		{"the same, the run says that it worked before the sweep", 1440,
			[]monitorStep{{at: slot - 100*h, do: "start A"}, {at: slot - 100*h + 5*m, do: "stop"}, {at: slot - 28*h + 5*s, do: "ok A"}, {at: slot - 28*h + 6*s, do: "go"}}, ""},
		{"a run ends in the time without monitoring", 20,
			[]monitorStep{{at: slot - 100*h, do: "start A"}, {at: slot - 100*h + 5*m, do: "disable"}, {at: slot - 28*h, do: "enable"}, {at: slot - 28*h + 5*m, do: "start B"}}, ""},
		{"a run goes on after monitoring is turned on", 20,
			[]monitorStep{{at: slot - 28*h, do: "start A"}, {at: slot - 28*h + 5*m, do: "disable"}, {at: slot - 28*h + 10*m, do: "enable"}, {at: slot - 28*h + 15*m, do: "ok B"}}, "firing"},
		{"a time-out a day after the start", 1440,
			[]monitorStep{{at: slot - 30*h, do: "start"}, {at: slot - 30*h + 5*m, do: "stop"}, {at: slot - 6*h - 2*m, do: "go"}, {at: slot - 5*h, do: "ok"}}, "firing resolved"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newMonitorPlay(t, "missed", "timeout", "failed")
			p.maxRuntime = tt.maxRuntime
			p.do(t, monitorStep{do: "rule"})
			p.do(t, monitorStep{do: "ok"})
			if got := p.playMinutes(t, tt.steps); got != tt.want {
				t.Fatalf("sent %q, want %q", got, tt.want)
			}
		})
	}
}

// Whatever happens, after a run of the rule an incident is open exactly while the
// monitor fails in a way that the rule reports.
func TestMonitorIncidentsFollowTheMonitor(t *testing.T) {
	for _, on := range []string{"missed timeout failed", "failed", "timeout"} {
		t.Run(on, func(t *testing.T) { followTheMonitor(t, strings.Fields(on)) })
	}
}

func followTheMonitor(t *testing.T, on []string) {
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	rnd := rand.New(rand.NewPCG(seed, 0))
	p := newMonitorPlay(t, on...)
	p.do(t, monitorStep{do: "rule"})
	var at time.Duration
	var log []string
	for range 400 {
		at += time.Duration(1+rnd.IntN(90*60)) * time.Second
		if rnd.IntN(40) == 0 {
			p.runRule(t) // it looks back one day
			at += time.Duration(rnd.IntN(60)) * time.Hour
		}
		run := " " + strconv.Itoa(rnd.IntN(4))
		do := []string{"ok", "error", "ok" + run, "error" + run, "start" + run, "start" + run, "sweep", "sweep", "disable", "enable", "enable", "delete"}[rnd.IntN(12)]
		all, err := p.store.ListMonitors(context.Background(), p.siteID)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 0 && slices.Contains([]string{"disable", "enable", "delete"}, do) {
			do = "ok"
		}
		if strings.HasSuffix(do, run) && rnd.IntN(3) == 0 {
			delete(p.ids, run[1:])
		}
		log = append(log, at.String()+" "+do)
		p.do(t, monitorStep{at: at, do: do})
		if rnd.IntN(3) == 0 {
			continue
		}
		p.runRule(t)
		// The monitor's own status can change to another kind during an outage.
		var last string
		if err := p.pool.QueryRow(context.Background(), `select coalesce((select status from app_monitor_events order by id desc limit 1), '')`).Scan(&last); err != nil {
			t.Fatal(err)
		}
		failing := slices.Contains(on, monitorTriggerName(last))
		sent := strings.Fields(p.sent(t))
		for i, what := range sent {
			if (what == ruleStatusFiring) != (i%2 == 0) {
				t.Fatalf("sent %v\n%s", sent, strings.Join(log, "\n"))
			}
		}
		if open := len(sent)%2 == 1; open != failing {
			t.Fatalf("incident open: %t, monitor fails: %t\n%s", open, failing, strings.Join(log, "\n"))
		}
	}
	if t.Failed() {
		t.Log(strings.Join(log, "\n"))
	}
}

// storeAsBefore moves the events to where releases without app_monitor_events kept
// them, and lets the migration copy them back. reported are the times of the failures
// that such a release sent an alert for; oldKey is the time in its keys. It returns
// the last of these keys.
func (p *monitorPlay) storeAsBefore(t *testing.T, reported []time.Duration, oldKey string) (last string) {
	t.Helper()
	file, err := os.ReadFile("../db/migrations/0340_app_monitor_events.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, insert, ok := strings.Cut(string(file), "\nWITH ")
	insert, _, _ = strings.Cut(insert, "\nALTER TABLE") // the table has its foreign key already
	if !ok {
		t.Fatal("the migration copies nothing")
	}
	insert = strings.ReplaceAll("WITH "+insert, "now()", "'"+p.now.Format(time.RFC3339)+"'::timestamptz")
	if _, err := p.pool.Exec(context.Background(), `create table moved (at timestamptz, ts timestamptz, expected_at timestamptz, monitor_id bigint, status text);
do $$ declare e record; row_ts timestamptz; begin
  for e in select * from app_monitor_events order by id loop
    if e.status = 'ok' then
      update app_checkins set recovery_at = e.at where monitor_id = e.monitor_id and ts = e.at;
    else -- the row of a run has the time of its start
      select ts into row_ts from app_checkins where monitor_id = e.monitor_id and
        (ts = e.at or ts < e.at and status = e.status and failure_status is distinct from e.status) order by ts desc limit 1;
      insert into moved values (e.at, row_ts, e.expected_at, e.monitor_id, e.status);
      update app_checkins set failure_status = e.status where monitor_id = e.monitor_id and ts = row_ts;
    end if;
    if not found then raise 'no check-in for %', e; end if;
  end loop;
  delete from app_monitor_events;
end $$`); err != nil {
		t.Fatal(err)
	}
	for _, at := range reported {
		if err := p.pool.QueryRow(context.Background(), `insert into app_alert_fired(alert_id,dedup_key,fired_at)
  select $1, 'monitor:'||monitor_id||':'||`+oldKey+`||':'||status, $2::timestamptz + interval '1 minute'
  from moved where at=$2 returning dedup_key`, p.alert.ID, p.begin.Add(at)).Scan(&last); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.pool.Exec(context.Background(), insert); err != nil {
		t.Fatal(err)
	}
	return last
}

// Releases up to v0.1.39 used the expected time in the key of a failure, and did
// not send the recovery of an outage longer than a day.
func TestMonitorAlertsAfterAnUpdate(t *testing.T) {
	const h, m = time.Hour, time.Minute
	for _, tt := range []struct {
		name     string
		before   []monitorStep
		reported []time.Duration // the failures the old release reported
		after    []monitorStep
		want     string
		sameSlot bool // two failures of the same kind before the same slot
	}{
		{"an open incident is not reported again, and closes",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}}, []time.Duration{0},
			[]monitorStep{{at: 2 * h, do: "ok"}}, "resolved", false},
		{"a new failure before the same slot is reported",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "ok"}}, []time.Duration{0},
			[]monitorStep{{at: 2 * h, do: "error"}, {at: 3 * h, do: "ok"}}, "resolved firing resolved", false},
		{"the recovery of a long outage does not end the next one",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: 130 * h, do: "ok"}, {at: 138 * h, do: "ok"}, {at: 140 * h, do: "error"}}, []time.Duration{0, 140 * h},
			[]monitorStep{{at: 145 * h, do: "ok"}}, "resolved", false},
		{"an open incident closes when the monitor is disabled",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}}, []time.Duration{0},
			[]monitorStep{{at: 2 * h, do: "disable"}}, "off", false},
		{"a time-out noticed after a recovery is not ended by it",
			[]monitorStep{{at: 0, do: "rule"}, {at: 138*h + 2*time.Minute, do: "sweep"}, {at: 138*h + 10*time.Minute, do: "start A"},
				{at: 138*h + 32*time.Minute, do: "ok B"}, {at: 138*h + 33*time.Minute, do: "sweep"}}, []time.Duration{138*h + 2*time.Minute},
			[]monitorStep{{at: 140 * h, do: "ok"}}, "resolved firing resolved", false},
		{"the run that timed out last started before another failure",
			[]monitorStep{{at: 0, do: "rule"}, {at: h, do: "start A"}, {at: h + 2*m, do: "error"}, {at: h + 5*m, do: "ok"}, {at: h + 21*m, do: "sweep"}}, []time.Duration{h + 2*m, h + 21*m},
			[]monitorStep{{at: 3 * h, do: "ok"}}, "resolved", false},
		{"the run that failed last started before another failure",
			[]monitorStep{{at: 0, do: "rule"}, {at: h, do: "start A"}, {at: h + 2*m, do: "error"}, {at: h + 5*m, do: "ok"}, {at: h + 10*m, do: "error A"}}, []time.Duration{h + 2*m, h + 10*m},
			[]monitorStep{{at: 3 * h, do: "ok"}}, "resolved", true},
		{"a time-out noticed long after the start is not reported yet",
			[]monitorStep{{at: 0, do: "rule"}, {at: h, do: "start A"}, {at: 2 * h, do: "error"}, {at: 2*h + m, do: "ok"}, {at: 2*h + 2*m, do: "sweep"}}, []time.Duration{2 * h},
			[]monitorStep{{at: 4 * h, do: "ok"}}, "resolved firing resolved", false},
	} {
		for release, key := range map[string]string{"v0.1.39": "extract(epoch from expected_at)::bigint", "after v0.1.39": "(extract(epoch from ts)*1000000)::bigint"} {
			t.Run(tt.name+", "+release, func(t *testing.T) {
				if release == "v0.1.39" && tt.sameSlot {
					t.Skip("it sent only one alert for a slot")
				}
				p := newMonitorPlay(t, "missed", "timeout", "failed")
				p.do(t, monitorStep{at: -time.Hour, do: "ok"}) // from here on there is an expected time
				for _, step := range tt.before {
					p.do(t, step)
				}
				last := p.storeAsBefore(t, tt.reported, key)
				// The rule runs once more before anything else happens.
				steps := append([]monitorStep{{at: tt.after[0].at - time.Hour/2, do: "sweep"}}, tt.after...)
				if got := p.play(t, steps); got != tt.want {
					t.Fatalf("sent %q, want %q", got, tt.want)
				}
				if got := p.deliverer.notifications[0].Rule.OpenedBy; got != last {
					t.Fatalf("the first recovery closes %q, want %q", got, last)
				}
			})
		}
	}
}

// The same with several things at a time, as on a server: check-ins, sweeps and
// changes by a user.
func TestMonitorIncidentsWithParallelSteps(t *testing.T) {
	ctx := context.Background()
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	rnd := rand.New(rand.NewPCG(seed, 0))
	p := newMonitorPlay(t, "missed", "timeout", "failed")
	p.do(t, monitorStep{do: "rule"})
	p.do(t, monitorStep{do: "ok"})
	var log []string
	ids := []string{appmonitors.NewUUID(), appmonitors.NewUUID(), appmonitors.NewUUID()}
	at := time.Duration(0)
	for range 120 {
		at += time.Duration(1+rnd.IntN(60)) * time.Minute
		p.now = p.begin.Add(at + 30*time.Second)
		all, err := p.store.ListMonitors(ctx, p.siteID)
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		if len(all) == 1 {
			id = all[0].ID
		}
		steps := make([]string, 2+rnd.IntN(5))
		errs := make([]error, len(steps))
		var wg sync.WaitGroup
		for i := range steps {
			do := []string{"ok", "error", appmonitors.StatusInProgress, "ok", "error", "sweep", "sweep", "disable", "enable", "enable", "delete"}[rnd.IntN(11)]
			run := ids[rnd.IntN(3)]
			if rnd.IntN(3) == 0 {
				run = appmonitors.NewUUID()
			}
			steps[i] = do
			when := p.begin.Add(at + time.Duration(i)*time.Second)
			store := appmonitors.NewStore(p.pool, func() time.Time { return when })
			wg.Go(func() {
				switch do {
				case "sweep":
					_, _, errs[i] = store.Sweep(ctx, when)
				case "disable", "enable":
					off := do == "disable"
					_, errs[i] = store.Update(ctx, p.siteID, id, appmonitors.Patch{Disabled: &off})
				case "delete":
					errs[i] = store.Delete(ctx, p.siteID, id)
				default:
					errs[i] = store.Record(ctx, appmonitors.CheckIn{SiteID: p.siteID, Slug: "nightly", Environment: "production", ID: run, Status: do, At: when,
						Config: &appmonitors.Config{ScheduleType: appmonitors.ScheduleCrontab, Schedule: "0 * * * *", MarginMinutes: 1, MaxRuntimeMinutes: 20}})
				}
			})
		}
		if rnd.IntN(2) == 0 {
			p.runRule(t)
		}
		wg.Wait()
		log = append(log, at.String()+" "+strings.Join(steps, ", "))
		for i, err := range errs {
			if err != nil && !errors.Is(err, appmonitors.ErrNotFound) && !errors.Is(err, pgx.ErrNoRows) { // deleted in the meantime
				t.Fatalf("%s: %v\n%s", steps[i], err, log[len(log)-1])
			}
		}
		if rnd.IntN(3) == 0 {
			ids[rnd.IntN(3)] = appmonitors.NewUUID()
		}
		p.runRule(t)
		if all, err = p.store.ListMonitors(ctx, p.siteID); err != nil {
			t.Fatal(err)
		}
		failing := len(all) == 1 && all[0].Status != appmonitors.StatusOK && all[0].Status != appmonitors.StatusDisabled
		sent := strings.Fields(p.sent(t))
		for i, what := range sent {
			if (what == ruleStatusFiring) != (i%2 == 0) {
				t.Fatalf("sent %v\n%s", sent, strings.Join(log, "\n"))
			}
		}
		if open := len(sent)%2 == 1; open != failing || t.Failed() {
			t.Fatalf("incident open: %t, monitor fails: %t\n%s", open, failing, strings.Join(log, "\n"))
		}
	}
}

// One monitor starts or stops failing more often than a rule reads events.
func TestAFlappingMonitorDoesNotHoldBackTheOthers(t *testing.T) {
	const events = 2*appCandidateLimit + 2*appmonitors.MaxMonitorsPerSite
	for name, change := range map[string]func(*Rule){
		"its alerts are sent":            func(r *Rule) { r.Trigger.Monitor.Slugs = nil },
		"the rule has no such monitor":   func(*Rule) {},
		"the rule has another kind":      func(r *Rule) { r.Trigger.Monitor.Slugs, r.Trigger.Monitor.On = nil, []string{"failed"} },
		"the rule sends no recovery":     func(r *Rule) { r.Trigger.Monitor.Slugs, r.NotifyOnResolve = nil, new(bool) },
		"the rule has an environment":    func(r *Rule) { r.Trigger.Monitor.Slugs, r.Filters.Environments = nil, []string{"production"} },
		"its alerts are held by silence": func(r *Rule) { r.Trigger.Monitor.Slugs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			p := newMonitorPlay(t, "failed", "missed")
			change(&p.rule)
			p.do(t, monitorStep{do: "rule"})
			p.do(t, monitorStep{do: "ok"})
			if strings.Contains(name, "silence") {
				p.do(t, monitorStep{do: "silence"})
			}
			environment := "production"
			if len(p.rule.Filters.Environments) > 0 {
				environment = "staging"
			}
			if _, err := p.pool.Exec(ctx, `insert into app_monitor_events (site_id, monitor_id, slug, environment, status, at)
  select $1, 99, 'flapping', $2, case when n % 2 = 1 then 'missed' else 'ok' end, $3::timestamptz + n * interval '1 second' from generate_series(1, $4::int) n order by n`,
				p.siteID, environment, p.begin, events); err != nil {
				t.Fatal(err)
			}
			for i := range events/appMaxPerRun + 1 {
				p.now = p.begin.Add(20*time.Minute + time.Duration(i)*time.Second)
				p.runRule(t)
			}
			before := p.deliverer.notifications
			for i, n := range before {
				want := ruleStatusFiring
				if i%2 == 1 && p.rule.NotifyOnResolve == nil {
					want = ruleStatusResolve
				}
				if n.Rule.Status != want {
					t.Fatalf("notice %d is %s, want %s", i, n.Rule.Status, want)
				}
			}
			if want := map[string]int{"its alerts are sent": events, "the rule sends no recovery": events / 2}[name]; len(before) != want {
				t.Fatalf("%d notices of the flapping monitor, want %d", len(before), want)
			}
			p.do(t, monitorStep{at: 2 * time.Hour, do: "error"})
			p.runRule(t)
			p.do(t, monitorStep{at: 3 * time.Hour, do: "ok"})
			p.runRule(t)
			var got []string
			for _, n := range p.deliverer.notifications[len(before):] {
				got = append(got, n.App.MonitorSlug+" "+n.Rule.Status)
			}
			want := []string{"nightly firing", "nightly resolved"}
			if name == "the rule sends no recovery" {
				want = want[:1]
			}
			if !slices.Equal(got, want) {
				t.Fatalf("then sent %v, want %v", got, want)
			}
		})
	}
}

// Runs that overlap could store two ends in a row before events had their own table.
func TestMonitorCopiedEventsWithTwoEnds(t *testing.T) {
	ctx := context.Background()
	p := newMonitorPlay(t, "missed", "timeout", "failed")
	p.do(t, monitorStep{do: "rule"})
	insert := func(status string, at time.Duration) {
		if _, err := p.pool.Exec(ctx, `insert into app_monitor_events(site_id, monitor_id, slug, environment, status, at, old_at)
values ($1, 9, 'nightly', 'production', $2, $3, $3)`, p.siteID, status, p.begin.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	fired := func(key string, at time.Duration) {
		if _, err := p.pool.Exec(ctx, `insert into app_alert_fired values ($1, 'monitor:9:' || $2, $3)`, p.alert.ID, key, p.begin.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	at := func(d time.Duration) time.Time { return p.begin.Add(d) }
	const m = time.Minute
	insert("timeout", 60*m) // the start of the run, noticed after 81 minutes
	insert("error", 62*m)
	insert("ok", 65*m)
	insert("ok", 90*m) // the server stops before the rule runs
	fired(fmt.Sprintf("%d:error", at(62*m).UnixMicro()), 62*m)
	fired(fmt.Sprintf("%d:resolved", at(65*m).Unix()), 66*m)
	fired(fmt.Sprintf("%d:timeout", at(60*m).UnixMicro()), 82*m)
	p.now = at(92 * m)
	p.runRule(t)
	p.runRule(t)
	if got := p.sent(t); got != "resolved" {
		t.Errorf("sent %q, want one recovery", got)
	}
}

// A rule that is changed during an outage still closes the incident that it opened,
// and only that.
func TestMonitorRuleChangedDuringAnOutage(t *testing.T) {
	const h = time.Hour
	for name, change := range map[string]string{
		"kind":        `jsonb_set(rule, '{trigger,monitor,on}', '["missed"]')`,
		"monitor":     `jsonb_set(rule, '{trigger,monitor,slugs}', '["other"]')`,
		"environment": `jsonb_set(rule, '{filters}', '{"environments":["staging"]}')`,
		"release":     `jsonb_set(rule, '{filters}', '{"releases":["2.0"]}')`,
	} {
		// The rule looks at the events of a day, so it no longer sees the start of the second.
		for _, outage := range []time.Duration{h, 26 * h} {
			t.Run(fmt.Sprint(name, " ", outage), func(t *testing.T) {
				p := newMonitorPlay(t, "missed", "timeout", "failed")
				p.do(t, monitorStep{do: "rule"})
				p.do(t, monitorStep{at: h, do: "error"})
				p.runRule(t)
				if tag, err := p.pool.Exec(context.Background(), `update alerts set rule = `+change+` where id = $1`, p.alert.ID); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the rule: %v, %v", tag, err)
				}
				for i, do := range []string{"ok", "error", "ok"} {
					p.do(t, monitorStep{at: h + outage + time.Duration(i)*h, do: do})
					p.runRule(t)
					p.runRule(t)
				}
				if got := p.sent(t); got != "firing resolved" {
					t.Errorf("sent %q, want the end of the first outage only", got)
				}
			})
		}
	}
}

// The last key is that of the last event, also when the clock was set back.
func TestLastFiredKeyAfterTheClockWasSetBack(t *testing.T) {
	ctx := context.Background()
	p := newMonitorPlay(t, "failed")
	p.do(t, monitorStep{do: "rule"})
	store := NewAppStore(p.pool)
	for i, key := range []string{"monitor:9:1790000000:resolved", "monitor:9:event8:error", "monitor:9:event9:resolved", "monitor:9:event10:error"} {
		if _, err := p.pool.Exec(ctx, `insert into app_alert_fired values ($1, $2, $3)`, p.alert.ID, key, p.begin.Add(-time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if key, _, err := store.LastFiredKey(ctx, p.alert.ID, "monitor:9:"); err != nil || key != "monitor:9:event10:error" {
		t.Errorf("last key = %q, %v", key, err)
	}
}

type monitorQueryRecorder struct{ query appmonitors.AlertQuery }

func (r *monitorQueryRecorder) AlertEvents(_ context.Context, q appmonitors.AlertQuery) ([]appmonitors.AlertEvent, error) {
	r.query = q
	return nil, nil
}

func TestMonitorReleaseQuery(t *testing.T) {
	src := &monitorQueryRecorder{}
	e := RuleEvaluator{monitors: src, app: &fakeAppSource{}}
	rule := monitorRule(&ruleFixture{}, "failed")
	rule.Filters.Releases = []string{"2.0"}
	if _, err := e.monitorCandidates(t.Context(), Alert{Rule: &rule}, sites.Site{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(src.query.Releases, rule.Filters.Releases) {
		t.Fatalf("missing release filter in %+v", src.query)
	}
}

func TestMonitorReleaseFilterAndRecovery(t *testing.T) {
	f := newRuleFixture(t)
	rule := monitorRule(f, "failed")
	rule.Filters.Releases = []string{"2.0"}
	f.newRule(t, "Nightly", rule)
	store := appmonitors.NewStore(f.pool, func() time.Time { return f.now })
	record := func(status, release string) {
		t.Helper()
		f.now = f.now.Add(time.Minute)
		if err := store.Record(t.Context(), appmonitors.CheckIn{
			SiteID: f.siteID, Slug: "nightly", Environment: "production", At: f.now,
			ID: appmonitors.NewUUID(), Status: status, Release: release,
			Config: &appmonitors.Config{ScheduleType: appmonitors.ScheduleInterval, Schedule: "1 hour", FailureThreshold: 1},
		}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want int) {
		t.Helper()
		if err := f.evaluator().WithMonitors(store).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := len(f.deliverer.notifications); got != want {
			t.Fatalf("deliveries = %d, want %d", got, want)
		}
	}
	record("ok", "1.0")
	record("error", "1.0")
	run(0)
	record("ok", "2.0")
	record("error", "")
	record("ok", "2.0")
	run(0)
	record("error", "2.0")
	run(1)
	record("ok", "3.0")
	run(2)
	if f.lastRule(t).Status != "resolved" {
		t.Fatal("missing recovery on another release")
	}
	record("error", "2.0")
	record("ok", "")
	run(4)
	if f.lastRule(t).Status != "resolved" {
		t.Fatal("missing recovery in the same evaluation")
	}
}
