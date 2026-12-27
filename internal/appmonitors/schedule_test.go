package appmonitors

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func crontabCfg(expr, tz string, margin int) *Config {
	return &Config{ScheduleType: ScheduleCrontab, Schedule: expr, TZ: tz, MarginMinutes: margin, MaxRuntimeMinutes: 30}
}

func (f *fixture) wantNext(t *testing.T, want string) {
	t.Helper()
	ms, err := f.store.ListMonitors(context.Background(), 7)
	if err != nil || len(ms) != 1 || ms[0].NextExpectedAt == nil {
		t.Fatalf("monitors: %+v %v", ms, err)
	}
	if !ms[0].NextExpectedAt.Equal(ts(want)) {
		t.Fatalf("next expected = %s, want %s", ms[0].NextExpectedAt.UTC().Format(time.RFC3339), want)
	}
}

func (f *fixture) mustCheckin(t *testing.T, at, id, status string, cfg *Config) {
	t.Helper()
	if err := f.checkin(t, at, id, status, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestAfterCheckIn(t *testing.T) {
	const berlin = "Europe/Berlin"
	for _, c := range []struct {
		name, typ, value, tz string
		margin               int
		at, want             string
	}{
		{"on time", ScheduleCrontab, "0 3 * * *", berlin, 5, "2026-12-22T02:00:04Z", "2026-12-23T02:00:00Z"},
		{"manual run during the day", ScheduleCrontab, "0 3 * * *", berlin, 5, "2026-12-22T12:00:00Z", "2026-12-23T02:00:00Z"},
		{"clock ahead within the margin", ScheduleCrontab, "0 3 * * *", berlin, 5, "2026-12-22T01:56:00Z", "2026-12-23T02:00:00Z"},
		{"before the margin", ScheduleCrontab, "0 3 * * *", berlin, 5, "2026-12-22T01:54:00Z", "2026-12-22T02:00:00Z"},
		{"late past the margin", ScheduleCrontab, "0 3 * * *", berlin, 5, "2026-12-22T02:40:00Z", "2026-12-23T02:00:00Z"},
		{"long margin, frequent job", ScheduleCrontab, "*/10 * * * *", "UTC", 60, "2026-12-22T02:07:00Z", "2026-12-22T02:10:00Z"},
		{"frequent job, clock ahead by most of the margin", ScheduleCrontab, "*/5 * * * *", "UTC", 1, "2026-12-22T02:04:05Z", "2026-12-22T02:10:00Z"},
		{"last run of a group, long margin", ScheduleCrontab, "0 9,10 * * *", "UTC", 60, "2026-12-22T09:00:01Z", "2026-12-22T10:00:00Z"},
		{"last run of a group, clock ahead", ScheduleCrontab, "0 9,10 * * *", "UTC", 60, "2026-12-22T09:58:00Z", "2026-12-23T09:00:00Z"},
		{"first run of a group", ScheduleCrontab, "0 9,10 * * *", "UTC", 60, "2026-12-22T08:30:00Z", "2026-12-22T09:00:00Z"},
		{"every minute", ScheduleCrontab, "* * * * *", "UTC", 1, "2026-12-22T02:00:30Z", "2026-12-22T02:01:00Z"},
		{"every minute, clock ahead", ScheduleCrontab, "* * * * *", "UTC", 1, "2026-12-22T02:00:55Z", "2026-12-22T02:02:00Z"},
		// Berlin goes to summer time on 2026-03-29 and back on 2026-10-25.
		{"into summer time", ScheduleCrontab, "0 4 * * *", berlin, 5, "2026-03-28T03:00:02Z", "2026-03-29T02:00:00Z"},
		{"skipped hour", ScheduleCrontab, "30 2 * * *", berlin, 5, "2026-03-28T01:30:02Z", "2026-03-30T00:30:00Z"},
		{"out of summer time", ScheduleCrontab, "0 4 * * *", berlin, 5, "2026-10-24T02:00:02Z", "2026-10-25T03:00:00Z"},
		{"hourly in the repeated hour", ScheduleCrontab, "30 * * * *", berlin, 5, "2026-10-25T00:30:02Z", "2026-10-25T01:30:00Z"},
		{"interval", ScheduleInterval, "2 hour", berlin, 5, "2026-12-22T02:00:04Z", "2026-12-22T04:00:04Z"},
	} {
		s, err := ParseSchedule(c.typ, c.value, c.tz)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.AfterCheckIn(ts(c.at), time.Duration(c.margin)*time.Minute); !got.Equal(ts(c.want)) {
			t.Errorf("%s: %s, want %s", c.name, got.UTC().Format(time.RFC3339), c.want)
		}
	}
}

// Retries, a second host and a manual run on 22 December leave the next run on
// the 23rd, and the miss on the 23rd is reported.
func TestExtraCheckinsKeepTheNextRun(t *testing.T) {
	f := newFixture(t)
	cfg := crontabCfg("0 3 * * *", "Europe/Berlin", 5)
	f.mustCheckin(t, "2026-12-22T02:00:01Z", id1, StatusInProgress, cfg)
	f.wantNext(t, "2026-12-23T02:00:00Z")
	f.mustCheckin(t, "2026-12-22T02:01:00Z", id1, StatusOK, cfg) // the same run finishes
	f.mustCheckin(t, "2026-12-22T02:00:03Z", id2, StatusError, cfg)
	f.mustCheckin(t, "2026-12-22T12:00:00Z", id3, StatusOK, nil)
	f.wantNext(t, "2026-12-23T02:00:00Z")
	if m, _ := f.sweep(t, "2026-12-23T02:06:00Z"); m != 1 {
		t.Fatalf("missed = %d, want 1", m)
	}
	f.wantNext(t, "2026-12-24T02:00:00Z")
	// The late run closes the missed slot; its retry does not use up the next one.
	f.mustCheckin(t, "2026-12-23T02:20:00Z", "44444444-4444-4444-8444-444444444444", StatusError, nil)
	f.mustCheckin(t, "2026-12-23T02:25:00Z", "55555555-5555-4555-8555-555555555555", StatusOK, nil)
	f.wantNext(t, "2026-12-24T02:00:00Z")
}

// An every-minute job that checks in five times in one minute and then stops is
// reported as soon as one that checked in once.
func TestFrequentJobIsMissedAfterABurst(t *testing.T) {
	f := newFixture(t)
	for i := range 5 {
		f.mustCheckin(t, fmt.Sprintf("2026-12-22T10:00:%02dZ", 10+i), fmt.Sprintf("%08d-1111-4111-8111-111111111111", i), StatusOK, crontabCfg("* * * * *", "UTC", 1))
	}
	f.wantNext(t, "2026-12-22T10:01:00Z")
	if m, _ := f.sweep(t, "2026-12-22T10:02:01Z"); m != 1 {
		t.Fatalf("missed = %d, want 1", m)
	}
}

// An interval is measured from the latest check-in and never adds up.
func TestIntervalRunsFromTheLatestCheckin(t *testing.T) {
	f := newFixture(t)
	cfg := intervalCfg("1 hour", 5, 30)
	f.mustCheckin(t, "2026-12-22T10:00:00Z", id1, StatusOK, cfg)
	f.mustCheckin(t, "2026-12-22T10:00:05Z", id2, StatusOK, cfg)
	f.mustCheckin(t, "2026-12-22T10:20:00Z", id3, StatusOK, cfg)
	f.wantNext(t, "2026-12-22T11:20:00Z")
	if m, _ := f.sweep(t, "2026-12-22T11:26:00Z"); m != 1 {
		t.Fatalf("missed = %d, want 1", m)
	}
}

func TestChangedScheduleStartsFromTheCheckin(t *testing.T) {
	f := newFixture(t)
	f.mustCheckin(t, "2026-12-22T10:00:00Z", id1, StatusOK, crontabCfg("0 3 * * *", "UTC", 5))
	f.wantNext(t, "2026-12-23T03:00:00Z")
	f.mustCheckin(t, "2026-12-22T10:10:00Z", id2, StatusOK, crontabCfg("0 * * * *", "UTC", 5))
	f.wantNext(t, "2026-12-22T11:00:00Z")
	f.mustCheckin(t, "2026-12-22T10:20:00Z", id3, StatusOK, crontabCfg("0 12 * * *", "Europe/Berlin", 5))
	f.wantNext(t, "2026-12-22T11:00:00Z")
}

// A slot stored too far ahead by an earlier release is corrected by the first
// sweep, so a job that stopped in the meantime is reported.
func TestFirstSweepCorrectsSlotsTooFarAhead(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.mustCheckin(t, "2026-12-22T02:00:01Z", id1, StatusOK, crontabCfg("0 3 * * *", "Europe/Berlin", 5))
	if _, err := f.pool.Exec(ctx, `update app_monitors set next_expected_at='2026-12-25T02:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if m, _ := f.sweep(t, "2026-12-22T12:00:00Z"); m != 0 {
		t.Fatalf("missed = %d before the slot", m)
	}
	f.wantNext(t, "2026-12-23T02:00:00Z")
	if m, _ := f.sweep(t, "2026-12-23T02:06:00Z"); m != 1 {
		t.Fatalf("missed = %d, want 1", m)
	}
}

// The correction only moves a slot back, runs once, and gives way to a check-in
// that arrives while it runs.
func TestSlotCorrectionIsCareful(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	store := func(at string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `update app_monitors set next_expected_at=$1`, ts(at)); err != nil {
			t.Fatal(err)
		}
	}
	f.mustCheckin(t, "2026-12-22T03:00:01Z", id1, StatusOK, crontabCfg("0 3 * * *", "UTC", 5))
	store("2026-12-22T20:00:00Z") // earlier than the schedule says
	f.sweep(t, "2026-12-22T12:00:00Z")
	f.wantNext(t, "2026-12-22T20:00:00Z")
	store("2026-12-25T03:00:00Z")
	f.sweep(t, "2026-12-22T12:01:00Z") // not the first sweep
	f.wantNext(t, "2026-12-25T03:00:00Z")

	ms, _ := f.store.ListMonitors(ctx, 7)
	f.mustCheckin(t, "2026-12-23T03:00:01Z", id2, StatusOK, nil)
	f.wantNext(t, "2026-12-24T03:00:00Z")
	if done, err := f.store.pullBackSlot(ctx, ms[0].ID, ts("2026-12-22T03:00:01Z"), ts("2026-12-23T03:00:00Z")); err != nil || !done {
		t.Fatalf("done = %v, %v", done, err)
	}
	f.wantNext(t, "2026-12-24T03:00:00Z")
}

// Re-enabling starts from that moment: the runs while the monitor was off are
// not reported by the first sweep.
func TestFirstSweepKeepsReenabledMonitor(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.mustCheckin(t, "2026-12-10T02:00:01Z", id1, StatusOK, crontabCfg("0 3 * * *", "Europe/Berlin", 5))
	ms, _ := f.store.ListMonitors(ctx, 7)
	f.now = ts("2026-12-22T12:00:00Z")
	for _, off := range []bool{true, false} {
		if _, err := f.store.Update(ctx, 7, ms[0].ID, Patch{Disabled: &off}); err != nil {
			t.Fatal(err)
		}
	}
	if m, _ := f.sweep(t, "2026-12-22T12:01:00Z"); m != 0 {
		t.Fatalf("missed = %d, want 0", m)
	}
	f.wantNext(t, "2026-12-23T02:00:00Z")
}

func TestAVeryLongIntervalStaysWithinTheYearsOfJSON(t *testing.T) {
	last := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for value, want := range map[string]int{"10000 year": 2126, "3 year": 2029} {
		s, err := ParseSchedule(ScheduleInterval, value, "UTC")
		if err != nil {
			t.Fatal(err)
		}
		if got := s.AfterCheckIn(last, time.Minute); got.Year() != want {
			t.Errorf("%s: %s", value, got)
		}
	}
}

// Older versions stored dates that JSON cannot hold. The next check-in must not
// copy them into the history either.
func TestStoredDatesBeyondJSONAreLimited(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.mustCheckin(t, "2026-12-10T02:00:01Z", id1, StatusOK, crontabCfg("0 3 * * *", "UTC", 5))
	for _, sql := range []string{`update app_monitors set next_expected_at='12026-01-01'`, `update app_checkins set expected_at='12026-01-01'`} {
		if _, err := f.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []Monitor {
		t.Helper()
		ms, err := f.store.ListMonitors(ctx, 7)
		if err != nil || len(ms) != 1 {
			t.Fatalf("%d monitors, %v", len(ms), err)
		}
		if _, err := json.Marshal(ms); err != nil {
			t.Error(err)
		}
		return ms
	}
	ms := list()
	f.mustCheckin(t, "2026-12-11T03:00:01Z", id2, StatusOK, nil)
	list()
	history, err := f.store.ListCheckins(ctx, 7, ms[0].ID, 10)
	if err != nil || len(history) != 2 {
		t.Fatalf("%d check-ins, %v", len(history), err)
	}
	if _, err := json.Marshal(history); err != nil {
		t.Error(err)
	}
}

func TestSweepCorrectsStoredSteppedDay(t *testing.T) {
	f := newFixture(t)
	f.now = ts("2027-01-01T09:00:00Z")
	f.mustCheckin(t, "2027-01-01T09:00:00Z", id1, StatusOK, crontabCfg("0 9 */2 * *", "UTC", 1))
	f.wantNext(t, "2027-01-03T09:00:00Z")
	if _, err := f.pool.Exec(t.Context(), "update app_monitors set next_expected_at=$1 where site_id=7", ts("2027-01-02T09:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if missed, _ := f.sweep(t, "2027-01-02T09:02:00Z"); missed != 0 || len(f.events(t)) != 0 {
		t.Fatal("reported a miss for an old, unscheduled slot")
	}
	f.wantNext(t, "2027-01-03T09:00:00Z")
	if missed, _ := f.sweep(t, "2027-01-03T09:02:00Z"); missed != 1 {
		t.Fatalf("missed = %d, want 1", missed)
	}
}
