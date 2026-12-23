package alerts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"supermetry/internal/platform/mail"
	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
)

const (
	jobInterval         = 5 * time.Minute
	trafficCooldown     = 6 * time.Hour
	maxDeliveryAttempts = 3
)

type MetricSource interface {
	Visitors(context.Context, sites.Site, time.Time, time.Time) (float64, error)
	Conversions(context.Context, sites.Site, int64, time.Time, time.Time) (float64, error)
}

type Repository interface {
	EnabledAlerts(context.Context) ([]Alert, error)
	DeliveryChannels(context.Context, []int64) ([]DeliveryChannel, error)
	SaveDeliveryState(context.Context, int64, DeliveryState) error
	MarkFired(context.Context, int64, time.Time) error
	RecordDelivery(context.Context, int64, DeliveryChannel, Notification, int, DeliveryStatus, DeliveryFailure, time.Time) error
	// SentTo returns who already has the email of a recorded delivery.
	SentTo(ctx context.Context, alertID, channelID int64, firedAt time.Time) (*mail.SentTo, error)
}

type Deliverer interface {
	Deliver(context.Context, DeliveryChannel, Notification) error
}

// ActiveVisitorSource is the in-memory session store. traffic_spike counts
// only visitors seen by this process, so with several instances behind a load
// balancer each instance sees a share of the traffic (until a shared Redis
// session store exists).
type ActiveVisitorSource interface {
	ActiveSince(siteID int32, since time.Time) (visitors int, topPaths []int32)
}

type DeliveryFailureFunc func(alertID, channelID int64, kind ChannelKind, err error)

type Evaluator struct {
	repository Repository
	metrics    MetricSource
	sites      sites.Registry
	active     ActiveVisitorSource
	deliverer  Deliverer
	now        func() time.Time
	onFailure  DeliveryFailureFunc
	app        AppSource
	appDedup   AppDedup
	rules      RuleRepository
}

func NewEvaluator(repository Repository, metrics MetricSource, registry sites.Registry, active ActiveVisitorSource, deliverer Deliverer, now func() time.Time, failures ...DeliveryFailureFunc) *Evaluator {
	if now == nil {
		now = time.Now
	}
	var onFailure DeliveryFailureFunc
	if len(failures) > 0 {
		onFailure = failures[0]
	}
	return &Evaluator{repository: repository, metrics: metrics, sites: registry, active: active, deliverer: deliverer, now: now, onFailure: onFailure}
}

func (e *Evaluator) Job() scheduler.Job {
	return scheduler.Job{Name: "alerts", Every: jobInterval, Run: e.Run}
}

func (e *Evaluator) Run(ctx context.Context) error {
	alertRules, err := e.repository.EnabledAlerts(ctx)
	if err != nil {
		return fmt.Errorf("load enabled alerts: %w", err)
	}
	now := e.now()
	var runErr error
	for _, alert := range alertRules {
		if err := e.evaluate(ctx, alert, now); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("evaluate alert %d: %w", alert.ID, err))
		}
	}
	return runErr
}

func (e *Evaluator) evaluate(ctx context.Context, alert Alert, now time.Time) error {
	if alert.DeliveryState != nil {
		return e.deliver(ctx, alert.ID, *alert.DeliveryState)
	}
	site, ok := e.sites.Site(alert.SiteID)
	if !ok || site.TZ == nil {
		return fmt.Errorf("site %d is unavailable", alert.SiteID)
	}
	if alert.Kind.IsApp() {
		return e.evaluateApp(ctx, alert, site, now)
	}
	var from, to time.Time
	var value float64
	var fire bool
	var err error
	switch alert.Kind {
	case AlertTrafficSpike:
		if withinCooldown(alert.LastFiredAt, now, trafficCooldown) {
			return nil
		}
		from, to = now.Add(-time.Hour), now
		if e.active == nil {
			return errors.New("active visitor store is unavailable")
		}
		visitors, _ := e.active.ActiveSince(site.ID, from)
		value = float64(visitors)
		fire = value >= alert.Threshold
	case AlertTrafficDrop:
		if withinCooldown(alert.LastFiredAt, now, trafficCooldown) {
			return nil
		}
		from, to = now.Add(-24*time.Hour), now
		value, err = e.metrics.Visitors(ctx, site, from, to)
		if err == nil {
			var baseline float64
			baseline, err = e.metrics.Visitors(ctx, site, now.Add(-8*24*time.Hour), now.Add(-7*24*time.Hour))
			fire = baseline > 0 && value < baseline*alert.Threshold/100
		}
	case AlertGoalReached:
		if alert.GoalID == nil {
			return errors.New("goal alert has no goal")
		}
		localNow := now.In(site.TZ)
		from = time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, site.TZ)
		to = now
		if firedOnLocalDay(alert.LastFiredAt, localNow, site.TZ) {
			return nil
		}
		value, err = e.metrics.Conversions(ctx, site, *alert.GoalID, from, to)
		fire = value >= alert.Threshold
	default:
		return fmt.Errorf("unknown kind %q", alert.Kind)
	}
	if err != nil {
		return err
	}
	if !fire {
		return nil
	}
	notification := Notification{AlertID: alert.ID, SiteID: alert.SiteID, Kind: alert.Kind, Value: value, Threshold: alert.Threshold, From: from, To: to, FiredAt: now}
	return e.fire(ctx, alert, notification, nil)
}

// fire records and delivers one notification to the alert's channels. persisted
// runs once the delivery is durable (its state saved, or the evaluation
// consumed because no channel is enabled); legacy app alerts record their dedup
// key there, so a crash in between re-fires instead of losing the notification.
func (e *Evaluator) fire(ctx context.Context, alert Alert, notification Notification, persisted func() error) error {
	return e.fireWithKey(ctx, alert, notification, persisted, "")
}

// fireWithKey is fire with an optional atomic dedup key. With a key, the key
// and the delivery state are committed in one transaction by the rule
// repository, so a crash can neither lose the notification (key without state)
// nor repeat it (state without key). An already-recorded key is a no-op.
func (e *Evaluator) fireWithKey(ctx context.Context, alert Alert, notification Notification, persisted func() error, key string) error {
	now := notification.FiredAt
	channels, err := e.repository.DeliveryChannels(ctx, alert.ChannelIDs)
	if err != nil {
		return err
	}
	if len(channels) != len(alert.ChannelIDs) {
		return errors.New("one or more notification channels are unavailable")
	}
	if key != "" && notification.Rule != nil {
		rule := *notification.Rule
		rule.Key = key
		notification.Rule = &rule
	}
	channels, err = e.resolveReceivers(ctx, alert.ID, notification, channels)
	if err != nil {
		return err
	}
	enabledChannelIDs := make([]int64, 0, len(channels))
	for _, channel := range channels {
		if channel.Enabled {
			enabledChannelIDs = append(enabledChannelIDs, channel.ID)
		}
	}
	if len(enabledChannelIDs) == 0 {
		if key != "" {
			if e.appDedup == nil {
				return errors.New("rule dedup store is unavailable")
			}
			// The key is committed without a delivery: mark it, so a later
			// "resolved" for this notice is not sent.
			persisted = func() error {
				if err := e.appDedup.RecordAppFired(ctx, alert.ID, key, now); err != nil {
					return err
				}
				return e.appDedup.RecordAppFired(ctx, alert.ID, suppressedKeyPrefix+key, now)
			}
		}
		if persisted != nil {
			if err := persisted(); err != nil {
				return err
			}
		}
		return e.repository.MarkFired(ctx, alert.ID, now)
	}
	state := DeliveryState{Notification: notification, ChannelIDs: enabledChannelIDs}
	if key != "" {
		if e.rules == nil {
			return errors.New("rule repository is unavailable")
		}
		if err := e.rules.SaveDeliveryStateWithKey(ctx, alert.ID, state, key, now); err != nil {
			if errors.Is(err, ErrAlreadyFired) {
				return nil
			}
			return err
		}
	}
	for _, channel := range channels {
		if channel.Enabled {
			if err := e.repository.RecordDelivery(ctx, alert.ID, channel, notification, 0, DeliveryPending, DeliveryFailure{}, now); err != nil {
				return err
			}
		}
	}
	if key == "" {
		if err := e.repository.SaveDeliveryState(ctx, alert.ID, state); err != nil {
			return err
		}
	}
	if persisted != nil {
		if err := persisted(); err != nil {
			return err
		}
	}
	return e.deliver(ctx, alert.ID, state)
}

func (e *Evaluator) deliver(ctx context.Context, alertID int64, state DeliveryState) error {
	channels, err := e.repository.DeliveryChannels(ctx, state.ChannelIDs)
	if err != nil {
		return err
	}
	channelsByID := make(map[int64]DeliveryChannel, len(channels))
	for _, channel := range channels {
		channelsByID[channel.ID] = channel
	}
	delivered := make(map[int64]bool, len(state.DeliveredChannelIDs))
	for _, channelID := range state.DeliveredChannelIDs {
		delivered[channelID] = true
	}
	if state.AttemptCounts == nil {
		state.AttemptCounts = make(map[int64]int)
	}
	var deliveryErr error
	for _, channelID := range state.ChannelIDs {
		if delivered[channelID] {
			continue
		}
		channel, exists := channelsByID[channelID]
		if !exists {
			attempts := state.AttemptCounts[channelID]
			if err := e.repository.RecordDelivery(ctx, alertID, DeliveryChannel{ID: channelID, Kind: ChannelWebhook, Name: "Deleted channel"}, state.Notification, attempts, DeliveryFailed, DeliveryFailure{Text: "delivery channel was deleted"}, e.now()); err != nil {
				return errors.Join(deliveryErr, err)
			}
			if e.onFailure != nil {
				e.onFailure(alertID, channelID, "", errors.New("delivery channel was deleted; dropping pending delivery"))
			}
			state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channelID)
			delivered[channelID] = true
			if err := e.repository.SaveDeliveryState(ctx, alertID, state); err != nil {
				return errors.Join(deliveryErr, err)
			}
			continue
		}
		if channel.Enabled {
			if channel.Kind == ChannelEmail {
				channel.SentTo, err = e.repository.SentTo(ctx, alertID, channel.ID, state.Notification.FiredAt)
				if err != nil {
					return errors.Join(deliveryErr, err)
				}
			}
			state.AttemptCounts[channel.ID]++
			if err := e.deliverer.Deliver(ctx, channel, state.Notification); err != nil {
				reportedErr := err
				status := DeliveryPending
				if IsPermanentDelivery(err) {
					reportedErr = fmt.Errorf("permanently failed: %w", err)
					status = DeliveryFailed
					state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channel.ID)
					delivered[channel.ID] = true
				} else if state.AttemptCounts[channel.ID] >= maxDeliveryAttempts {
					reportedErr = fmt.Errorf("permanently failed after %d attempts: %w", state.AttemptCounts[channel.ID], err)
					status = DeliveryFailed
					state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channel.ID)
					delivered[channel.ID] = true
				}
				if e.onFailure != nil { // logs it
					e.onFailure(alertID, channel.ID, channel.Kind, errors.New(scrubDeliveryError(channel, reportedErr.Error())))
				}
				if recordErr := e.repository.RecordDelivery(ctx, alertID, channel, state.Notification, state.AttemptCounts[channel.ID], status, describeFailure(channel, reportedErr), e.now()); recordErr != nil {
					return errors.Join(deliveryErr, recordErr)
				}
				deliveryErr = errors.Join(deliveryErr, fmt.Errorf("deliver channel %d: %w", channel.ID, err))
				if err := e.repository.SaveDeliveryState(ctx, alertID, state); err != nil {
					return errors.Join(deliveryErr, err)
				}
				continue
			}
			if err := e.repository.RecordDelivery(ctx, alertID, channel, state.Notification, state.AttemptCounts[channel.ID], DeliverySucceeded, DeliveryFailure{}, e.now()); err != nil {
				return errors.Join(deliveryErr, err)
			}
		} else {
			if err := e.repository.RecordDelivery(ctx, alertID, channel, state.Notification, state.AttemptCounts[channel.ID], DeliveryFailed, DeliveryFailure{Text: "delivery channel is disabled"}, e.now()); err != nil {
				return errors.Join(deliveryErr, err)
			}
		}
		state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channel.ID)
		delivered[channel.ID] = true
		if err := e.repository.SaveDeliveryState(ctx, alertID, state); err != nil {
			return errors.Join(deliveryErr, err)
		}
	}
	for _, channelID := range state.ChannelIDs {
		if !delivered[channelID] {
			return deliveryErr
		}
	}
	return errors.Join(deliveryErr, e.repository.MarkFired(ctx, alertID, state.Notification.FiredAt))
}

func withinCooldown(last *time.Time, now time.Time, cooldown time.Duration) bool {
	return last != nil && now.Sub(*last) < cooldown
}

func firedOnLocalDay(last *time.Time, now time.Time, location *time.Location) bool {
	if last == nil {
		return false
	}
	local := last.In(location)
	return local.Year() == now.Year() && local.YearDay() == now.YearDay()
}
