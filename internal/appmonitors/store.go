package appmonitors

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
)

// Errors reported by Record.
var (
	// ErrUnknownMonitor: the slug is unknown and the check-in carried no schedule.
	ErrUnknownMonitor = errors.New("unknown monitor")
	// ErrInvalidConfig: the monitor_config cannot be used.
	ErrInvalidConfig = errors.New("invalid monitor config")
	// ErrSettingsRefused: the check-in is stored, but the monitor does not have
	// everything that its monitor_config says.
	ErrSettingsRefused = errors.New("not all settings were taken")
	// ErrMonitorLimit: the site already has MaxMonitorsPerSite monitors.
	ErrMonitorLimit = errors.New("monitor limit reached")
	// ErrNotFound: no such monitor on the site.
	ErrNotFound = errors.New("monitor not found")
)

// Monitor is one cron monitor row.
type Monitor struct {
	ID                int64      `json:"id"`
	SiteID            int32      `json:"-"`
	Slug              string     `json:"slug"`
	Environment       string     `json:"environment"`
	ScheduleType      string     `json:"schedule_type"`
	Schedule          string     `json:"schedule"`
	TZ                string     `json:"timezone"`
	MarginMinutes     int        `json:"checkin_margin_minutes"`
	MaxRuntimeMinutes int        `json:"max_runtime_minutes"`
	FailureThreshold  int        `json:"failure_threshold"`
	RecoveryThreshold int        `json:"recovery_threshold"`
	Status            string     `json:"status"`
	Failures          int        `json:"-"`
	OKs               int        `json:"-"`
	NextExpectedAt    *time.Time `json:"next_expected_at"`
	LastCheckinAt     *time.Time `json:"last_checkin_at"`
	// RefusedSettings is what the last settings had wrong: refusedZone or refusedSchedule.
	// See also withStoredZone.
	RefusedSettings *string   `json:"refused_settings"`
	activeAt        time.Time // includes scheduler activity even when the job sent nothing
}

// The time zone comes first if both are wrong: a schedule needs one.
var refusedZone, refusedSchedule = "timezone", "schedule"

const monitorColumns = `id, site_id, slug, environment, schedule_type, schedule, tz, checkin_margin_minutes, max_runtime_minutes,
  failure_threshold, recovery_threshold, status, consecutive_failures, consecutive_ok, next_expected_at, last_checkin_at, refused_settings, greatest(last_checkin_at, updated_at)`

func scanMonitor(row pgx.Row) (Monitor, error) {
	var m Monitor
	err := row.Scan(&m.ID, &m.SiteID, &m.Slug, &m.Environment, &m.ScheduleType, &m.Schedule, &m.TZ, &m.MarginMinutes, &m.MaxRuntimeMinutes,
		&m.FailureThreshold, &m.RecoveryThreshold, &m.Status, &m.Failures, &m.OKs, &m.NextExpectedAt, &m.LastCheckinAt, &m.RefusedSettings, &m.activeAt)
	m.NextExpectedAt = jsonTime(m.NextExpectedAt)
	return m, err
}

var lastJSONTime = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// jsonTime limits a stored date to the years that JSON can hold. Older versions
// stored later ones for very long intervals.
func jsonTime(t *time.Time) *time.Time {
	if t != nil && t.After(lastJSONTime) {
		return &lastJSONTime
	}
	return t
}

func (m Monitor) schedule() (Schedule, error) { return ParseSchedule(m.ScheduleType, m.Schedule, m.TZ) }
func (m Monitor) state() State                { return State{Status: m.Status, Failures: m.Failures, OKs: m.OKs} }
func (m Monitor) limits() Limits {
	return Limits{FailureThreshold: m.FailureThreshold, RecoveryThreshold: m.RecoveryThreshold}
}
func (m Monitor) margin() time.Duration { return time.Duration(m.MarginMinutes) * time.Minute }

// checkinLockWait is how long a check-in or the sweep waits for a lock. A server works on
// all monitors one after the other, so without a limit another server that hangs while it
// holds the lock of one monitor would stop them all.
const checkinLockWait = 3 * time.Second

// Store reads and writes monitors and check-ins.
type Store struct {
	pool     *pgxpool.Pool
	now      func() time.Time
	lockWait time.Duration

	mu         sync.Mutex
	partitions map[time.Time]struct{}
	slotsFixed bool // pullBackSlots ran in this process
}

// NewStore builds a store; now defaults to time.Now.
func NewStore(pool *pgxpool.Pool, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{pool: pool, now: now, lockWait: checkinLockWait, partitions: map[time.Time]struct{}{}}
}

// begin starts a transaction that waits no longer than lockWait for each lock.
func (s *Store) begin(ctx context.Context) (pgx.Tx, error) {
	// The statements go to the database at once. The transaction locks a monitor, so it must
	// not outlive its client.
	return s.pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: fmt.Sprintf("begin; set local lock_timeout = %d; select %s", s.lockWait.Milliseconds(), db.SilenceSettings)})
}

func (s *Store) ensurePartition(ctx context.Context, at time.Time) error {
	t := at.UTC()
	month := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	s.mu.Lock()
	_, done := s.partitions[month]
	s.mu.Unlock()
	if done {
		return nil
	}
	// Most often the regular job has created it, and then there is nothing to wait for.
	if err := s.pool.QueryRow(ctx, `select exists (select 1 from pg_inherits
  where inhparent = to_regclass('app_checkins') and inhrelid = to_regclass($1) and not inhdetachpending)`,
		"app_checkins_"+month.Format("200601")).Scan(&done); err != nil {
		return fmt.Errorf("look for the partition of check-ins: %w", err)
	}
	if !done {
		limited, cancel := context.WithTimeout(ctx, s.lockWait)
		defer cancel()
		if err := db.EnsureAppEventPartitions(limited, s.pool, month, month.AddDate(0, 1, 0)); err != nil {
			return fmt.Errorf("create the partition of check-ins: %w", err)
		}
	}
	s.mu.Lock()
	s.partitions[month] = struct{}{}
	s.mu.Unlock()
	return nil
}

func (s *Store) forgetPartitions() {
	s.mu.Lock()
	clear(s.partitions) // retention may have dropped one
	s.mu.Unlock()
}

func clampMinutes(v, def int) int {
	if v <= 0 {
		return def
	}
	return min(v, 1440)
}

// loadOrCreate locks the monitor of a check-in, creating it from the config
// when it does not exist, and applies a changed config to an existing one. An
// existing monitor keeps what the config sets wrongly, and refused says why: the
// job ran, so its check-in must not be lost.
func (s *Store) loadOrCreate(ctx context.Context, tx pgx.Tx, ci CheckIn) (m Monitor, refused, err error) {
	m, err = scanMonitor(tx.QueryRow(ctx, `select `+monitorColumns+` from app_monitors where site_id=$1 and slug=$2 and environment=$3 for update`,
		ci.SiteID, ci.Slug, ci.Environment))
	if errors.Is(err, pgx.ErrNoRows) {
		m, err = s.create(ctx, tx, ci)
		if errors.Is(err, errCreatedMeanwhile) {
			return s.loadOrCreate(ctx, tx, ci)
		}
		return m, nil, err
	}
	if err != nil {
		return Monitor{}, nil, err
	}
	if ci.Config == nil {
		return m, nil, nil
	}
	c := *ci.Config
	refuse := func(why error) {
		refused = fmt.Errorf("%w: %v", ErrSettingsRefused, why)
		m.RefusedSettings = &refusedSchedule
		if c.RefusedZone != "" || c.TZ != "" && c.TZ != m.TZ && !usableZone(c.TZ) {
			m.RefusedSettings = &refusedZone
		}
	}
	if why := cmp.Or(c.RefusedZone, c.Refused); why != "" {
		refuse(errors.New(why))
		return m, refused, nil
	}
	typ, value, tz := m.ScheduleType, m.Schedule, m.TZ
	if c.ScheduleType != "" && c.Schedule != "" {
		typ, value = c.ScheduleType, c.Schedule
	}
	if c.TZ != "" && c.TZ != tz { // a monitor that has the zone of the server already keeps it
		if err := checkZone(c.TZ); err != nil {
			refuse(err)
		} else {
			tz = c.TZ
		}
	}
	sched, err := ParseSchedule(typ, value, tz)
	if err != nil {
		if tz == m.TZ && !knownZone(tz) { // not what the check-in sent: see withStoredZone
			return m, cmp.Or(refused, fmt.Errorf("%w: %v", ErrSettingsRefused, err)), nil
		}
		refuse(err)
		return m, refused, nil
	}
	if refused == nil && (c.TZ != "" || c.Schedule != "") { // other settings say nothing about these two
		m.RefusedSettings = nil
	}
	changed := typ != m.ScheduleType || sched.Value != m.Schedule || tz != m.TZ
	m.ScheduleType, m.Schedule, m.TZ = typ, sched.Value, tz
	m.MarginMinutes = clampMinutes(c.MarginMinutes, m.MarginMinutes)
	m.MaxRuntimeMinutes = clampMinutes(c.MaxRuntimeMinutes, m.MaxRuntimeMinutes)
	m.FailureThreshold = min(pick(c.FailureThreshold, m.FailureThreshold), 100)
	m.RecoveryThreshold = min(pick(c.RecoveryThreshold, m.RecoveryThreshold), 100)
	if changed && m.NextExpectedAt != nil && m.Status != StatusDisabled {
		next := sched.AfterCheckIn(ci.At, m.margin())
		m.NextExpectedAt = &next
	}
	_, err = tx.Exec(ctx, `update app_monitors set schedule_type=$2, schedule=$3, tz=$4, checkin_margin_minutes=$5, max_runtime_minutes=$6,
  failure_threshold=$7, recovery_threshold=$8, next_expected_at=$9, updated_at=$10, refused_settings=$11 where id=$1`,
		m.ID, m.ScheduleType, m.Schedule, m.TZ, m.MarginMinutes, m.MaxRuntimeMinutes, m.FailureThreshold, m.RecoveryThreshold, m.NextExpectedAt, ci.At, m.RefusedSettings)
	return m, refused, err
}

// checkZone refuses the names that stand for the zone of the server: the same
// monitor would expect its job at another time on another server.
func checkZone(tz string) error {
	switch path.Base(strings.ToLower(tz)) { // "./localtime" is the same file
	case "local", "localtime":
		return fmt.Errorf("%w: time zone %q depends on the server; use a name such as Europe/Vienna or UTC", ErrInvalidConfig, tz)
	}
	return nil
}

// knownZone reports whether this server has the time zone tz.
func knownZone(tz string) bool {
	_, err := time.LoadLocation(tz)
	return err == nil
}

// usableZone reports whether a monitor may have the time zone tz.
func usableZone(tz string) bool {
	return knownZone(tz) && len(tz) <= 64 && checkZone(tz) == nil
}

// withStoredZone names the time zone of a monitor also when the server does not know
// the stored one, for example after a move. That is not saved: it ends by itself when
// the server knows the zone again.
func (m Monitor) withStoredZone() Monitor {
	if !knownZone(m.TZ) {
		m.RefusedSettings = &refusedZone
	}
	return m
}

// pick returns v when it is set (positive), else the current value.
func pick(v, current int) int {
	if v > 0 {
		return v
	}
	return current
}

// errCreatedMeanwhile: a check-in at the same time created the monitor first.
var errCreatedMeanwhile = errors.New("monitor created by another check-in")

// createLock names the lock that is held from the count of a project's monitors until the
// new one is committed. Check-ins of monitors that exist do not take it.
func createLock(siteID int32) string { return fmt.Sprintf("app-monitors:%d", siteID) }

func (s *Store) create(ctx context.Context, tx pgx.Tx, ci CheckIn) (Monitor, error) {
	if ci.Config == nil {
		return Monitor{}, ErrUnknownMonitor
	}
	c := *ci.Config
	if why := cmp.Or(c.RefusedZone, c.Refused); why != "" {
		return Monitor{}, fmt.Errorf("%w: %s", ErrInvalidConfig, why)
	}
	if c.Schedule == "" {
		return Monitor{}, ErrUnknownMonitor
	}
	if err := checkZone(c.TZ); err != nil {
		return Monitor{}, err
	}
	sched, err := ParseSchedule(c.ScheduleType, c.Schedule, c.TZ)
	if err != nil {
		return Monitor{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	// The first count refuses at the limit without a wait. The second one, under the lock,
	// sees the monitors that other check-ins have just created.
	for _, locked := range []bool{false, true} {
		if locked {
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, createLock(ci.SiteID)); err != nil {
				return Monitor{}, err
			}
		}
		var count int
		var exists bool
		if err := tx.QueryRow(ctx, `select count(*), coalesce(bool_or(slug=$2 and environment=$3), false) from app_monitors where site_id=$1`,
			ci.SiteID, ci.Slug, ci.Environment).Scan(&count, &exists); err != nil {
			return Monitor{}, err
		}
		if exists {
			return Monitor{}, errCreatedMeanwhile
		}
		if count >= MaxMonitorsPerSite {
			return Monitor{}, ErrMonitorLimit
		}
	}
	m, err := scanMonitor(tx.QueryRow(ctx, `insert into app_monitors (site_id, slug, environment, schedule_type, schedule, tz,
  checkin_margin_minutes, max_runtime_minutes, failure_threshold, recovery_threshold, created_at, updated_at)
  values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
  on conflict (site_id, slug, environment) do nothing returning `+monitorColumns,
		ci.SiteID, ci.Slug, ci.Environment, sched.Type, sched.Value, sched.TZ,
		clampMinutes(c.MarginMinutes, 1), clampMinutes(c.MaxRuntimeMinutes, 30),
		min(max(c.FailureThreshold, 1), 100), min(max(c.RecoveryThreshold, 1), 100), ci.At))
	if errors.Is(err, pgx.ErrNoRows) {
		err = errCreatedMeanwhile
	}
	return m, err
}

// Record stores one check-in and advances its monitor, in one transaction. A
// check-in carrying the id of an in-progress, timed-out or missed row completes
// that row; a repeat of a final check-in is ignored. With ErrSettingsRefused the
// check-in is stored.
func (s *Store) Record(ctx context.Context, ci CheckIn) error {
	if err := s.ensurePartition(ctx, ci.At); err != nil {
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer dbretry.Rollback(tx)
	m, refused, err := s.loadOrCreate(ctx, tx, ci)
	if err != nil {
		return err
	}
	sched, err := m.schedule()
	if err != nil {
		// The server no longer knows the stored time zone. The job ran all the
		// same, so the check-in counts, but there is no next slot to compute.
		refused = fmt.Errorf("%w: %v", ErrSettingsRefused, err)
	}
	if ci.Config != nil && len(ci.Config.Ignored) > 0 {
		refused = fmt.Errorf("%w: wrong type of %s", cmp.Or(refused, ErrSettingsRefused), strings.Join(ci.Config.Ignored, ", "))
	}
	if err := s.apply(ctx, tx, m, sched, err == nil, ci); err != nil {
		s.forgetPartitions()
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return refused
}

// lateWindow is how old a row can be that a check-in still completes.
const lateWindow = 48 * time.Hour

type checkinRow struct {
	ts      time.Time
	id      string
	status  string
	expects *time.Time
	release string
}

// apply stores a check-in. Without a usable schedule the next slot stays as it is.
func (s *Store) apply(ctx context.Context, tx pgx.Tx, m Monitor, sched Schedule, usable bool, ci CheckIn) error {
	lookback := ci.At.Add(-lateWindow)

	// The same check_in_id again: an in-progress, timed-out or missed row is completed.
	// One in progress can be older if the server was stopped for long.
	var row checkinRow
	err := tx.QueryRow(ctx, `select ts, checkin_id::text, status, expected_at, coalesce(release, '') from app_checkins
  where site_id=$1 and checkin_id=$2 and (ts >= $3 or status = 'in_progress') order by ts desc limit 1`, ci.SiteID, ci.ID, lookback).
		Scan(&row.ts, &row.id, &row.status, &row.expects, &row.release)
	switch {
	case err == nil:
		return s.complete(ctx, tx, m, sched, ci, row)
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}

	// A fresh check-in that is far earlier than the next slot while the last
	// row is a missed one is that slot arriving late.
	var last checkinRow
	err = tx.QueryRow(ctx, `select ts, checkin_id::text, status, expected_at from app_checkins
  where monitor_id=$1 and ts >= $2 order by ts desc limit 1`, m.ID, lookback).Scan(&last.ts, &last.id, &last.status, &last.expects)
	switch {
	case err == nil:
		if last.status == StatusMissed && m.NextExpectedAt != nil && ci.At.Before(m.NextExpectedAt.Add(-m.margin())) {
			return s.completeLate(ctx, tx, m, sched, ci, last)
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}

	state, outcome := m.state(), OutcomeNone
	if ci.Status != StatusInProgress {
		state, outcome = Transition(state, m.limits(), ci.Status)
	}
	if _, err := tx.Exec(ctx, `insert into app_checkins (site_id, monitor_id, ts, checkin_id, status, expected_at, duration_ms, release)
  values ($1,$2,$3,$4,$5,$6,$7,nullif($8,'')) on conflict do nothing`,
		ci.SiteID, m.ID, ci.At, ci.ID, ci.Status, m.NextExpectedAt, ci.DurationMS, ci.Release); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, m, outcome, ci.Status, ci.At, m.NextExpectedAt, ci.Release); err != nil {
		return err
	}
	var next *time.Time
	if usable {
		t := sched.AfterCheckIn(ci.At, m.margin())
		next = &t
	}
	return s.saveMonitor(ctx, tx, m, state, next, ci.At, ci.Status)
}

// A sweep advances the schedule even when the job sent nothing. A check-in
// stored out of order can still be the last one received before that sweep.
func (m *Monitor) recordActivity(at time.Time, status string, correctClock bool) {
	if correctClock || at.After(m.activeAt) {
		m.activeAt = at
	}
	if status != StatusMissed && status != StatusTimeout && (correctClock || m.LastCheckinAt == nil || at.After(*m.LastCheckinAt)) {
		m.LastCheckinAt = &at
	}
}

// An older check-in that another server stores late does not bring back a slot
// that a newer one has passed. Only correct the clock when replacing the slot,
// otherwise the sweep still needs to see that the clock was ahead.
func (s *Store) saveMonitor(ctx context.Context, tx pgx.Tx, m Monitor, st State, next *time.Time, at time.Time, status string) error {
	correctClock := next != nil && s.clockWasAhead(m)
	if next != nil && m.NextExpectedAt != nil && next.Before(*m.NextExpectedAt) && at.Before(m.activeAt) && !correctClock {
		next = nil
	}
	m.recordActivity(at, status, correctClock)
	_, err := tx.Exec(ctx, `update app_monitors set status=$2, consecutive_failures=$3, consecutive_ok=$4,
  next_expected_at=coalesce($5, next_expected_at), last_checkin_at=$6, updated_at=$7, refused_settings=$8 where id=$1`,
		m.ID, st.Status, st.Failures, st.OKs, next, m.LastCheckinAt, m.activeAt, m.RefusedSettings)
	return err
}

// clockWasAhead reports that m was last changed at a time that has not come yet.
func (s *Store) clockWasAhead(m Monitor) bool {
	return m.activeAt.After(s.now())
}

// complete finishes the row a repeated check_in_id points at. The start of the run has
// moved the slot already, so only one that a clock ahead has moved since is set again. It
// then follows from the latest start, because later runs can have checked in meanwhile.
func (s *Store) complete(ctx context.Context, tx pgx.Tx, m Monitor, sched Schedule, ci CheckIn, row checkinRow) error {
	if ci.Status == StatusInProgress || (row.status != StatusInProgress && row.status != StatusTimeout) {
		return nil // a duplicate, or the row is already final
	}
	state, outcome := m.state(), OutcomeNone
	switch {
	case ci.Status == StatusOK:
		state, outcome = Transition(state, m.limits(), StatusOK)
	case row.status == StatusInProgress: // error after in_progress: the first failure of this run
		state, outcome = Transition(state, m.limits(), ci.Status)
	}
	if _, err := tx.Exec(ctx, `update app_checkins set status=$4, duration_ms=coalesce($5, duration_ms), release=coalesce(nullif($6,''), release)
  where site_id=$1 and checkin_id=$2 and ts=$3`,
		ci.SiteID, row.id, row.ts, ci.Status, ci.DurationMS, ci.Release); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, m, outcome, ci.Status, ci.At, row.expects, cmp.Or(ci.Release, row.release)); err != nil {
		return err
	}
	var next *time.Time
	if sched.Type != "" && s.clockWasAhead(m) {
		start := row.ts
		if start.After(ci.At) { // the run began while the clock was ahead
			start = ci.At
		}
		var latest *time.Time
		if err := tx.QueryRow(ctx, `select max(coalesce(started_at, ts)) from app_checkins
  where monitor_id=$1 and ts >= $2 and ts <= $3 and coalesce(started_at, ts) <= $3 and status <> 'missed'`, m.ID, ci.At.Add(-lateWindow), ci.At).Scan(&latest); err != nil {
			return fmt.Errorf("find the latest check-in: %w", err)
		}
		if latest != nil && latest.After(start) {
			start = *latest
		}
		n := sched.AfterCheckIn(start, m.margin())
		next = &n
	}
	return s.saveMonitor(ctx, tx, m, state, next, ci.At, ci.Status)
}

// completeLate turns the latest missed row into the check-in that arrived late.
// It counts toward recovery but never raises a second alert for the slot.
func (s *Store) completeLate(ctx context.Context, tx pgx.Tx, m Monitor, sched Schedule, ci CheckIn, row checkinRow) error {
	state, outcome := m.state(), OutcomeNone
	if ci.Status == StatusOK {
		state, outcome = Transition(state, m.limits(), StatusOK)
	}
	if _, err := tx.Exec(ctx, `update app_checkins set status=$4, checkin_id=$5, duration_ms=$6, release=nullif($7,''), started_at=$8
  where site_id=$1 and checkin_id=$2 and ts=$3`,
		ci.SiteID, row.id, row.ts, ci.Status, ci.ID, ci.DurationMS, ci.Release, ci.At); err != nil {
		return err
	}
	if err := addEvent(ctx, tx, m, outcome, ci.Status, ci.At, row.expects, ci.Release); err != nil {
		return err
	}
	var next *time.Time
	switch {
	case sched.Type == ScheduleInterval:
		n := sched.After(ci.At)
		next = &n
	case sched.Type != "" && s.clockWasAhead(m): // the slot is too far away
		n := sched.AfterCheckIn(ci.At, m.margin())
		next = &n
	}
	return s.saveMonitor(ctx, tx, m, state, next, ci.At, ci.Status)
}

// pullBackSlots corrects crontab monitors whose stored next slot is later than
// the one their last activity leads to. Releases up to v0.1.37 moved the slot
// one further with every extra check-in, which kept a silent job from being
// reported. updated_at counts as activity because re-enabling a monitor starts
// it from that time. The first sweep of a process runs this; later check-ins
// keep the slot right. all is false when a monitor was locked, so that the next
// sweep has to run it again.
func (s *Store) pullBackSlots(ctx context.Context) (all bool, err error) {
	rows, err := s.pool.Query(ctx, `select `+monitorColumns+` from app_monitors
  where schedule_type = 'crontab' and status <> 'disabled' and next_expected_at is not null`)
	if err != nil {
		return false, fmt.Errorf("list crontab monitors: %w", err)
	}
	type fix struct {
		id           int64
		active, next time.Time
	}
	var fixes []fix
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return false, err
		}
		sched, err := m.schedule()
		if err != nil {
			continue
		}
		if next := sched.AfterCheckIn(m.activeAt, m.margin()); next.Before(*m.NextExpectedAt) {
			fixes = append(fixes, fix{m.ID, m.activeAt, next})
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	all = true
	for _, f := range fixes {
		done, err := s.pullBackSlot(ctx, f.id, f.active, f.next)
		if err != nil {
			return false, err
		}
		all = all && done
	}
	return all, nil
}

// correctSlots brings back the next slot of monitors that were changed while the clock was
// ahead and got no check-in since. Activity in the future is the sign of that. A slot
// that a check-in at this moment could lead to stays, so a long interval is not touched.
// This moment is not the time of the sweep, which can have waited for the writer since: what
// arrived meanwhile is not in the future.
func (s *Store) correctSlots(ctx context.Context) error {
	now := s.now()
	rows, err := s.pool.Query(ctx, `select `+monitorColumns+` from app_monitors
  where status <> 'disabled' and next_expected_at is not null and greatest(last_checkin_at, updated_at) > $1`, now.Add(time.Minute)) // clocks of two servers differ a little
	if err != nil {
		return fmt.Errorf("list monitors changed in the future: %w", err)
	}
	type fix struct {
		id           int64
		active, next time.Time
	}
	var fixes []fix
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return err
		}
		sched, err := m.schedule()
		if err != nil {
			continue
		}
		if next := sched.AfterCheckIn(now, m.margin()); next.Before(*m.NextExpectedAt) {
			fixes = append(fixes, fix{m.ID, m.activeAt, next})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err := s.pullBackSlot(ctx, f.id, f.active, f.next); err != nil { // one that is locked: the next sweep
			return err
		}
	}
	return nil
}

// pullBackSlot changes nothing after a check-in or a change later than active. done is
// false when another session has the monitor locked.
func (s *Store) pullBackSlot(ctx context.Context, id int64, active, next time.Time) (done bool, err error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer dbretry.Rollback(tx)
	err = tx.QueryRow(ctx, `select true from app_monitors where id=$1 for update skip locked`, id).Scan(&done)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("correct next slot: %w", err)
	}
	if _, err := tx.Exec(ctx, `update app_monitors set next_expected_at=$3
  where id=$1 and next_expected_at > $3 and greatest(last_checkin_at, updated_at) = $2`, id, active, next); err != nil {
		return false, fmt.Errorf("correct next slot: %w", err)
	}
	return true, tx.Commit(ctx)
}

// Sweep writes the missed and timed-out check-ins due at now. It returns how
// many of each. A monitor that errors is skipped and reported after the rest. One that
// another session has locked is left for the next sweep.
func (s *Store) Sweep(ctx context.Context, now time.Time) (missed, timeouts int, err error) {
	return s.sweep(ctx, now, nil)
}

// writable reports whether the database can store something at this moment.
func (s *Store) writable(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var readOnly bool
	return s.pool.QueryRow(ctx, `select current_setting('transaction_read_only')::bool`).Scan(&readOnly) == nil && !readOnly
}

// sweep leaves out the monitors for which waits is true; it can be nil.
func (s *Store) sweep(ctx context.Context, now time.Time, waits func(siteID int32, slug, environment string) bool) (missed, timeouts int, err error) {
	if err := s.ensurePartition(ctx, now); err != nil {
		return 0, 0, err
	}
	var errs []error
	s.mu.Lock()
	fixed := s.slotsFixed
	s.mu.Unlock()
	if !fixed {
		all, err := s.pullBackSlots(ctx)
		if err != nil {
			errs = append(errs, err)
		} else {
			s.mu.Lock()
			s.slotsFixed = all
			s.mu.Unlock()
		}
	}
	if err := s.correctSlots(ctx); err != nil {
		errs = append(errs, err)
	}
	timeoutRows, err := s.pool.Query(ctx, `select c.site_id, c.checkin_id::text, c.ts, c.monitor_id, m.slug, m.environment from app_checkins c
  join app_monitors m on m.id = c.monitor_id
  join sites s on s.id = m.site_id and s.deleted_at is null
  join orgs o on o.id = s.org_id and o.deleted_at is null
  where c.status='in_progress' and coalesce(c.started_at, c.ts) + m.max_runtime_minutes * interval '1 minute' < $1 and m.status <> 'disabled'
  order by coalesce(c.started_at, c.ts) limit 500`, now)
	if err != nil {
		return 0, 0, fmt.Errorf("list timeouts: %w", err)
	}
	type timeoutRef struct {
		site    int32
		id      string
		ts      time.Time
		monitor int64
	}
	var refs []timeoutRef
	for timeoutRows.Next() {
		var r timeoutRef
		var slug, environment string
		if err := timeoutRows.Scan(&r.site, &r.id, &r.ts, &r.monitor, &slug, &environment); err != nil {
			timeoutRows.Close()
			return 0, 0, err
		}
		if waits != nil && waits(r.site, slug, environment) {
			continue
		}
		refs = append(refs, r)
	}
	timeoutRows.Close()
	if err := timeoutRows.Err(); err != nil {
		return 0, 0, err
	}
	for _, r := range refs {
		done, err := s.timeoutOne(ctx, r.site, r.id, r.ts, r.monitor, now)
		if err != nil {
			errs = append(errs, err)
		}
		if done {
			timeouts++
		}
	}

	dueRows, err := s.pool.Query(ctx, `select m.id, m.site_id, m.slug, m.environment from app_monitors m
  join sites s on s.id = m.site_id and s.deleted_at is null
  join orgs o on o.id = s.org_id and o.deleted_at is null
  where m.status <> 'disabled' and m.next_expected_at is not null and m.next_expected_at + m.checkin_margin_minutes * interval '1 minute' < $1
  order by m.next_expected_at limit 500`, now)
	if err != nil {
		return missed, timeouts, fmt.Errorf("list due monitors: %w", err)
	}
	var ids []int64
	for dueRows.Next() {
		var id int64
		var site int32
		var slug, environment string
		if err := dueRows.Scan(&id, &site, &slug, &environment); err != nil {
			dueRows.Close()
			return missed, timeouts, err
		}
		if waits != nil && waits(site, slug, environment) {
			continue
		}
		ids = append(ids, id)
	}
	dueRows.Close()
	if err := dueRows.Err(); err != nil {
		return missed, timeouts, err
	}
	for _, id := range ids {
		done, err := s.missOne(ctx, id, now)
		if err != nil {
			errs = append(errs, err)
		}
		if done {
			missed++
		}
	}
	return missed, timeouts, errors.Join(errs...)
}

func (s *Store) timeoutOne(ctx context.Context, siteID int32, id string, ts time.Time, monitorID int64, now time.Time) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer dbretry.Rollback(tx)
	m, err := scanMonitor(tx.QueryRow(ctx, `select `+monitorColumns+` from app_monitors where id=$1 for update skip locked`, monitorID))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // locked by a check-in, or gone
	}
	if err != nil {
		return false, err
	}
	var row checkinRow
	if err := tx.QueryRow(ctx, `select status, expected_at, coalesce(release, '') from app_checkins where site_id=$1 and checkin_id=$2 and ts=$3 for update`,
		siteID, id, ts).Scan(&row.status, &row.expects, &row.release); err != nil {
		return false, err
	}
	if row.status != StatusInProgress { // completed since the list
		return false, nil
	}
	state, outcome := Transition(m.state(), m.limits(), StatusTimeout)
	if _, err := tx.Exec(ctx, `update app_checkins set status='timeout' where site_id=$1 and checkin_id=$2 and ts=$3`, siteID, id, ts); err != nil {
		return false, err
	}
	if err := addEvent(ctx, tx, m, outcome, StatusTimeout, now, row.expects, row.release); err != nil {
		return false, err
	}
	if err := s.saveMonitor(ctx, tx, m, state, nil, now, StatusTimeout); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// restoredAfter returns when a project, or its organization, was last restored, if that was
// after at.
func restoredAfter(ctx context.Context, tx pgx.Tx, siteID int32, at time.Time) (restored *time.Time, err error) {
	err = tx.QueryRow(ctx, `select greatest(
  (select max(a.created_at) from audit_log a where a.org_id = s.org_id and a.created_at > $2
    and (a.action = 'site.restored' and a.target_id = s.id or a.action = 'organization.restored')),
  (select max(a.created_at) from audit_log a where a.org_id is null and a.created_at > $2
    and a.action = 'instance.organization.restored' and a.target_id = s.org_id))
from sites s where s.id = $1`, siteID, at).Scan(&restored)
	return restored, err
}

func (s *Store) missOne(ctx context.Context, id int64, now time.Time) (bool, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer dbretry.Rollback(tx)
	m, err := scanMonitor(tx.QueryRow(ctx, `select `+monitorColumns+` from app_monitors where id=$1 for update skip locked`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil // locked by a check-in, or gone
	}
	if err != nil {
		return false, err
	}
	if m.Status == StatusDisabled || m.NextExpectedAt == nil || !m.NextExpectedAt.Add(m.margin()).Before(now) {
		return false, nil // a check-in arrived since the list
	}
	sched, err := m.schedule()
	if err != nil {
		return false, err
	}
	slot := *m.NextExpectedAt
	if sched.Type == ScheduleCrontab {
		// Earlier versions stored slots on days excluded by a wildcard step.
		slot = sched.After(slot.Add(-time.Minute))
		if !slot.Add(m.margin()).Before(now) {
			if _, err := tx.Exec(ctx, `update app_monitors set next_expected_at=$2 where id=$1`, m.ID, slot); err != nil {
				return false, err
			}
			return false, tx.Commit(ctx)
		}
	}
	restored, err := restoredAfter(ctx, tx, m.SiteID, slot)
	if err != nil {
		return false, err
	}
	if restored != nil { // the project was deleted then and could not receive a check-in
		if _, err := tx.Exec(ctx, `update app_monitors set next_expected_at=$2 where id=$1`, m.ID, sched.After(*restored)); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	next := sched.After(slot)
	if !next.After(now) {
		next = sched.After(now) // long outage: one miss, then back on schedule
	}
	state, outcome := Transition(m.state(), m.limits(), StatusMissed)
	if _, err := tx.Exec(ctx, `insert into app_checkins (site_id, monitor_id, ts, checkin_id, status, expected_at)
  values ($1,$2,$3,$4,'missed',$5)`, m.SiteID, m.ID, now, NewUUID(), slot); err != nil {
		return false, err
	}
	if err := addEvent(ctx, tx, m, outcome, StatusMissed, now, &slot, ""); err != nil {
		return false, err
	}
	if err := s.saveMonitor(ctx, tx, m, state, &next, now, StatusMissed); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// AlertEvent is what the alert-rules job turns into a notification: a monitor
// started failing, works again, or was turned off while it failed.
type AlertEvent struct {
	ID          int64 // of one monitor, a later event has a higher one
	MonitorID   int64
	Slug        string
	Environment string
	Status      string    // error, missed or timeout for a failure; ok or disabled (also: deleted) for its end
	At          time.Time // when it was noticed
	ExpectedAt  *time.Time
	Release     string
	OldAt       *time.Time // the time that releases without app_monitor_events gave it
}

// Ends reports whether the event ends an outage.
func (e AlertEvent) Ends() bool { return !isFailure(e.Status) }

// addEvent stores a threshold crossing for the alert rules. The caller has the
// monitor locked, so the ids of its events have the order in which they happened.
func addEvent(ctx context.Context, tx pgx.Tx, m Monitor, o Outcome, status string, at time.Time, expected *time.Time, release string) error {
	if o == OutcomeNone {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into app_monitor_events (site_id, monitor_id, slug, environment, status, at, expected_at, release)
  values ($1,$2,$3,$4,$5,$6,$7,nullif($8,''))`, m.SiteID, m.ID, m.Slug, m.Environment, status, at, expected, release); err != nil {
		return fmt.Errorf("store monitor event: %w", err)
	}
	return nil
}

// addTurnedOff ends the outage of a failing monitor that nobody watches any longer.
func addTurnedOff(ctx context.Context, tx pgx.Tx, m Monitor, now time.Time) error {
	if !isFailure(m.Status) {
		return nil
	}
	return addEvent(ctx, tx, m, OutcomeRecovery, StatusDisabled, now, nil, "")
}

// Key is the key of the alert for an event. It has the id of the event, because
// several events of a monitor can have the same time: monitor:<id>:event<event
// id>:<status, or resolved for an end>. An event with OldAt keeps the key that earlier
// releases gave it, with microseconds for a failure and seconds for an end.
func (e AlertEvent) Key() string {
	switch {
	case e.OldAt != nil && e.Ends():
		return fmt.Sprintf("monitor:%d:%d:resolved", e.MonitorID, e.OldAt.Unix())
	case e.OldAt != nil:
		return fmt.Sprintf("monitor:%d:%d:%s", e.MonitorID, e.OldAt.UnixMicro(), e.Status)
	case e.Ends():
		return fmt.Sprintf("monitor:%d:event%d:resolved", e.MonitorID, e.ID)
	}
	return fmt.Sprintf("monitor:%d:event%d:%s", e.MonitorID, e.ID, e.Status)
}

// AlertQuery selects the events of a project that an alert still has to look at.
type AlertQuery struct {
	SiteID       int32
	AlertID      int64
	Since        time.Time
	Slugs        []string // all when empty
	Environments []string // all when empty
	Releases     []string // applies to the start of an outage only
	Failures     []string // the statuses that the alert reports
	Limit        int
}

// AlertEvents lists events, oldest first. It leaves out the outages of a kind that
// the alert does not report, and of each monitor everything up to the last event that
// the alert has a key for (see Key): it reports the events of a monitor in their
// order, so the earlier ones are done. What is left of a monitor starts with an event
// not yet reported and has no gaps. Of a monitor with nothing to report that is at
// most the end of an outage that was not reported either, so there is room for one
// more event of each monitor than the limit says.
//
// The end of an outage that the alert reported is listed even if the alert was changed
// since and no longer covers the monitor or the kind. So is an end whose outage began
// before Since: the alert has to know itself whether it reported it. Events copied from
// an earlier release can have two ends in a row; then the second one is listed too.
// Only the evaluator recognizes the older dedup keys, so it also checks ends
// after a copied failure whose release no longer matches.
func (s *Store) AlertEvents(ctx context.Context, q AlertQuery) ([]AlertEvent, error) {
	rows, err := s.pool.Query(ctx, `select id, monitor_id, slug, environment, status, at, expected_at, coalesce(release,''), old_at from (
  select *, lag(status) over w as before, lag(reported, 1, false) over w as before_reported,
    lag(matches_release or old_at is not null) over w as before_release, max(id) filter (where reported) over (partition by monitor_id) as done
  from (
    select v.*, old_at is null and exists (select 1 from app_alert_fired f where f.alert_id=$3
      and f.dedup_key = 'monitor:' || monitor_id || ':event' || id || ':' || case when status in ('ok', 'disabled') then 'resolved' else status end) as reported,
      (cardinality($4::text[]) = 0 or slug = any($4)) and (cardinality($5::text[]) = 0 or environment = any($5)) as covered,
      (cardinality($7::text[]) = 0 or release = any($7)) as matches_release
    from app_monitor_events v where site_id=$1 and at >= $2
  ) all_events window w as (partition by monitor_id order by id)
) e where (done is null or id > done) and case
  when status in ('ok', 'disabled') then before_reported or before is null
    or covered and (before in ('ok', 'disabled') or before = any($6) and before_release)
  else covered and status = any($6) and matches_release end
order by id limit $8`, q.SiteID, q.Since, q.AlertID, append([]string{}, q.Slugs...), append([]string{}, q.Environments...),
		q.Failures, append([]string{}, q.Releases...), q.Limit+MaxMonitorsPerSite)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertEvent
	for rows.Next() {
		var e AlertEvent
		if err := rows.Scan(&e.ID, &e.MonitorID, &e.Slug, &e.Environment, &e.Status, &e.At, &e.ExpectedAt, &e.Release, &e.OldAt); err != nil {
			return nil, err
		}
		e.ExpectedAt = jsonTime(e.ExpectedAt)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListMonitors returns the site's monitors by slug.
func (s *Store) ListMonitors(ctx context.Context, siteID int32) ([]Monitor, error) {
	rows, err := s.pool.Query(ctx, `select `+monitorColumns+` from app_monitors where site_id=$1 order by slug, environment`, siteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Monitor{}
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m.withStoredZone())
	}
	return out, rows.Err()
}

// Checkin is one check-in row for the API.
type Checkin struct {
	ID         string     `json:"checkin_id"`
	At         time.Time  `json:"timestamp"`
	Status     string     `json:"status"`
	ExpectedAt *time.Time `json:"expected_at"`
	DurationMS *int64     `json:"duration_ms"`
	Release    string     `json:"release"`
}

// ListCheckins returns a monitor's newest check-ins.
func (s *Store) ListCheckins(ctx context.Context, siteID int32, monitorID int64, limit int) ([]Checkin, error) {
	limit = min(max(limit, 1), 100)
	var exists bool
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from app_monitors where id=$1 and site_id=$2)`, monitorID, siteID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `select checkin_id::text, ts, status, expected_at, duration_ms, coalesce(release,'')
  from app_checkins where site_id=$1 and monitor_id=$2 order by ts desc limit $3`, siteID, monitorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Checkin{}
	for rows.Next() {
		var c Checkin
		if err := rows.Scan(&c.ID, &c.At, &c.Status, &c.ExpectedAt, &c.DurationMS, &c.Release); err != nil {
			return nil, err
		}
		c.ExpectedAt = jsonTime(c.ExpectedAt)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Patch changes the operator-editable fields of a monitor; nil leaves a field.
type Patch struct {
	Disabled          *bool
	MarginMinutes     *int
	MaxRuntimeMinutes *int
}

// Update applies a patch. Re-enabling restarts the monitor from ok with the
// next slot computed from now.
func (s *Store) Update(ctx context.Context, siteID int32, id int64, p Patch) (Monitor, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Monitor{}, err
	}
	defer dbretry.Rollback(tx)
	m, err := scanMonitor(tx.QueryRow(ctx, `select `+monitorColumns+` from app_monitors where id=$1 and site_id=$2 for update`, id, siteID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Monitor{}, ErrNotFound
	}
	if err != nil {
		return Monitor{}, err
	}
	now := s.now()
	if p.MarginMinutes != nil {
		if *p.MarginMinutes < 1 || *p.MarginMinutes > 1440 {
			return Monitor{}, fmt.Errorf("%w: checkin_margin_minutes must be 1-1440", ErrInvalidConfig)
		}
		m.MarginMinutes = *p.MarginMinutes
	}
	if p.MaxRuntimeMinutes != nil {
		if *p.MaxRuntimeMinutes < 1 || *p.MaxRuntimeMinutes > 1440 {
			return Monitor{}, fmt.Errorf("%w: max_runtime_minutes must be 1-1440", ErrInvalidConfig)
		}
		m.MaxRuntimeMinutes = *p.MaxRuntimeMinutes
	}
	if p.Disabled != nil {
		switch {
		case *p.Disabled:
			if err := addTurnedOff(ctx, tx, m, now); err != nil {
				return Monitor{}, err
			}
			m.Status = StatusDisabled
		case m.Status == StatusDisabled:
			sched, err := m.schedule()
			if err != nil {
				return Monitor{}, fmt.Errorf("%w: the monitor cannot be enabled: %v; send a check-in with a time zone and a schedule that this server can use", ErrInvalidConfig, err)
			}
			next := sched.After(now)
			m.Status, m.Failures, m.OKs, m.NextExpectedAt = StatusOK, 0, 0, &next
			// Runs whose time ran out while nobody watched are no news.
			if _, err := tx.Exec(ctx, `update app_checkins set status='timeout'
  where monitor_id=$1 and status='in_progress' and coalesce(started_at, ts) + $2 * interval '1 minute' < $3`, m.ID, m.MaxRuntimeMinutes, now); err != nil {
				return Monitor{}, err
			}
		}
	}
	m.RefusedSettings = nil // the next check-in sets it again if its settings are still wrong
	if _, err := tx.Exec(ctx, `update app_monitors set checkin_margin_minutes=$2, max_runtime_minutes=$3, status=$4, consecutive_failures=$5,
  consecutive_ok=$6, next_expected_at=$7, updated_at=$8, refused_settings=null where id=$1`,
		m.ID, m.MarginMinutes, m.MaxRuntimeMinutes, m.Status, m.Failures, m.OKs, m.NextExpectedAt, now); err != nil {
		return Monitor{}, err
	}
	return m.withStoredZone(), tx.Commit(ctx)
}

// Delete removes a monitor and its check-ins. What happened to it stays for the alert rules.
func (s *Store) Delete(ctx context.Context, siteID int32, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer dbretry.Rollback(tx)
	m, err := scanMonitor(tx.QueryRow(ctx, `delete from app_monitors where id=$1 and site_id=$2 returning `+monitorColumns, id, siteID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := addTurnedOff(ctx, tx, m, s.now()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from app_checkins where site_id=$1 and monitor_id=$2`, siteID, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
