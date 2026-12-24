package alerts

import (
	"context"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appmonitors"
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
	// them; or sweep, rule, silence (one hour).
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
}

func newMonitorPlay(t *testing.T, on ...string) *monitorPlay {
	f := newRuleFixture(t)
	// A Tuesday: the slot, Monday at 2:00, is 138 hours away.
	day := f.now.Truncate(24 * time.Hour)
	for day.Weekday() != time.Tuesday {
		day = day.AddDate(0, 0, 1)
	}
	return &monitorPlay{ruleFixture: f, rule: monitorRule(f, on...), begin: day.Add(8 * time.Hour),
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
			Config: &appmonitors.Config{ScheduleType: appmonitors.ScheduleCrontab, Schedule: "0 2 * * 1", MarginMinutes: 1, MaxRuntimeMinutes: 20}})
	case "sweep":
		_, _, err = p.store.Sweep(ctx, p.now)
	case "rule":
		p.alert = p.newRule(t, "Weekly job", p.rule)
		_, err = p.pool.Exec(ctx, `update alerts set created_at=$2 where id=$1`, p.alert.ID, p.now)
	case "silence":
		from, to := p.now, p.now.Add(time.Hour)
		_, err = p.service.CreateSilence(ctx, p.principal, p.siteID, SilenceInput{Kind: SilenceKindSilence, StartsAt: &from, EndsAt: &to})
	default:
		t.Fatalf("unknown step %q", step.do)
	}
	if err != nil {
		t.Fatalf("%s: %v", step.do, err)
	}
}

// play runs the rule after each step and every half hour, until a day after the
// last step. It returns the statuses the rule sent, in order.
func (p *monitorPlay) play(t *testing.T, steps []monitorStep) string {
	t.Helper()
	run := func() {
		t.Helper()
		if err := p.silenceEval(nil).WithMonitors(p.store).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	at := steps[0].at
	for end := steps[len(steps)-1].at + 27*time.Hour; at <= end; at += 30 * time.Minute {
		for len(steps) > 0 && steps[0].at <= at {
			step := steps[0]
			steps = steps[1:]
			if p.do(t, step); !step.quiet {
				run()
			}
		}
		p.now = p.begin.Add(at)
		run()
	}
	var sent []string
	open := ""
	for _, n := range p.deliverer.notifications {
		if n.Rule.Status == ruleStatusFiring {
			open = pagerDutyDedupKey(n)
		} else if key := pagerDutyDedupKey(n); n.Rule.OpenedBy == "" || open != "" && key != open {
			t.Errorf("a recovery has the PagerDuty key %q, its failure %q", key, open)
		}
		sent = append(sent, n.Rule.Status)
	}
	return strings.Join(sent, " ")
}

func TestMonitorOutagesAreReportedOnce(t *testing.T) {
	const h, m = time.Hour, time.Minute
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
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := newMonitorPlay(t, strings.Fields(tt.on)...).play(t, tt.steps); got != tt.want {
				t.Fatalf("sent %q, want %q", got, tt.want)
			}
		})
	}
}

// Releases up to v0.1.38 used the expected time in the key of a failure, and did
// not send the recovery of an outage longer than a day.
func TestMonitorAlertsAfterAnUpdate(t *testing.T) {
	const h = time.Hour
	for _, tt := range []struct {
		name     string
		before   []monitorStep
		reported []time.Duration // the failures the old release reported
		after    []monitorStep
		want     string
	}{
		{"an open incident is not reported again, and closes",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}}, []time.Duration{0},
			[]monitorStep{{at: 2 * h, do: "ok"}}, "resolved"},
		{"a new failure before the same slot is reported",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: h, do: "ok"}}, []time.Duration{0},
			[]monitorStep{{at: 2 * h, do: "error"}, {at: 3 * h, do: "ok"}}, "resolved firing resolved"},
		{"the recovery of a long outage does not end the next one",
			[]monitorStep{{at: 0, do: "rule"}, {at: 0, do: "error"}, {at: 130 * h, do: "ok"}, {at: 138 * h, do: "ok"}, {at: 140 * h, do: "error"}}, []time.Duration{0, 140 * h},
			[]monitorStep{{at: 145 * h, do: "ok"}}, "resolved"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newMonitorPlay(t, "failed")
			p.do(t, monitorStep{at: -time.Hour, do: "ok"}) // from here on there is an expected time
			for _, step := range tt.before {
				p.do(t, step)
			}
			var last string
			for _, at := range tt.reported {
				ts := p.begin.Add(at)
				if err := p.pool.QueryRow(context.Background(), `insert into app_alert_fired(alert_id,dedup_key,fired_at)
  select $1, 'monitor:'||monitor_id||':'||extract(epoch from expected_at)::bigint||':error', $2::timestamptz + interval '1 minute'
  from app_checkins where site_id=$3 and ts=$2 and failure_status='error' returning dedup_key`, p.alert.ID, ts, p.siteID).Scan(&last); err != nil {
					t.Fatal(err)
				}
			}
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
