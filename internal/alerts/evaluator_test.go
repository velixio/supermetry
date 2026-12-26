package alerts

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/mail"
	"supermetry/internal/sites"
)

func TestEvaluatorUsesExactTrafficWindowsAndCooldown(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 30, 0, 0, time.UTC)
	lastFired := now.Add(-5 * time.Hour)
	repo := &fakeRepository{alerts: []Alert{
		{ID: 1, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 100, ChannelIDs: []int64{1}, Enabled: true},
		{ID: 2, SiteID: 10, Kind: AlertTrafficDrop, Threshold: 50, ChannelIDs: []int64{1}, Enabled: true},
		{ID: 3, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1}, Enabled: true, LastFiredAt: &lastFired},
	}}
	source := &fakeMetricSource{drop: VisitorDrop{Value: 40, Baseline: 100, From: now.Add(-24 * time.Hour), To: now}}
	deliverer := &fakeDeliverer{}
	active := &fakeActiveVisitors{visitors: 120}
	evaluator := NewEvaluator(repo, source, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, active, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := (metricCall{siteID: 10, to: now}); len(source.dropCalls) != 1 || source.dropCalls[0] != want {
		t.Fatalf("traffic drop calls = %+v, want one %+v", source.dropCalls, want)
	}
	if active.siteID != 10 || !active.since.Equal(now.Add(-time.Hour)) {
		t.Fatalf("active visitor window = site %d since %v", active.siteID, active.since)
	}
	if len(deliverer.notifications) != 2 {
		t.Fatalf("deliveries = %d, want spike and drop", len(deliverer.notifications))
	}
	if len(repo.marked) != 2 {
		t.Fatalf("marked = %v, want alerts 1 and 2", repo.marked)
	}
}

// Yesterday stays the same all day, so one message about it is enough.
func TestTrafficDropOfAWholeDayFiresOncePerDay(t *testing.T) {
	kathmandu := mustLocation(t, "Asia/Kathmandu")
	now := time.Date(2026, 10, 8, 12, 30, 0, 0, kathmandu)
	today, yesterday := now.Add(-12*time.Hour), now.Add(-13*time.Hour)
	repo := &fakeRepository{}
	for id, last := range []*time.Time{nil, &today, &yesterday} {
		repo.alerts = append(repo.alerts, Alert{ID: int64(id + 1), SiteID: 10, Kind: AlertTrafficDrop, Threshold: 50, ChannelIDs: []int64{1}, Enabled: true, LastFiredAt: last})
	}
	source := &fakeMetricSource{drop: VisitorDrop{Value: 40, Baseline: 100, WholeDay: true}}
	if err := NewEvaluator(repo, source, staticRegistry{site: sites.Site{ID: 10, TZ: kathmandu}}, &fakeActiveVisitors{}, &fakeDeliverer{}, func() time.Time { return now }).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repo.marked, []int64{1, 3}) {
		t.Fatalf("marked = %v, want alerts 1 and 3", repo.marked)
	}
}

func TestEvaluatorUsesSiteLocalDayForGoalAndCooldown(t *testing.T) {
	kathmandu := mustLocation(t, "Asia/Kathmandu")
	now := time.Date(2026, 10, 8, 0, 15, 0, 0, kathmandu)
	yesterday := now.Add(-time.Hour)
	today := now.Add(-15 * time.Minute)
	goalID := int64(44)
	repo := &fakeRepository{alerts: []Alert{
		{ID: 1, SiteID: 10, Kind: AlertGoalReached, Threshold: 3, GoalID: &goalID, ChannelIDs: []int64{1}, Enabled: true, LastFiredAt: &yesterday},
		{ID: 2, SiteID: 10, Kind: AlertGoalReached, Threshold: 3, GoalID: &goalID, ChannelIDs: []int64{1}, Enabled: true, LastFiredAt: &today},
	}}
	source := &fakeMetricSource{conversionValues: []float64{3}}
	deliverer := &fakeDeliverer{}
	evaluator := NewEvaluator(repo, source, staticRegistry{site: sites.Site{ID: 10, TZ: kathmandu}}, &fakeActiveVisitors{}, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(source.conversionCalls) != 1 {
		t.Fatalf("conversion calls = %d, want 1", len(source.conversionCalls))
	}
	call := source.conversionCalls[0]
	wantFrom := time.Date(2026, 10, 8, 0, 0, 0, 0, kathmandu)
	if call.siteID != 10 || call.goalID != goalID || !call.from.Equal(wantFrom) || !call.to.Equal(now) {
		t.Fatalf("conversion call = %+v, want site=10 goal=44 from=%v to=%v", call, wantFrom, now)
	}
	if len(deliverer.notifications) != 1 || len(repo.marked) != 1 || repo.marked[0] != 1 {
		t.Fatalf("deliveries=%d marked=%v, want only alert 1", len(deliverer.notifications), repo.marked)
	}
}

func TestEvaluatorRetriesOnlyFailedChannelsBeforeMarkingFired(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{alerts: []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1, 2}, Enabled: true}}}
	source := &fakeMetricSource{}
	deliverer := &fakeDeliverer{failAt: 1}
	evaluator := NewEvaluator(repo, source, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err == nil {
		t.Fatal("Run() error = nil, want delivery failure")
	}
	if len(repo.marked) != 0 {
		t.Fatalf("marked = %v, want evaluation pending while a channel failed", repo.marked)
	}

	// A later scheduler tick can run in a new process after an instance handoff.
	evaluator = NewEvaluator(repo, source, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 0}, deliverer, func() time.Time { return now.Add(5 * time.Minute) })
	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(repo.marked) != 1 || repo.marked[0] != 7 {
		t.Fatalf("marked = %v, want alert 7 after every channel succeeds", repo.marked)
	}
	wantChannels := []int64{1, 2, 1}
	if len(deliverer.channelIDs) != len(wantChannels) {
		t.Fatalf("delivery channels = %v, want %v", deliverer.channelIDs, wantChannels)
	}
	for i := range wantChannels {
		if deliverer.channelIDs[i] != wantChannels[i] {
			t.Fatalf("delivery channels = %v, want %v", deliverer.channelIDs, wantChannels)
		}
	}
}

func TestEvaluatorDoesNotMarkFiredWhenEveryDeliveryFails(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{alerts: []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1, 2}, Enabled: true}}}
	deliverer := &fakeDeliverer{failAll: true}
	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err == nil {
		t.Fatal("Run() error = nil, want delivery failures")
	}
	if len(repo.marked) != 0 {
		t.Fatalf("marked = %v, want no cooldown after failed deliveries", repo.marked)
	}
	if deliverer.calls != 2 {
		t.Fatalf("delivery calls = %d, want every channel attempted", deliverer.calls)
	}
}

func TestEvaluatorStopsRetryingChannelAfterBoundedFailures(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{alerts: []Alert{{
		ID:      7,
		SiteID:  10,
		Kind:    AlertTrafficSpike,
		Enabled: true,
		DeliveryState: &DeliveryState{
			Notification: Notification{AlertID: 7, SiteID: 10, Kind: AlertTrafficSpike, FiredAt: now},
			ChannelIDs:   []int64{1},
		},
	}}}
	deliverer := &fakeDeliverer{failAll: true}
	var failures []deliveryFailure

	for tick := 1; tick <= 3; tick++ {
		evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{}, &fakeActiveVisitors{}, deliverer, func() time.Time { return now.Add(time.Duration(tick) * jobInterval) }, func(alertID, channelID int64, kind ChannelKind, err error) {
			failures = append(failures, deliveryFailure{alertID: alertID, channelID: channelID, kind: kind, err: err})
		})
		if err := evaluator.Run(context.Background()); err == nil {
			t.Fatalf("tick %d: Run() error = nil, want delivery failure", tick)
		}
		if tick < 3 && len(repo.marked) != 0 {
			t.Fatalf("tick %d: marked = %v, want delivery pending", tick, repo.marked)
		}
	}

	if deliverer.calls != 3 {
		t.Fatalf("delivery calls = %d, want 3", deliverer.calls)
	}
	if len(repo.marked) != 1 || repo.marked[0] != 7 {
		t.Fatalf("marked = %v, want terminally failed alert 7 settled", repo.marked)
	}
	if len(failures) != 3 || !strings.Contains(failures[2].err.Error(), "permanently failed") {
		t.Fatalf("failures = %+v, want third failure logged as permanent", failures)
	}

	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{}, deliverer, func() time.Time { return now.Add(4 * jobInterval) })
	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deliverer.calls != 3 {
		t.Fatalf("delivery calls after settlement = %d, want no retry", deliverer.calls)
	}
}

func TestEvaluatorDropsPendingDeliveryForDeletedChannel(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{
		alerts: []Alert{{
			ID:      7,
			SiteID:  10,
			Enabled: true,
			DeliveryState: &DeliveryState{
				Notification: Notification{AlertID: 7, SiteID: 10, Kind: AlertTrafficSpike, FiredAt: now},
				ChannelIDs:   []int64{99},
			},
		}},
		channels: []DeliveryChannel{},
	}
	deliverer := &fakeDeliverer{}
	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{}, &fakeActiveVisitors{}, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deliverer.calls != 0 {
		t.Fatalf("delivery calls = %d, want deleted channel skipped", deliverer.calls)
	}
	if len(repo.marked) != 1 || repo.marked[0] != 7 {
		t.Fatalf("marked = %v, want deleted pending channel settled", repo.marked)
	}
}

func TestEvaluatorSkipsDisabledChannelAndContinuesOtherDeliveries(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{
		alerts:   []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1, 2}, Enabled: true}},
		channels: []DeliveryChannel{{ID: 1, Kind: ChannelTelegram, Enabled: false}, {ID: 2, Kind: ChannelEmail, Enabled: true, Recipients: []string{"owner@example.test"}}},
	}
	deliverer := &fakeDeliverer{}
	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deliverer.calls != 1 || len(repo.marked) != 1 {
		t.Fatalf("deliveries=%d marked=%v", deliverer.calls, repo.marked)
	}
}

func TestEvaluatorConsumesEvaluationWithNoEnabledChannels(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{
		alerts:   []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1}, Enabled: true}},
		channels: []DeliveryChannel{{ID: 1, Kind: ChannelEmail, Enabled: false, Recipients: []string{"owner@example.test"}}},
	}
	deliverer := &fakeDeliverer{}
	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, deliverer, func() time.Time { return now })

	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	repo.channels[0].Enabled = true
	if err := evaluator.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if deliverer.calls != 0 {
		t.Fatalf("delivery calls = %d, want stale evaluation skipped after enabling channel", deliverer.calls)
	}
	if len(repo.marked) != 1 || repo.marked[0] != 7 {
		t.Fatalf("marked = %v, want evaluation consumed once", repo.marked)
	}
}

func TestEvaluatorReportsDeliveryFailureOnceWithoutChannelSecrets(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	repo := &fakeRepository{alerts: []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{8}, Enabled: true}}}
	source := &fakeMetricSource{}
	deliverer := &fakeDeliverer{failAt: 1}
	var failures []deliveryFailure
	evaluator := NewEvaluator(repo, source, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, deliverer, func() time.Time { return now }, func(alertID, channelID int64, kind ChannelKind, err error) {
		failures = append(failures, deliveryFailure{alertID: alertID, channelID: channelID, kind: kind, err: err})
	})

	if err := evaluator.Run(context.Background()); err == nil {
		t.Fatal("Run() error = nil, want delivery failure")
	}
	if len(failures) != 1 || failures[0].alertID != 7 || failures[0].channelID != 8 || failures[0].kind != ChannelEmail || failures[0].err == nil {
		t.Fatalf("failures = %+v", failures)
	}
}

func TestEvaluatorJobRunsEveryFiveMinutes(t *testing.T) {
	evaluator := NewEvaluator(&fakeRepository{}, &fakeMetricSource{}, staticRegistry{}, &fakeActiveVisitors{}, &fakeDeliverer{}, time.Now)
	job := evaluator.Job()
	if job.Name != "alerts" || job.Every != 5*time.Minute {
		t.Fatalf("Job() = name %q every %v", job.Name, job.Every)
	}
}

type metricCall struct {
	siteID int32
	goalID int64
	from   time.Time
	to     time.Time
}

type fakeMetricSource struct {
	drop             VisitorDrop
	earlier          [3]float64
	weeks            []int
	earlierErr       error
	conversionValues []float64
	dropCalls        []metricCall
	conversionCalls  []metricCall
}

type fakeActiveVisitors struct {
	siteID   int32
	since    time.Time
	visitors int
}

func (f *fakeActiveVisitors) ActiveSince(siteID int32, since time.Time) (int, []int32) {
	f.siteID = siteID
	f.since = since
	return f.visitors, nil
}

func (f *fakeMetricSource) VisitorDrop(_ context.Context, site sites.Site, now time.Time) (VisitorDrop, error) {
	f.dropCalls = append(f.dropCalls, metricCall{siteID: site.ID, to: now})
	return f.drop, nil
}

func (f *fakeMetricSource) EarlierVisitors(_ context.Context, _ sites.Site, _ VisitorDrop, weeks int) (float64, error) {
	f.weeks = append(f.weeks, weeks)
	return f.earlier[weeks-2], f.earlierErr
}

func (f *fakeMetricSource) Conversions(_ context.Context, site sites.Site, goalID int64, from, to time.Time) (float64, error) {
	f.conversionCalls = append(f.conversionCalls, metricCall{siteID: site.ID, goalID: goalID, from: from, to: to})
	value := f.conversionValues[0]
	f.conversionValues = f.conversionValues[1:]
	return value, nil
}

type fakeRepository struct {
	alerts   []Alert
	channels []DeliveryChannel
	marked   []int64
	records  []DeliveryRecord
	loadErr  error
}

func (f *fakeRepository) RecordDelivery(_ context.Context, alertID int64, channel DeliveryChannel, notification Notification, attempts int, status DeliveryStatus, failure DeliveryFailure, at time.Time) error {
	f.records = append(f.records, DeliveryRecord{AlertID: alertID, SiteID: notification.SiteID, ChannelID: channel.ID, ChannelKind: channel.Kind, ChannelName: channel.Name, Status: status, Attempts: attempts, ErrorText: failure.Text, RecipientsFailed: failure.RecipientsFailed, RecipientsTotal: failure.RecipientsTotal, Notification: notification, FiredAt: notification.FiredAt, LastAttemptAt: &at})
	return nil
}

func (f *fakeRepository) SentTo(context.Context, int64, int64, time.Time) (*mail.SentTo, error) {
	return nil, nil
}

func (f *fakeRepository) EnabledAlerts(context.Context) ([]Alert, error) {
	return append([]Alert(nil), f.alerts...), f.loadErr
}
func (f *fakeRepository) DeliveryChannels(_ context.Context, ids []int64) ([]DeliveryChannel, error) {
	if f.channels != nil {
		byID := make(map[int64]DeliveryChannel, len(f.channels))
		for _, channel := range f.channels {
			byID[channel.ID] = channel
		}
		channels := make([]DeliveryChannel, 0, len(ids))
		for _, id := range ids {
			if channel, ok := byID[id]; ok {
				channels = append(channels, channel)
			}
		}
		return channels, nil
	}
	channels := make([]DeliveryChannel, len(ids))
	for i, id := range ids {
		channels[i] = DeliveryChannel{ID: id, Kind: ChannelEmail, Enabled: true, Recipients: []string{"owner@example.test"}}
	}
	return channels, nil
}
func (f *fakeRepository) EmailTried(context.Context, int64) error { return nil }
func (f *fakeRepository) ForgetRecipients(context.Context, int64, int64, time.Time) error {
	return nil
}
func (f *fakeRepository) SaveDeliveryState(_ context.Context, id int64, state DeliveryState) error {
	for i := range f.alerts {
		if f.alerts[i].ID == id {
			copied := state
			copied.ChannelIDs = append([]int64(nil), state.ChannelIDs...)
			copied.DeliveredChannelIDs = append([]int64(nil), state.DeliveredChannelIDs...)
			copied.AttemptCounts = make(map[int64]int, len(state.AttemptCounts))
			for channelID, attempts := range state.AttemptCounts {
				copied.AttemptCounts[channelID] = attempts
			}
			f.alerts[i].DeliveryState = &copied
			return nil
		}
	}
	return nil
}
func (f *fakeRepository) MarkFired(_ context.Context, id int64, at time.Time) error {
	f.marked = append(f.marked, id)
	for i := range f.alerts {
		if f.alerts[i].ID == id {
			firedAt := at
			f.alerts[i].LastFiredAt = &firedAt
			f.alerts[i].DeliveryState = nil
		}
	}
	return nil
}

type fakeDeliverer struct {
	calls         int
	failAt        int
	failAll       bool
	channelIDs    []int64
	notifications []Notification
}

type deliveryFailure struct {
	alertID   int64
	channelID int64
	kind      ChannelKind
	err       error
}

func (f *fakeDeliverer) Deliver(_ context.Context, channel DeliveryChannel, notification Notification) error {
	f.calls++
	f.channelIDs = append(f.channelIDs, channel.ID)
	if f.failAll || f.failAt == f.calls {
		return context.DeadlineExceeded
	}
	f.notifications = append(f.notifications, notification)
	return nil
}

type staticRegistry struct{ site sites.Site }

func (r staticRegistry) ByPublicID(id string) (sites.Site, bool) {
	return r.site, id == r.site.PublicID
}
func (r staticRegistry) Site(id int32) (sites.Site, bool) { return r.site, id == r.site.ID }
func (r staticRegistry) All() []sites.Site {
	if r.site.ID == 0 {
		return nil
	}
	return []sites.Site{r.site}
}

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return location
}
