package alerts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"supermetry/internal/platform/mail"
)

// DeliverMessage sends an already written message through a channel without
// the alert template, so other features can reuse the same channel config and
// senders. text is plain text; chat channels get it formatted for their markup.
// subject is used by email only. kind names the source in webhook
// payloads. Failures are generic strings that never contain secrets.
func (d *Dispatcher) DeliverMessage(ctx context.Context, channel DeliveryChannel, kind, subject, text string) error {
	if channel.Unreadable {
		return ErrChannelUnreadable
	}
	subject, text = withoutBidi(subject), withoutBidi(text)
	switch channel.Kind {
	case ChannelEmail:
		if d.mailer == nil || !d.mailer.Enabled() {
			return errors.New("email delivery is disabled")
		}
		if err := mail.SendToAll(ctx, d.mailer, channel.Recipients, channel.SentTo, channel.Allowance, mail.Message{Subject: subject, Text: text}); err != nil {
			return fmt.Errorf("send email: %w", err)
		}
		return nil
	case ChannelWebhook, ChannelSlack, ChannelDiscord:
		if d.webhooks == nil {
			return errors.New("webhook delivery is unavailable")
		}
		return d.webhooks.SendRendered(ctx, channel.Kind, channel.URL, channel.Secret, Notification{Kind: AlertKind(kind), FiredAt: time.Now()}, escapeTemplateValue(channel.Kind, text))
	case ChannelTelegram:
		if d.telegram == nil {
			return errors.New("Telegram delivery is unavailable")
		}
		return d.telegram.SendMessage(ctx, channel.BotToken, channel.ChatID, escapeTemplateValue(channel.Kind, text), false)
	case ChannelPagerDuty:
		return d.DeliverPagerDuty(ctx, channel, PagerDutyMessage{
			Key: messageKey(kind, subject, text, time.Now()), Summary: subject, Severity: "info", Text: text,
		})
	default:
		return fmt.Errorf("unknown channel kind %q", channel.Kind)
	}
}

// DeliverEvent sends a structured event: webhook channels get payload as the
// JSON body (signed like alert webhooks); email, chat and Telegram channels get
// the plain text.
func (d *Dispatcher) DeliverEvent(ctx context.Context, channel DeliveryChannel, kind, subject, text string, payload any) error {
	if channel.Unreadable {
		return ErrChannelUnreadable
	}
	if channel.Kind == ChannelWebhook {
		if d.webhooks == nil {
			return errors.New("webhook delivery is unavailable")
		}
		return d.webhooks.SendJSON(ctx, channel.Kind, channel.URL, channel.Secret, payload, text)
	}
	return d.DeliverMessage(ctx, channel, kind, subject, text)
}

type Dispatcher struct {
	mailer   mail.Sender
	webhooks *WebhookClient
	telegram TelegramSender
	// pagerDutyURL and baseURL are set by SetPagerDuty; the zero values mean
	// the public Events API endpoint of the channel's region and no absolute links.
	pagerDutyURL string
	baseURL      string
}

// SetPagerDuty overrides the Events API endpoint (tests) and sets the public
// base URL used to make links in all messages absolute.
func (d *Dispatcher) SetPagerDuty(endpoint, baseURL string) {
	d.pagerDutyURL, d.baseURL = endpoint, baseURL
}

func NewDispatcher(mailer mail.Sender, webhooks *WebhookClient, telegram TelegramSender) *Dispatcher {
	return &Dispatcher{mailer: mailer, webhooks: webhooks, telegram: telegram}
}

func (d *Dispatcher) Deliver(ctx context.Context, channel DeliveryChannel, notification Notification) error {
	if channel.Unreadable {
		return ErrChannelUnreadable
	}
	notification = withLink(notification, d.baseURL)
	shown := notification
	if notification.Test && channel.Template.Body != "" {
		// The fields of a webhook test have no values for a template of the customer. Its
		// text is filled with the alert that the preview shows.
		shown = withLink(sampleNotification(notification.FiredAt), d.baseURL)
	}
	message, customized, err := renderMessage(channel, shown)
	if err != nil {
		return err
	}
	switch channel.Kind {
	case ChannelEmail:
		if d.mailer == nil || !d.mailer.Enabled() {
			return errors.New("email delivery is disabled")
		}
		if err := mail.SendToAll(ctx, d.mailer, channel.Recipients, channel.SentTo, channel.Allowance, mail.Message{Subject: message.Subject, Text: message.Body}); err != nil {
			return fmt.Errorf("send alert email: %w", err)
		}
		return nil
	case ChannelWebhook, ChannelSlack, ChannelDiscord:
		if d.webhooks == nil {
			return errors.New("webhook delivery is unavailable")
		}
		style := messageStyle{}
		if customized {
			style = messageStyle{customized: true, mentions: templateMentions(channel.Template.Body)}
		}
		return d.webhooks.sendRendered(ctx, channel.Kind, channel.URL, channel.Secret, notification, message.Body, style)
	case ChannelTelegram:
		if d.telegram == nil {
			return errors.New("Telegram delivery is unavailable")
		}
		return d.telegram.SendMessage(ctx, channel.BotToken, channel.ChatID, message.Body, customized)
	case ChannelPagerDuty:
		body, err := BuildPagerDutyEvent(channel.RoutingKey, notification, message.Body, d.baseURL)
		if err != nil {
			return errors.New("encode PagerDuty event")
		}
		return d.sendPagerDuty(ctx, channel.Region, body)
	default:
		return fmt.Errorf("unknown channel kind %q", channel.Kind)
	}
}

func notificationText(notification Notification) string {
	rendered, err := renderDefault(ChannelWebhook, notification)
	if err != nil {
		return fmt.Sprintf("%s alert", notification.Kind)
	}
	return rendered.Body
}
