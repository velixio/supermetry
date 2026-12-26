package alerts

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"time"

	"supermetry/internal/localday"
	"supermetry/internal/platform/mail"
	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
)

const (
	jobInterval         = 5 * time.Minute
	trafficCooldown     = 6 * time.Hour
	maxDeliveryAttempts = 3
	// postponedPause is between two runs while emails wait.
	postponedPause = 15 * time.Second
)

// deliveryLimits keep a slow or silent receiver from holding up the other alerts.
// What a run has no time for stays open and uses up no attempt.
type deliveryLimits struct {
	// email is for all emails of one run together.
	email mail.Allowance
	// owner is for the emails to the owners of issues. These are tried only once, so
	// the other emails must not use up their time.
	owner mail.Allowance
	// wait is after how long an email that has to wait is given up, when the mail
	// server was tried and silent for all of that time. The alert sends nothing new
	// until then.
	wait time.Duration
	// others is for the other channels of one notification: after it no further one
	// starts. Each of them has a limit of its own.
	others time.Duration
	// save is for one result. It is separate, so that a delivery that used up its
	// time still counts.
	save time.Duration
}

var defaultDeliveryLimits = deliveryLimits{
	email:  mail.Allowance{Start: time.Minute, Each: time.Minute},
	owner:  mail.Allowance{Start: time.Minute, Each: 10 * time.Second},
	wait:   time.Hour,
	others: 10 * time.Second,
	save:   5 * time.Second,
}

// errNotLoaded means that a run did not begin.
var errNotLoaded = errors.New("load alerts")

// errPostponed means that a channel was not tried in this run.
var errPostponed = errors.New("delivery waits for the next run")

// VisitorDrop has the visitors from From to To, and as Baseline those of the same
// time a week earlier.
type VisitorDrop struct {
	Value, Baseline float64
	From, To        time.Time
	WholeDay        bool // a complete local day, which stays the same until the next
}

// beyondChance reports whether a fall from before to now visitors is too large to be
// chance: (before-now)² > 12.25 × (before+now).
func beyondChance(before, now uint64) bool {
	return beyondChanceTwice(2*before, 2*now)
}

// Doubling both counts keeps half visitors in an even sample's median.
// The inequality becomes (before-now)² > 49 × (before+now) / 2.
func beyondChanceTwice(before, now uint64) bool {
	if now >= before {
		return false
	}
	// 12.25 is 3.5²: with unchanged traffic, a fall of 3.5 standard deviations happens by chance about once in 4,000 comparisons.
	high, low := bits.Mul64(before-now, before-now)
	return high > 0 || low > 49*(before+now)/2
}

// belowMedian compares also with the weeks before, so that one unusual day a week ago does not make
// a normal day look like a drop. Weeks without visitors, or whose visits are gone, do not count.
func (e *Evaluator) belowMedian(ctx context.Context, site sites.Site, drop VisitorDrop, threshold float64) (bool, error) {
	counts := []uint64{uint64(drop.Baseline)}
	for weeks := 2; weeks <= 4; weeks++ {
		count, err := e.metrics.EarlierVisitors(ctx, site, drop, weeks)
		if err != nil {
			return false, err
		}
		if count > 0 {
			counts = append(counts, uint64(count))
		}
	}
	if len(counts) == 1 {
		return true, nil
	}
	slices.Sort(counts)
	twiceMedian := counts[(len(counts)-1)/2] + counts[len(counts)/2]
	twiceNow := 2 * uint64(drop.Value)
	return float64(twiceNow) < float64(twiceMedian)*threshold/100 && beyondChanceTwice(twiceMedian, twiceNow), nil
}

type MetricSource interface {
	EarlierVisitors(context.Context, sites.Site, VisitorDrop, int) (float64, error)
	VisitorDrop(ctx context.Context, site sites.Site, now time.Time) (VisitorDrop, error)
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
	// EmailTried puts the alert behind the others in the next run.
	EmailTried(ctx context.Context, alertID int64) error
	// ForgetRecipients removes who has the email of a finished delivery.
	ForgetRecipients(ctx context.Context, alertID, channelID int64, firedAt time.Time) error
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
	limits     deliveryLimits
	// emails and ownerEmails are about the current run.
	emails, ownerEmails mail.Allowance
	postponed           bool
	silence             *mail.Silence // of the mail server, over all runs
	// evaluateAt is set while the job runs more often than usual, because emails
	// wait. Until then a run only delivers what is pending.
	evaluateAt time.Time
	pause      time.Duration // the last one that nextRun asked for
	retry      time.Duration // the last one after an error
}

func NewEvaluator(repository Repository, metrics MetricSource, registry sites.Registry, active ActiveVisitorSource, deliverer Deliverer, now func() time.Time, failures ...DeliveryFailureFunc) *Evaluator {
	if now == nil {
		now = time.Now
	}
	var onFailure DeliveryFailureFunc
	if len(failures) > 0 {
		onFailure = failures[0]
	}
	return &Evaluator{silence: mail.NewSilence(now), emails: defaultDeliveryLimits.email, ownerEmails: defaultDeliveryLimits.owner, repository: repository, metrics: metrics, sites: registry, active: active, deliverer: deliverer, now: now, onFailure: onFailure, limits: defaultDeliveryLimits}
}

// startRun reports whether this run evaluates alerts, or only delivers what waits.
func (e *Evaluator) startRun(now time.Time) (evaluates bool) {
	e.emails, e.ownerEmails, e.postponed = e.limits.email, e.limits.owner, false
	e.emails.Silence = e.silence
	if left := e.evaluateAt.Sub(now); left > 0 {
		// Leave the evaluation its time.
		e.emails.Start = min(e.emails.Start, left)
		return false
	}
	e.evaluateAt = time.Time{}
	return true
}

// nextRun has the job run again soon while emails wait, and in time for the next
// evaluation. started is when this run began and err its error. A run that could not
// even load the alerts is an error like any other, with growing pauses.
func (e *Evaluator) nextRun(started time.Time, every time.Duration, err error) error {
	if errors.Is(err, errNotLoaded) {
		return err
	}
	if e.evaluateAt.IsZero() {
		if !e.postponed {
			if err == nil {
				e.retry = 0
				return nil
			}
			// One alert with a steady error must not make the others wait longer
			// than usual.
			e.retry = min(max(2*e.retry, time.Second), every)
			e.pause = e.retry
			return scheduler.Again(e.retry, err)
		}
		e.evaluateAt = started.Add(every)
	}
	e.pause = e.evaluateAt.Sub(e.now())
	if e.postponed || err != nil {
		e.pause = min(e.pause, postponedPause)
	}
	return scheduler.Again(e.pause, err)
}

// save stores a result, also when the time for the delivery is over or the server
// is being stopped.
func (e *Evaluator) save(ctx context.Context, store func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.limits.save)
	defer cancel()
	return store(ctx)
}

func (e *Evaluator) Job() scheduler.Job {
	return scheduler.Job{Name: "alerts", Every: jobInterval, Run: func(ctx context.Context) error {
		started := e.now()
		return e.nextRun(started, jobInterval, e.Run(ctx))
	}}
}

func (e *Evaluator) Run(ctx context.Context) error {
	alertRules, err := e.repository.EnabledAlerts(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errNotLoaded, err)
	}
	now := e.now()
	evaluates := e.startRun(now)
	var runErr error
	for _, alert := range alertRules {
		if !evaluates && alert.DeliveryState == nil {
			continue
		}
		if err := e.evaluate(ctx, alert, now); err != nil && !errors.Is(err, errPostponed) {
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
		var drop VisitorDrop
		drop, err = e.metrics.VisitorDrop(ctx, site, now)
		if err != nil || drop.WholeDay && firedOnLocalDay(alert.LastFiredAt, now.In(site.TZ), site.TZ) {
			return err
		}
		from, to, value = drop.From, drop.To, drop.Value
		fire = value < drop.Baseline*alert.Threshold/100 && beyondChance(uint64(drop.Baseline), uint64(value))
		// No visitors at all are an outage, also on a site whose earlier weeks had only a few.
		if fire && value > 0 {
			fire, err = e.belowMedian(ctx, site, drop, alert.Threshold)
		}
	case AlertGoalReached:
		if alert.GoalID == nil {
			return errors.New("goal alert has no goal")
		}
		localNow := now.In(site.TZ)
		from = localday.Start(localNow, site.TZ)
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
	state, err := e.commit(ctx, alert, notification, persisted, key)
	if err != nil || state == nil {
		return err
	}
	return e.deliver(ctx, alert.ID, *state)
}

// commit stores what is to be delivered. It returns nil when nothing is.
func (e *Evaluator) commit(ctx context.Context, alert Alert, notification Notification, persisted func() error, key string) (*DeliveryState, error) {
	ctx, cancel := context.WithTimeout(ctx, ruleEvalTimeout)
	defer cancel()
	now := notification.FiredAt
	channels, err := e.repository.DeliveryChannels(ctx, alert.ChannelIDs)
	if err != nil {
		return nil, err
	}
	if len(channels) != len(alert.ChannelIDs) {
		return nil, errors.New("one or more notification channels are unavailable")
	}
	if key != "" && notification.Rule != nil {
		rule := *notification.Rule
		rule.Key = key
		notification.Rule = &rule
	}
	channels, err = e.resolveReceivers(ctx, alert.ID, notification, channels)
	if err != nil {
		return nil, err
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
				return nil, errors.New("rule dedup store is unavailable")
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
				return nil, err
			}
		}
		return nil, e.repository.MarkFired(ctx, alert.ID, now)
	}
	state := DeliveryState{Notification: notification, ChannelIDs: enabledChannelIDs}
	if key != "" {
		if e.rules == nil {
			return nil, errors.New("rule repository is unavailable")
		}
		if err := e.rules.SaveDeliveryStateWithKey(ctx, alert.ID, state, key, now); err != nil {
			if errors.Is(err, ErrAlreadyFired) {
				return nil, nil
			}
			return nil, err
		}
	}
	for _, channel := range channels {
		if channel.Enabled {
			if err := e.repository.RecordDelivery(ctx, alert.ID, channel, notification, 0, DeliveryPending, DeliveryFailure{}, now); err != nil {
				return nil, err
			}
		}
	}
	if key == "" {
		if err := e.repository.SaveDeliveryState(ctx, alert.ID, state); err != nil {
			return nil, err
		}
	}
	if persisted != nil {
		if err := persisted(); err != nil {
			return nil, err
		}
	}
	return &state, nil
}

func (e *Evaluator) deliver(ctx context.Context, alertID int64, state DeliveryState) error {
	loadCtx, cancel := context.WithTimeout(ctx, ruleEvalTimeout)
	channels, err := e.repository.DeliveryChannels(loadCtx, state.ChannelIDs)
	cancel()
	if err != nil {
		return err
	}
	record := func(channel DeliveryChannel, attempts int, status DeliveryStatus, failure DeliveryFailure) error {
		return e.save(ctx, func(ctx context.Context) error {
			return e.repository.RecordDelivery(ctx, alertID, channel, state.Notification, attempts, status, failure, e.now())
		})
	}
	saveState := func() error {
		return e.save(ctx, func(ctx context.Context) error { return e.repository.SaveDeliveryState(ctx, alertID, state) })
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
	var othersSpent time.Duration
	postponed, emailTried := false, false
	for _, channelID := range state.ChannelIDs {
		if delivered[channelID] {
			continue
		}
		channel, exists := channelsByID[channelID]
		if !exists {
			attempts := state.AttemptCounts[channelID]
			if err := record(DeliveryChannel{ID: channelID, Kind: ChannelWebhook, Name: "Deleted channel"}, attempts, DeliveryFailed, DeliveryFailure{Text: "delivery channel was deleted"}); err != nil {
				return errors.Join(deliveryErr, err)
			}
			if e.onFailure != nil {
				e.onFailure(alertID, channelID, "", errors.New("delivery channel was deleted; dropping pending delivery"))
			}
			state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channelID)
			delivered[channelID] = true
			if err := saveState(); err != nil {
				return errors.Join(deliveryErr, err)
			}
			continue
		}
		if channel.Enabled {
			email := channel.Kind == ChannelEmail
			if email && e.emails.Waits() && e.silence.Lasts(e.limits.wait) && e.now().Sub(state.Notification.FiredAt) >= e.limits.wait {
				sent, err := e.repository.SentTo(ctx, alertID, channel.ID, state.Notification.FiredAt)
				if err != nil {
					return errors.Join(deliveryErr, err)
				}
				failure := describeFailure(channel, mail.Unsent(channel.Recipients, sent, fmt.Errorf("given up after %s, because the mail server does not answer", waitText(e.limits.wait))))
				if err := record(channel, state.AttemptCounts[channel.ID], DeliveryFailed, failure); err != nil {
					return errors.Join(deliveryErr, err)
				}
				if e.onFailure != nil {
					e.onFailure(alertID, channel.ID, channel.Kind, errors.New(failure.Text))
				}
				state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channel.ID)
				delivered[channel.ID] = true
				if err := saveState(); err != nil {
					return errors.Join(deliveryErr, err)
				}
				continue
			}
			if email && e.emails.Waits() || !email && othersSpent >= e.limits.others {
				postponed, e.postponed = true, true
				continue
			}
			if email {
				if state.AttemptCounts[channel.ID] == 0 {
					// The server can have stopped between saving the alert and this
					// row, which remembers who has the email.
					if err := record(channel, 0, DeliveryPending, DeliveryFailure{}); err != nil {
						return errors.Join(deliveryErr, err)
					}
				}
				if !emailTried {
					emailTried = true
					if err := e.repository.EmailTried(ctx, alertID); err != nil {
						return errors.Join(deliveryErr, err)
					}
				}
				channel.Allowance = &e.emails
				channel.SentTo, err = e.repository.SentTo(ctx, alertID, channel.ID, state.Notification.FiredAt)
				if err != nil {
					return errors.Join(deliveryErr, err)
				}
			}
			started := time.Now()
			err := e.deliverer.Deliver(ctx, channel, state.Notification)
			if !email {
				othersSpent += time.Since(started)
			}
			if err != nil && ctx.Err() != nil {
				return errors.Join(deliveryErr, ctx.Err()) // the server stops: this attempt does not count
			}
			if mail.GotOn(err) {
				postponed, e.postponed = true, true
				continue
			}
			state.AttemptCounts[channel.ID]++
			if err != nil {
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
				if recordErr := record(channel, state.AttemptCounts[channel.ID], status, describeFailure(channel, reportedErr)); recordErr != nil {
					return errors.Join(deliveryErr, recordErr)
				}
				deliveryErr = errors.Join(deliveryErr, fmt.Errorf("deliver channel %d: %w", channel.ID, err))
				if err := saveState(); err != nil {
					return errors.Join(deliveryErr, err)
				}
				continue
			}
			if err := record(channel, state.AttemptCounts[channel.ID], DeliverySucceeded, DeliveryFailure{}); err != nil {
				return errors.Join(deliveryErr, err)
			}
		} else {
			if err := record(channel, state.AttemptCounts[channel.ID], DeliveryFailed, DeliveryFailure{Text: "delivery channel is disabled"}); err != nil {
				return errors.Join(deliveryErr, err)
			}
		}
		state.DeliveredChannelIDs = append(state.DeliveredChannelIDs, channel.ID)
		delivered[channel.ID] = true
		if err := saveState(); err != nil {
			return errors.Join(deliveryErr, err)
		}
		if channel.Enabled && channel.Kind == ChannelEmail {
			if err := e.save(ctx, func(ctx context.Context) error {
				return e.repository.ForgetRecipients(ctx, alertID, channel.ID, state.Notification.FiredAt)
			}); err != nil {
				deliveryErr = errors.Join(deliveryErr, err)
			}
		}
	}
	for _, channelID := range state.ChannelIDs {
		if !delivered[channelID] {
			if deliveryErr == nil && postponed {
				return errPostponed
			}
			return deliveryErr
		}
	}
	return errors.Join(deliveryErr, e.save(ctx, func(ctx context.Context) error {
		return e.repository.MarkFired(ctx, alertID, state.Notification.FiredAt)
	}))
}

func waitText(d time.Duration) string {
	if d == time.Hour {
		return "1 hour"
	}
	return d.String()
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
