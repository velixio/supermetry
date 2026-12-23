package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/alerts"
	"supermetry/internal/appissues"
	"supermetry/internal/platform/mail"
	"supermetry/internal/scheduler"
)

// issueWebhookSender sends issue webhook messages through the organisation's
// notification channels, with the same signing and delivery as alerts.
type issueWebhookSender struct {
	channels interface {
		DeliveryChannels(context.Context, []int64) ([]alerts.DeliveryChannel, error)
	}
	dispatcher *alerts.Dispatcher
	history    interface {
		RecordIssueWebhookFailure(context.Context, int32, int64, int, error, time.Time) error
	}
}

// WebhookFailed puts a lost message into the notification history.
func (s issueWebhookSender) WebhookFailed(ctx context.Context, siteID int32, channelID int64, attempts int, cause error, at time.Time) error {
	if s.history == nil {
		return nil
	}
	if text, refused := strings.CutPrefix(cause.Error(), appissues.ErrRefused.Error()+": "); refused {
		cause = errors.New(text) // it says that itself
	}
	return s.history.RecordIssueWebhookFailure(ctx, siteID, channelID, attempts, cause, at)
}

func (s issueWebhookSender) Send(ctx context.Context, channelID int64, m appissues.WebhookMessage) error {
	list, err := s.channels.DeliveryChannels(ctx, []int64{channelID})
	if err != nil {
		slog.Error("read notification channel", "channel_id", channelID, "error", err)
		return alerts.ErrChannelUnreadable
	}
	if len(list) == 0 {
		return nil // the channel was deleted: nothing left to send to
	}
	if !list[0].Enabled {
		return nil
	}
	if list[0].Kind == alerts.ChannelEmail && m.Emails.Waits() {
		return fmt.Errorf("%w: %w", appissues.ErrPostponed, mail.Unsent(list[0].Recipients, m.SentTo, appissues.ErrWaitedTooLong))
	}
	if list[0].Kind == alerts.ChannelPagerDuty {
		event, ok := issuePagerDutyEvent(m)
		if !ok {
			return nil
		}
		err := s.dispatcher.DeliverPagerDuty(ctx, list[0], event)
		if alerts.IsPermanentDelivery(err) {
			return fmt.Errorf("%w: %w", appissues.ErrRefused, err)
		}
		return err
	}
	list[0].SentTo, list[0].Allowance = m.SentTo, m.Emails
	return s.dispatcher.DeliverEvent(ctx, list[0], "issue_"+m.Type, m.Subject, m.Text, m.Payload)
}

// issuePagerDutyEvent makes the events of an issue one incident. What counts is
// the status of the issue now: a message sent again after a failure must neither
// open the incident of a resolved issue nor end that of one that is back. ok is
// false when there is nothing to send.
func issuePagerDutyEvent(m appissues.WebhookMessage) (event alerts.PagerDutyMessage, ok bool) {
	issue := m.Payload.Issue
	event = alerts.PagerDutyMessage{Key: "supermetry-issue-" + strconv.FormatInt(issue.ID, 10)}
	if issue.Status == "resolved" {
		event.Resolve = true
		return event, true
	}
	if m.Type == appissues.WebhookResolved {
		return event, false
	}
	event.Summary, _, _ = strings.Cut(m.Text, "\n") // the lines below have the link
	event.Link = issue.URL
	switch issue.Level {
	case "fatal":
		event.Severity = "critical"
	case "warning":
		event.Severity = "warning"
	case "info", "debug":
		event.Severity = "info"
	default:
		event.Severity = "error"
	}
	return event, true
}

// issueWebhookJob drains the issue webhook outbox every 15 seconds.
func issueWebhookJob(svc *appissues.Service, sender appissues.WebhookSender, baseURL string) scheduler.Job {
	return scheduler.Job{Name: "app-issue-webhooks", Every: 15 * time.Second, Run: func(ctx context.Context) error {
		err := svc.DeliverWebhooks(ctx, sender, baseURL)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}}
}
