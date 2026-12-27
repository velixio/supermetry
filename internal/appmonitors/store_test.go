package appmonitors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

func ts(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestTransition(t *testing.T) {
	l := Limits{FailureThreshold: 2, RecoveryThreshold: 2}
	s := State{Status: StatusOK}
	s, o := Transition(s, l, StatusError)
	if s.Status != StatusOK || o != OutcomeNone || s.Failures != 1 {
		t.Fatalf("first failure under threshold 2: %+v %v", s, o)
	}
	s, o = Transition(s, l, StatusError)
	if s.Status != StatusError || o != OutcomeFailure {
		t.Fatalf("second failure should open: %+v %v", s, o)
	}
	s, o = Transition(s, l, StatusMissed)
	if s.Status != StatusMissed || o != OutcomeNone {
		t.Fatalf("further failures do not alert again: %+v %v", s, o)
	}
	s, o = Transition(s, l, StatusOK)
	if s.Status != StatusMissed || o != OutcomeNone {
		t.Fatalf("one ok under recovery threshold 2: %+v %v", s, o)
	}
	s, o = Transition(s, l, StatusOK)
	if s.Status != StatusOK || o != OutcomeRecovery || s.Failures != 0 {
		t.Fatalf("second ok recovers: %+v %v", s, o)
	}
	if got, o := Transition(State{Status: StatusDisabled}, l, StatusError); got.Status != StatusDisabled || o != OutcomeNone {
		t.Fatal("disabled monitors never change")
	}
	// A lone failure between oks never crosses the threshold.
	s = State{Status: StatusOK}
	s, _ = Transition(s, l, StatusError)
	s, _ = Transition(s, l, StatusOK)
	if s.Failures != 0 {
		t.Fatalf("ok resets the failure streak: %+v", s)
	}
}

func TestParseSchedule(t *testing.T) {
	if _, err := ParseSchedule(ScheduleInterval, "2 hour", "UTC"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][3]string{{"interval", "0 hour", "UTC"}, {"interval", "2 fortnight", "UTC"}, {"crontab", "61 * * * *", "UTC"}, {"crontab", "* * * * *", "Nowhere/City"}, {"weekly", "x", "UTC"}, {"crontab", "0 0 31 2 *", "UTC"}} {
		if _, err := ParseSchedule(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("ParseSchedule(%v) should fail", bad)
		}
	}
	if _, ok := NormalizeUUID("0123456789ABCDEF0123456789abcdef"); !ok {
		t.Fatal("32 hex digits are a uuid")
	}
	if _, ok := NormalizeUUID("not-a-uuid"); ok {
		t.Fatal("garbage is not a uuid")
	}
}

type fixture struct {
	pool  *pgxpool.Pool
	store *Store
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	f := &fixture{pool: pool, now: ts("2026-11-20T10:00:00Z")}
	f.store = NewStore(pool, func() time.Time { return f.now })
	return f
}

func intervalCfg(n string, margin, maxRun int) *Config {
	return &Config{ScheduleType: ScheduleInterval, Schedule: n, MarginMinutes: margin, MaxRuntimeMinutes: maxRun}
}

func (f *fixture) checkin(t *testing.T, at, id, status string, cfg *Config) error {
	t.Helper()
	return f.store.Record(context.Background(), CheckIn{SiteID: 7, Slug: "nightly", Environment: "production", ID: id, Status: status, At: ts(at), Config: cfg})
}

func (f *fixture) sweep(t *testing.T, at string) (int, int) {
	t.Helper()
	f.now = ts(at)
	m, to, err := f.store.Sweep(context.Background(), f.now)
	if err != nil {
		t.Fatal(err)
	}
	return m, to
}

func (f *fixture) events(t *testing.T) []AlertEvent {
	t.Helper()
	ev, err := f.store.AlertEvents(context.Background(), AlertQuery{SiteID: 7, Since: ts("2026-11-01T00:00:00Z"), Failures: []string{StatusError, StatusMissed, StatusTimeout}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

const (
	id1 = "11111111-1111-4111-8111-111111111111"
	id2 = "22222222-2222-4222-8222-222222222222"
	id3 = "33333333-3333-4333-8333-333333333333"
)

func TestUnknownSlugWithoutConfigIsRejected(t *testing.T) {
	f := newFixture(t)
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, nil); !errors.Is(err, ErrUnknownMonitor) {
		t.Fatalf("err = %v, want ErrUnknownMonitor", err)
	}
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, &Config{MarginMinutes: 5}); !errors.Is(err, ErrUnknownMonitor) {
		t.Fatalf("config without a schedule: err = %v, want ErrUnknownMonitor", err)
	}
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, &Config{Refused: "unknown schedule type"}); !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "unknown schedule type") {
		t.Fatalf("unreadable schedule: err = %v, want ErrInvalidConfig", err)
	}
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, &Config{ScheduleType: "interval", Schedule: "nope"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v, want ErrInvalidConfig", err)
	}
}

// "Local" is the zone of the server, not of the job.
func TestServerZonesAreRefused(t *testing.T) {
	f := newFixture(t)
	cfg := func(tz string) *Config {
		return &Config{ScheduleType: ScheduleCrontab, Schedule: "0 2 * * *", TZ: tz}
	}
	for _, tz := range []string{"Local", "local", "localtime", "./localtime"} {
		err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, cfg(tz))
		if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), "depends on the server") {
			t.Errorf("zone %q: %v", tz, err)
		}
	}
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, cfg("Europe/Vienna")); err != nil {
		t.Fatal(err)
	}
	// Monitors that an older version stored with it keep working.
	if _, err := f.pool.Exec(context.Background(), `update app_monitors set tz = 'Local'`); err != nil {
		t.Fatal(err)
	}
	if err := f.checkin(t, "2026-11-20T10:02:00Z", id3, StatusOK, cfg("Local")); err != nil {
		t.Errorf("a stored monitor: %v", err)
	}
}

// The job of an existing monitor ran, whatever its settings say.
func TestRefusedSettingsKeepTheCheckIn(t *testing.T) {
	const cron = "0 2 * * *"
	for name, c := range map[string]struct {
		cfg    Config
		margin int
		reason string
		stored string
	}{
		"zone of the server":                   {Config{ScheduleType: ScheduleCrontab, Schedule: cron, TZ: "Local", MarginMinutes: 9}, 9, "depends on the server", "timezone"},
		"unknown zone":                         {Config{ScheduleType: ScheduleCrontab, Schedule: cron, TZ: "Mars/Base", MarginMinutes: 9}, 5, "Mars/Base", "timezone"},
		"schedule":                             {Config{ScheduleType: ScheduleCrontab, Schedule: "every day", MarginMinutes: 9}, 5, "", "schedule"},
		"unreadable schedule":                  {Config{Refused: "unknown schedule type", TZ: "Europe/Paris", MarginMinutes: 9}, 5, "unknown schedule type", "schedule"},
		"unknown zone and schedule":            {Config{ScheduleType: ScheduleCrontab, Schedule: "every day", TZ: "Mars/Base"}, 5, "", "timezone"},
		"zone of the server and schedule":      {Config{ScheduleType: ScheduleCrontab, Schedule: "every day", TZ: "Local"}, 5, "", "timezone"},
		"unknown zone and unreadable schedule": {Config{Refused: "unknown schedule type", TZ: "Mars/Base"}, 5, "", "timezone"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			first := &Config{ScheduleType: ScheduleCrontab, Schedule: cron, TZ: "Europe/Vienna", MarginMinutes: 5}
			if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, first); err != nil {
				t.Fatal(err)
			}
			if err := f.checkin(t, "2026-11-20T10:01:00Z", id2, StatusError, &c.cfg); !errors.Is(err, ErrSettingsRefused) || !strings.Contains(err.Error(), c.reason) {
				t.Errorf("error %v", err)
			}
			var status, schedule, tz, refused string
			var margin, stored int
			if err := f.pool.QueryRow(context.Background(), `select status, schedule, tz, checkin_margin_minutes, coalesce(refused_settings, ''),
  (select count(*) from app_checkins) from app_monitors`).Scan(&status, &schedule, &tz, &margin, &refused, &stored); err != nil {
				t.Fatal(err)
			}
			if status != StatusError || schedule != cron || tz != "Europe/Vienna" || margin != c.margin || refused != c.stored || stored != 2 {
				t.Errorf("status %s, schedule %s in %s, margin %d, refused %q, %d check-ins", status, schedule, tz, margin, refused, stored)
			}
		})
	}
}

func TestRefusedSettingsAreShownUntilRepaired(t *testing.T) {
	f := newFixture(t)
	good := &Config{ScheduleType: ScheduleCrontab, Schedule: "0 2 * * *", TZ: "Europe/Vienna"}
	bad := &Config{ScheduleType: ScheduleCrontab, Schedule: "every day", TZ: "Europe/Vienna"}
	n := 0
	send := func(cfg *Config, want string) Monitor {
		t.Helper()
		n++
		at := ts("2026-11-20T10:00:00Z").Add(time.Duration(n) * time.Minute).Format(time.RFC3339)
		if err := f.checkin(t, at, NewUUID(), StatusOK, cfg); err != nil && !errors.Is(err, ErrSettingsRefused) {
			t.Fatal(err)
		}
		return f.wantRefused(t, fmt.Sprintf("check-in %d", n), want)
	}
	send(good, "")
	send(bad, "schedule")
	send(nil, "schedule") // says nothing about its settings
	send(&Config{}, "schedule")
	send(&Config{MarginMinutes: 4}, "schedule")
	send(&Config{Ignored: []string{"checkin_margin"}}, "schedule")
	send(good, "")
	m := send(bad, "schedule")
	if m.NextExpectedAt == nil {
		t.Fatal("no next slot")
	}
	f.sweep(t, m.NextExpectedAt.Add(time.Hour).Format(time.RFC3339))
	f.wantRefused(t, "after a missed run", "schedule")
	margin := 7
	updated, err := f.store.Update(context.Background(), 7, m.ID, Patch{MarginMinutes: &margin})
	if err != nil || updated.RefusedSettings != nil {
		t.Fatalf("update: %+v, %v", updated, err)
	}
	f.wantRefused(t, "after a change in the dashboard", "")
}

func (f *fixture) wantRefused(t *testing.T, step, want string) Monitor {
	t.Helper()
	list, err := f.store.ListMonitors(context.Background(), 7)
	if err != nil || len(list) != 1 {
		t.Fatalf("%s: %+v, %v", step, list, err)
	}
	got := ""
	if list[0].RefusedSettings != nil {
		got = *list[0].RefusedSettings
	}
	if got != want {
		t.Fatalf("%s: refused %q, want %q", step, got, want)
	}
	return list[0]
}

// A stored time zone can be missing after a move to another server.
func TestStoredZoneThatIsNoLongerKnown(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	cfg := func(tz string) *Config {
		return &Config{ScheduleType: ScheduleCrontab, Schedule: "0 2 * * *", TZ: tz}
	}
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, cfg("Europe/Vienna")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update app_monitors set tz = 'Mars/Base'`); err != nil {
		t.Fatal(err)
	}
	before := f.wantRefused(t, "before", "timezone") // the page says it, also without a check-in
	for id, c := range map[string]*Config{id2: nil, id3: cfg("Mars/Base"), NewUUID(): {MarginMinutes: 9}} {
		if err := f.checkin(t, "2026-11-20T10:01:00Z", id, StatusError, c); !errors.Is(err, ErrSettingsRefused) || !strings.Contains(err.Error(), "Mars/Base") {
			t.Errorf("error %v", err)
		}
	}
	var stored int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_checkins`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if m := f.wantRefused(t, "unknown zone", "timezone"); stored != 4 || m.Status != StatusError || !m.NextExpectedAt.Equal(*before.NextExpectedAt) {
		t.Errorf("%d check-ins, %+v", stored, m)
	}
	// No check-in sent a wrong zone, so nothing is left when the server knows it again.
	var kept *string
	if err := f.pool.QueryRow(ctx, `select refused_settings from app_monitors`).Scan(&kept); err != nil || kept != nil {
		t.Errorf("saved %v, %v", kept, err)
	}
	if err := f.checkin(t, "2026-11-20T10:02:00Z", NewUUID(), StatusOK, cfg("Europe/Vienna")); err != nil {
		t.Errorf("a known zone does not repair the monitor: %v", err)
	}
	f.wantRefused(t, "repaired", "")
}

func (f *fixture) checkTimes(t *testing.T, last, next string) {
	t.Helper()
	monitors, err := f.store.ListMonitors(t.Context(), 7)
	if err != nil || len(monitors) != 1 {
		t.Fatalf("list monitors: %+v, %v", monitors, err)
	}
	m := monitors[0]
	if m.LastCheckinAt == nil || !m.LastCheckinAt.Equal(ts(last)) || m.NextExpectedAt == nil || !m.NextExpectedAt.Equal(ts(next)) {
		t.Fatalf("last check-in %v, next %v", m.LastCheckinAt, m.NextExpectedAt)
	}
}

func TestMonitorActivityKeepsLastReceivedCheckin(t *testing.T) {
	var m Monitor
	start := ts("2026-11-20T10:00:00Z")
	m.recordActivity(start, StatusInProgress, false)
	m.recordActivity(start.Add(30*time.Minute), StatusTimeout, false)
	m.recordActivity(start.Add(time.Hour), StatusMissed, false)
	m.recordActivity(start.Add(2*time.Hour), StatusMissed, false)
	if !m.LastCheckinAt.Equal(start) || !m.activeAt.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("last check-in %v, activity %v", m.LastCheckinAt, m.activeAt)
	}
	end := start.Add(45 * time.Minute)
	m.recordActivity(end, StatusOK, false)
	if !m.LastCheckinAt.Equal(end) || !m.activeAt.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("after delayed completion: last check-in %v, activity %v", m.LastCheckinAt, m.activeAt)
	}
}

// Interval 2 hours after an ok at 10:00Z expects 12:00Z; margin 5 gives no
// missed at 12:04Z, exactly one at 12:06Z and none at 12:07Z.
func TestMissedAfterMargin(t *testing.T) {
	f := newFixture(t)
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, intervalCfg("2 hour", 5, 30)); err != nil {
		t.Fatal(err)
	}
	ms, _ := f.store.ListMonitors(context.Background(), 7)
	if len(ms) != 1 || ms[0].NextExpectedAt == nil || !ms[0].NextExpectedAt.Equal(ts("2026-11-20T12:00:00Z")) {
		t.Fatalf("monitor after first ok: %+v", ms)
	}
	if m, _ := f.sweep(t, "2026-11-20T12:04:00Z"); m != 0 {
		t.Fatal("missed inside the margin")
	}
	if m, _ := f.sweep(t, "2026-11-20T12:06:00Z"); m != 1 {
		t.Fatalf("missed at 12:06 = %d, want 1", m)
	}
	if m, _ := f.sweep(t, "2026-11-20T12:07:00Z"); m != 0 {
		t.Fatal("second miss for the same slot")
	}
	f.checkTimes(t, "2026-11-20T10:00:00Z", "2026-11-20T14:00:00Z")
	ev := f.events(t)
	if len(ev) != 1 || ev[0].Status != StatusMissed || ev[0].Ends() || !ev[0].ExpectedAt.Equal(ts("2026-11-20T12:00:00Z")) {
		t.Fatalf("alert events: %+v", ev)
	}
	// A check-in that arrives well before the next slot is the late one: it
	// completes the missed slot, recovers the monitor, and raises no second failure.
	if err := f.checkin(t, "2026-11-20T12:10:00Z", id2, StatusOK, nil); err != nil {
		t.Fatal(err)
	}
	f.checkTimes(t, "2026-11-20T12:10:00Z", "2026-11-20T14:10:00Z")
	ev = f.events(t)
	if len(ev) != 2 || !ev[1].Ends() || ev[0].Ends() {
		t.Fatalf("expected one failure then one recovery: %+v", ev)
	}
	rows, _ := f.store.ListCheckins(context.Background(), 7, ms[0].ID, 10)
	if len(rows) != 2 || rows[0].Status != StatusOK && rows[1].Status != StatusOK {
		t.Fatalf("check-ins after late ok: %+v", rows)
	}
	for _, r := range rows {
		if r.Status == StatusMissed {
			t.Fatalf("the missed slot should be completed: %+v", rows)
		}
	}
	ms, _ = f.store.ListMonitors(context.Background(), 7)
	if ms[0].Status != StatusOK || !ms[0].NextExpectedAt.Equal(ts("2026-11-20T14:10:00Z")) {
		t.Fatalf("monitor after late ok: %+v", ms[0])
	}
}

// in_progress at 10:00Z with max runtime 30: timeout at 10:31Z (once); the
// later ok with the same id completes it and does not alert again.
func TestTimeoutThenLateOK(t *testing.T) {
	f := newFixture(t)
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusInProgress, intervalCfg("1 day", 5, 30)); err != nil {
		t.Fatal(err)
	}
	if _, to := f.sweep(t, "2026-11-20T10:29:00Z"); to != 0 {
		t.Fatal("timeout before the max runtime")
	}
	if _, to := f.sweep(t, "2026-11-20T10:31:00Z"); to != 1 {
		t.Fatal("expected one timeout at 10:31")
	}
	if _, to := f.sweep(t, "2026-11-20T10:32:00Z"); to != 0 {
		t.Fatal("timeout repeated")
	}
	f.checkTimes(t, "2026-11-20T10:00:00Z", "2026-11-21T10:00:00Z")
	ev := f.events(t)
	if len(ev) != 1 || ev[0].Status != StatusTimeout || ev[0].Ends() {
		t.Fatalf("events after timeout: %+v", ev)
	}
	if err := f.checkin(t, "2026-11-20T10:40:00Z", id1, StatusOK, nil); err != nil {
		t.Fatal(err)
	}
	ev = f.events(t)
	failures := 0
	for _, e := range ev {
		if !e.Ends() {
			failures++
		}
	}
	if failures != 1 {
		t.Fatalf("a late ok must not add a failure alert: %+v", ev)
	}
	if len(ev) != 2 || !ev[1].Ends() {
		t.Fatalf("the late ok should count as the recovery: %+v", ev)
	}
}

func TestFailureThresholdTwo(t *testing.T) {
	f := newFixture(t)
	cfg := intervalCfg("1 hour", 5, 30)
	cfg.FailureThreshold = 2
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusError, cfg); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t); len(got) != 0 {
		t.Fatalf("one error under threshold 2 must not alert: %+v", got)
	}
	ms, _ := f.store.ListMonitors(context.Background(), 7)
	if ms[0].Status != StatusOK {
		t.Fatalf("status = %s, want ok", ms[0].Status)
	}
	if err := f.checkin(t, "2026-11-20T11:00:00Z", id2, StatusError, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t); len(got) != 1 || got[0].Status != StatusError {
		t.Fatalf("second error should alert once: %+v", got)
	}
	if err := f.checkin(t, "2026-11-20T12:00:00Z", id3, StatusError, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t); len(got) != 1 {
		t.Fatalf("a third error must not alert again: %+v", got)
	}
}

func TestInProgressThenErrorCompletesRow(t *testing.T) {
	f := newFixture(t)
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusInProgress, intervalCfg("1 hour", 5, 30)); err != nil {
		t.Fatal(err)
	}
	dur := int64(1500)
	if err := f.store.Record(context.Background(), CheckIn{SiteID: 7, Slug: "nightly", Environment: "production", ID: id1, Status: StatusError, DurationMS: &dur, At: ts("2026-11-20T10:00:02Z")}); err != nil {
		t.Fatal(err)
	}
	ms, _ := f.store.ListMonitors(context.Background(), 7)
	rows, _ := f.store.ListCheckins(context.Background(), 7, ms[0].ID, 10)
	if len(rows) != 1 || rows[0].Status != StatusError || rows[0].DurationMS == nil || *rows[0].DurationMS != 1500 {
		t.Fatalf("rows: %+v", rows)
	}
	if got := f.events(t); len(got) != 1 {
		t.Fatalf("events: %+v", got)
	}
	// Replaying the final check-in changes nothing.
	if err := f.store.Record(context.Background(), CheckIn{SiteID: 7, Slug: "nightly", Environment: "production", ID: id1, Status: StatusError, At: ts("2026-11-20T10:00:03Z")}); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t); len(got) != 1 {
		t.Fatalf("replay changed events: %+v", got)
	}
}

func TestCrontabSlotAndDisable(t *testing.T) {
	f := newFixture(t)
	cfg := &Config{ScheduleType: ScheduleCrontab, Schedule: "*/15 * * * *", MarginMinutes: 2}
	if err := f.checkin(t, "2026-11-20T10:07:00Z", id1, StatusOK, cfg); err != nil {
		t.Fatal(err)
	}
	ms, _ := f.store.ListMonitors(context.Background(), 7)
	if !ms[0].NextExpectedAt.Equal(ts("2026-11-20T10:15:00Z")) {
		t.Fatalf("next = %v", ms[0].NextExpectedAt)
	}
	yes := true
	if _, err := f.store.Update(context.Background(), 7, ms[0].ID, Patch{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if m, _ := f.sweep(t, "2026-11-20T11:00:00Z"); m != 0 {
		t.Fatal("disabled monitors are never missed")
	}
	no := false
	if m, err := f.store.Update(context.Background(), 7, ms[0].ID, Patch{Disabled: &no}); err != nil || m.Status != StatusOK {
		t.Fatalf("re-enable: %+v %v", m, err)
	}
	if err := f.store.Delete(context.Background(), 7, ms[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Delete(context.Background(), 7, ms[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
}

func TestMonitorLimit(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `insert into app_monitors(site_id, slug, schedule_type, schedule)
  select 7, 'm' || g, 'interval', '1 hour' from generate_series(1, $1) g`, MaxMonitorsPerSite); err != nil {
		t.Fatal(err)
	}
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, intervalCfg("1 hour", 1, 30)); !errors.Is(err, ErrMonitorLimit) {
		t.Fatalf("err = %v, want ErrMonitorLimit", err)
	}
	// Another check-in created the last monitor after this one looked for it.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := f.store.create(ctx, tx, CheckIn{SiteID: 7, Slug: "m200", Environment: "production", Config: intervalCfg("1 hour", 1, 30), At: ts("2026-11-20T10:00:00Z")}); !errors.Is(err, errCreatedMeanwhile) {
		t.Fatalf("err = %v, want errCreatedMeanwhile", err)
	}
}

func TestMonitorLimitForParallelCheckIns(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const parallel = 8
	for round := range 5 {
		if _, err := f.pool.Exec(ctx, `delete from app_monitors where site_id = 7`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `insert into app_monitors(site_id, slug, schedule_type, schedule)
  select 7, 'm' || g, 'interval', '1 hour' from generate_series(1, $1) g`, MaxMonitorsPerSite-1); err != nil {
			t.Fatal(err)
		}
		errs := make([]error, parallel)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() {
				<-start
				errs[i] = f.store.Record(ctx, CheckIn{SiteID: 7, Slug: fmt.Sprintf("new-%d", i), Environment: "production",
					ID: fmt.Sprintf("%08d-0000-4000-8000-%012d", round, i), Status: StatusOK, At: f.now, Config: intervalCfg("1 hour", 1, 30)})
			})
		}
		close(start)
		wg.Wait()
		stored := 0
		for _, err := range errs {
			switch {
			case err == nil:
				stored++
			case !errors.Is(err, ErrMonitorLimit):
				t.Fatalf("round %d: err = %v, want ErrMonitorLimit", round, err)
			}
		}
		var count int
		if err := f.pool.QueryRow(ctx, `select count(*) from app_monitors where site_id = 7`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if stored != 1 || count != MaxMonitorsPerSite {
			t.Fatalf("round %d: %d check-ins stored and %d monitors, want 1 and %d", round, stored, count, MaxMonitorsPerSite)
		}
	}
}

// Only a check-in that creates a monitor waits for another one that does.
func TestCheckInsThatCreateNothingDoNotWait(t *testing.T) {
	f := newFixture(t)
	if err := f.checkin(t, "2026-11-20T09:00:00Z", id1, StatusOK, intervalCfg("1 hour", 1, 30)); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock(hashtextextended($1, 0))`, createLock(7)); err != nil {
		t.Fatal(err)
	}
	record := func(slug, id string, wait time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		return f.store.Record(ctx, CheckIn{SiteID: 7, Slug: slug, Environment: "production", ID: id, Status: StatusOK, At: f.now, Config: intervalCfg("1 hour", 1, 30)})
	}
	if err := record("nightly", id2, 20*time.Second); err != nil {
		t.Fatalf("a known monitor: %v", err)
	}
	if err := record("new", id3, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a new monitor: err = %v, want a wait for the lock", err)
	}
	if _, err := f.pool.Exec(context.Background(), `insert into app_monitors(site_id, slug, schedule_type, schedule)
  select 7, 'm' || g, 'interval', '1 hour' from generate_series(2, $1) g`, MaxMonitorsPerSite); err != nil {
		t.Fatal(err)
	}
	if err := record("new", id3, 20*time.Second); !errors.Is(err, ErrMonitorLimit) {
		t.Fatalf("a new monitor at the limit: err = %v, want ErrMonitorLimit", err)
	}
}

// Another server hangs while it holds the locks: the check-ins that need them fail after a
// moment, and the ones behind them are recorded.
func TestAHangingServerDoesNotStopCheckIns(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.store.lockWait = 100 * time.Millisecond
	cfg := intervalCfg("1 hour", 1, 30)
	checkIn := func(slug, id string) CheckIn {
		return CheckIn{SiteID: 7, Slug: slug, Environment: "production", ID: id, Status: StatusOK, At: f.now, Config: cfg}
	}
	for slug, id := range map[string]string{"held": "00000000-0000-4000-8000-000000000001", "free": "00000000-0000-4000-8000-000000000002"} {
		if err := f.store.Record(ctx, checkIn(slug, id)); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select 1 from app_monitors where slug = 'held' for update`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, createLock(7)); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"held", "new"} {
		if err := f.store.Record(ctx, checkIn(slug, id1)); !db.IsLockError(err) {
			t.Errorf("%s: err = %v, want the end of the wait for the lock", slug, err)
		}
	}
	w := NewWriter(f.store, 8, nil, nil)
	for _, ci := range []CheckIn{checkIn("held", id1), checkIn("new", id2), checkIn("free", id3)} {
		if !w.Enqueue(ci) {
			t.Fatal("the queue is full")
		}
	}
	time.AfterFunc(2*time.Second, w.stopWork) // the lock is not released before the end
	w.Close()
	var ids []string
	if err := f.pool.QueryRow(ctx, `select array_agg(checkin_id::text) from app_checkins where checkin_id = any($1::uuid[])`, []string{id1, id2, id3}).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != id3 {
		t.Errorf("recorded = %v, want only the one of the free monitor", ids)
	}
}

// The limit is for the transaction of a check-in, not for the connection.
func TestLockLimitStaysInItsTransaction(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	config := f.pool.Config()
	config.MaxConns, config.MinConns = 1, 0
	one, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	backend := func() (pid int, limit string) {
		if err := one.QueryRow(ctx, `select pg_backend_pid(), current_setting('lock_timeout')`).Scan(&pid, &limit); err != nil {
			t.Fatal(err)
		}
		return pid, limit
	}
	pid, limit := backend()
	store := NewStore(one, func() time.Time { return f.now })
	ci := CheckIn{SiteID: 7, Slug: "nightly", Environment: "production", ID: id1, Status: StatusOK, At: f.now, Config: intervalCfg("1 hour", 1, 30)}
	if err := store.Record(ctx, ci); err != nil {
		t.Fatal(err)
	}
	if p, l := backend(); p != pid || l != limit {
		t.Errorf("after a check-in: connection %d with lock_timeout %s, before: %d with %s", p, l, pid, limit)
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select 1 from app_monitors for update`); err != nil {
		t.Fatal(err)
	}
	store.lockWait = 100 * time.Millisecond // not before: the first check-in also creates the partition
	ci.ID = id2
	if err := store.Record(ctx, ci); !db.IsLockError(err) {
		t.Fatalf("err = %v, want the end of the wait for the lock", err)
	}
	if p, l := backend(); p != pid || l != limit {
		t.Errorf("after a wait: connection %d with lock_timeout %s, before: %d with %s", p, l, pid, limit)
	}
}

// Another session holds the lock for creating partitions.
func TestCheckInsDoNotWaitForThePartitionLock(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.store.lockWait = 200 * time.Millisecond
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('supermetry:partitions:' || current_schema()))`); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ci := CheckIn{SiteID: 7, Slug: "nightly", Environment: "production", ID: id1, Status: StatusOK, At: f.now.AddDate(3, 0, 0), Config: intervalCfg("1 hour", 1, 30)}
	if err := f.store.Record(limited, ci); !errors.Is(err, context.DeadlineExceeded) || limited.Err() != nil {
		t.Errorf("a month without a partition: err = %v, want the end of the wait", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Record(ctx, ci); err != nil {
		t.Fatalf("after the lock: %v", err)
	}

	// With the partition there, nothing waits, also in a new process.
	if tx, err = f.pool.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('supermetry:partitions:' || current_schema()))`); err != nil {
		t.Fatal(err)
	}
	f.store.forgetPartitions()
	ci.ID = id2
	if err := f.store.Record(limited, ci); err != nil {
		t.Errorf("a month with a partition: %v", err)
	}
}

// The sweep leaves a locked monitor for the next time and goes on with the others.
func TestSweepSkipsLockedMonitors(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for slug, id := range map[string]string{"held": id1, "free": id2} {
		if err := f.store.Record(ctx, CheckIn{SiteID: 7, Slug: slug, Environment: "production", ID: id, Status: StatusInProgress, At: ts("2026-11-20T10:00:00Z"),
			Config: &Config{ScheduleType: ScheduleCrontab, Schedule: "0 * * * *", TZ: "UTC", MarginMinutes: 5, MaxRuntimeMinutes: 5}}); err != nil {
			t.Fatal(err)
		}
	}
	// As a release up to v0.1.37 left them.
	if _, err := f.pool.Exec(ctx, `update app_monitors set next_expected_at = next_expected_at + interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select 1 from app_monitors where slug = 'held' for update`); err != nil {
		t.Fatal(err)
	}
	sweep := func(step string, want int) {
		t.Helper()
		if _, timeouts, err := f.store.Sweep(ctx, ts("2026-11-20T10:06:00Z")); err != nil || timeouts != want {
			t.Fatalf("%s: %d timeouts, %v, want %d", step, timeouts, err, want)
		}
	}
	slot := func(slug string) time.Time {
		t.Helper()
		var at time.Time
		if err := f.pool.QueryRow(ctx, `select next_expected_at from app_monitors where slug = $1`, slug).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.UTC()
	}
	sweep("one is locked", 1)
	if got := slot("free"); !got.Equal(ts("2026-11-20T11:00:00Z")) {
		t.Errorf("slot of the free monitor = %v, want 11:00", got)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	sweep("none is locked", 1)
	if got := slot("held"); !got.Equal(ts("2026-11-20T11:00:00Z")) {
		t.Errorf("slot of the monitor that was locked = %v, want 11:00", got)
	}
}

func TestEnablingAMonitorWithAnUnknownZoneSaysWhy(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := f.checkin(t, "2026-11-20T10:00:00Z", id1, StatusOK, intervalCfg("1 hour", 1, 5)); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := f.pool.QueryRow(ctx, `update app_monitors set tz = 'Mars/Base', status = 'disabled' returning id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	on := false
	if _, err := f.store.Update(ctx, 7, id, Patch{Disabled: &on}); !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), `unknown time zone "Mars/Base"`) {
		t.Fatalf("enable: %v", err)
	}
	if err := f.checkin(t, "2026-11-20T11:00:00Z", id2, StatusOK, &Config{TZ: "UTC"}); err != nil {
		t.Fatal(err)
	}
	if m, err := f.store.Update(ctx, 7, id, Patch{Disabled: &on}); err != nil || m.Status != StatusOK {
		t.Fatalf("enable after a check-in with a usable zone: %+v, %v", m, err)
	}
}

func TestFirstCheckInsAtTheSameTimeAreAllStored(t *testing.T) {
	f := newFixture(t)
	const monitors, runs = 10, 6
	cfg := &Config{ScheduleType: ScheduleInterval, Schedule: "1 hour"}
	var wg sync.WaitGroup
	for i := range monitors {
		for range runs {
			wg.Go(func() {
				if err := f.store.Record(context.Background(), CheckIn{SiteID: 7, Slug: fmt.Sprintf("job-%d", i), Environment: "production", ID: NewUUID(), Status: StatusOK, At: ts("2026-11-20T10:00:00Z"), Config: cfg}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	var stored, created int
	if err := f.pool.QueryRow(context.Background(), `select (select count(*) from app_checkins), (select count(*) from app_monitors)`).Scan(&stored, &created); err != nil {
		t.Fatal(err)
	}
	if stored != monitors*runs || created != monitors {
		t.Errorf("%d check-ins of %d monitors, want %d of %d", stored, created, monitors*runs, monitors)
	}
}
