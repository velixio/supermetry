package alerts

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf16"

	"supermetry/internal/safehttp"
)

const (
	webhookTimeout  = 5 * time.Second
	webhookAttempts = 3

	// WebhookSignatureTolerance is the maximum request age receivers should
	// accept. Parse X-Supermetry-Timestamp as Unix seconds, reject timestamps
	// outside this tolerance, and verify X-Supermetry-Signature as the HMAC-SHA256
	// of "timestamp.body" using the exact request body bytes.
	WebhookSignatureTolerance = 5 * time.Minute
)

type Resolver = safehttp.Resolver

type DialContextFunc = safehttp.DialContextFunc

type WebhookOptions struct {
	AllowPrivate bool
	Resolver     Resolver
	DialContext  DialContextFunc
	Sleep        func(context.Context, time.Duration) error
	OnFailure    func(error)
}

type WebhookClient struct {
	client    *http.Client
	sleep     func(context.Context, time.Duration) error
	onFailure func(error)
}

func NewWebhookClient(options WebhookOptions) *WebhookClient {
	resolver := options.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	baseDial := options.DialContext
	if baseDial == nil {
		dialer := &net.Dialer{Timeout: webhookTimeout}
		baseDial = dialer.DialContext
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           safehttp.GuardedDial(resolver, baseDial, options.AllowPrivate),
		TLSHandshakeTimeout:   webhookTimeout,
		ResponseHeaderTimeout: webhookTimeout,
	}
	sleep := options.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	return &WebhookClient{
		client: &http.Client{
			Timeout:       webhookTimeout,
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: sleep, onFailure: options.OnFailure,
	}
}

func (c *WebhookClient) Send(ctx context.Context, kind ChannelKind, rawURL, secret string, notification Notification) error {
	return c.SendRendered(ctx, kind, rawURL, secret, notification, notificationText(notification))
}

func (c *WebhookClient) SendRendered(ctx context.Context, kind ChannelKind, rawURL, secret string, notification Notification, message string) error {
	return c.sendRendered(ctx, kind, rawURL, secret, notification, message, messageStyle{})
}

func (c *WebhookClient) sendRendered(ctx context.Context, kind ChannelKind, rawURL, secret string, notification Notification, message string, style messageStyle) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return errors.New("invalid webhook URL")
	}
	body, err := webhookBodyRendered(kind, notification, message, style)
	if err != nil {
		return err
	}
	return c.post(ctx, kind, rawURL, secret, body)
}

// SendJSON posts a caller-built JSON body to a webhook channel, signed like
// an alert webhook. Slack and Discord channels get the plain text message.
func (c *WebhookClient) SendJSON(ctx context.Context, kind ChannelKind, rawURL, secret string, payload any, message string) error {
	var body []byte
	var err error
	if kind == ChannelWebhook {
		body, err = json.Marshal(payload)
	} else {
		body, err = webhookBodyRendered(kind, Notification{}, escapeTemplateValue(kind, withoutBidi(message)), messageStyle{})
	}
	if err != nil {
		return err
	}
	return c.post(ctx, kind, rawURL, secret, body)
}

func (c *WebhookClient) post(ctx context.Context, kind ChannelKind, rawURL, secret string, body []byte) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return errors.New("invalid webhook URL")
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	var lastErr error
	for attempt := 0; attempt < webhookAttempts; attempt++ {
		request, requestErr := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
		if requestErr != nil {
			return errors.New("build webhook request")
		}
		request.Header.Set("Content-Type", "application/json")
		if kind == ChannelWebhook && secret != "" {
			request.Header.Set("X-Supermetry-Timestamp", timestamp)
			request.Header.Set("X-Supermetry-Signature", signWebhook(secret, timestamp, body))
		}
		response, requestErr := c.client.Do(request)
		if requestErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				return nil
			}
			lastErr = fmt.Errorf("webhook delivery returned status %d", response.StatusCode)
		} else if ctx.Err() != nil {
			return ctx.Err()
		} else {
			lastErr = errors.New("webhook request failed")
		}
		if attempt+1 < webhookAttempts {
			if err := c.sleep(ctx, time.Duration(1<<attempt)*100*time.Millisecond); err != nil {
				return err
			}
		}
	}
	if c.onFailure != nil {
		c.onFailure(lastErr)
	}
	return lastErr
}

type webhookPayload struct {
	Alert     AlertKind `json:"alert"`
	Site      int32     `json:"site"`
	Value     float64   `json:"value"`
	Threshold float64   `json:"threshold"`
	FiredAt   time.Time `json:"fired_at"`
	Message   string    `json:"message"`
	Test      bool      `json:"test,omitempty"`
	*webhookRule
}

// webhookRule is what metric and cron monitor rules add to the payload.
type webhookRule struct {
	Rule struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"rule"`
	Status   string          `json:"status"`
	Severity string          `json:"severity,omitempty"`
	Project  string          `json:"project"`
	Release  string          `json:"release,omitempty"`
	Link     string          `json:"link,omitempty"`
	Metric   *webhookMetric  `json:"metric,omitempty"`
	Monitor  *webhookMonitor `json:"monitor,omitempty"`
}

type webhookMetric struct {
	Name         string `json:"name"`
	Transaction  string `json:"transaction,omitempty"`
	Op           string `json:"op"`
	ChangeWindow string `json:"change_window,omitempty"`
}

type webhookMonitor struct {
	Slug        string `json:"slug"`
	Environment string `json:"environment"`
	Status      string `json:"status"`
}

func newWebhookRule(n Notification) *webhookRule {
	if n.Kind != AlertRule || n.Rule == nil || n.App == nil {
		return nil
	}
	out := &webhookRule{Status: n.Rule.Status, Severity: n.Rule.Severity, Project: n.App.AppName, Release: n.App.Release, Link: n.App.Link}
	out.Rule.ID, out.Rule.Name = n.Rule.ID, n.Rule.Name
	switch {
	case n.App.MonitorSlug != "":
		out.Monitor = &webhookMonitor{Slug: n.App.MonitorSlug, Environment: n.App.MonitorEnvironment, Status: n.App.MonitorStatus}
	case n.App.Metric != "":
		out.Metric = &webhookMetric{Name: n.App.Metric, Transaction: n.App.Transaction, Op: n.App.Op, ChangeWindow: n.App.ChangeWindow}
	}
	return out
}

// messageStyle is what a customized template may do in a chat message. The zero
// value is for text that Supermetry wrote: no formatting and no link previews.
type messageStyle struct {
	customized bool
	mentions   discordMentions // Discord
}

type slackMessage struct {
	Text   string `json:"text"`
	Mrkdwn bool   `json:"mrkdwn"`
	// Slack shows link previews unless both are false.
	UnfurlLinks *bool `json:"unfurl_links,omitempty"`
	UnfurlMedia *bool `json:"unfurl_media,omitempty"`
}

type discordMessage struct {
	Content         string          `json:"content"`
	AllowedMentions discordMentions `json:"allowed_mentions"`
	Flags           int             `json:"flags,omitempty"`
}

const (
	// discordMessageMax is the longest message Discord takes; it refuses a longer one.
	discordMessageMax = 2000
	// discordSuppressEmbeds is the message flag that hides link previews.
	discordSuppressEmbeds = 1 << 2
)

// clipDiscord shortens a message to Discord's limit. Discord does not say how it
// counts characters outside the basic plane, so they count as two.
func clipDiscord(text string) string {
	units, cut := 0, 0 // cut is a byte
	for i, r := range text {
		if units < discordMessageMax {
			cut = i // the text before it and an ellipsis fit
		}
		if units += utf16.RuneLen(r); units > discordMessageMax {
			return clipBefore(ChannelDiscord, text, cut)
		}
	}
	return text
}

// discordMentions is Discord's allowed_mentions object: who a message may
// notify. The zero value notifies nobody.
type discordMentions struct {
	Parse []string `json:"parse"`
	Users []string `json:"users,omitempty"`
	Roles []string `json:"roles,omitempty"`
}

func (m discordMentions) MarshalJSON() ([]byte, error) {
	type plain discordMentions
	if m.Parse == nil {
		m.Parse = []string{} // null would mean "use the defaults"
	}
	return json.Marshal(plain(m))
}

var discordMentionPattern = regexp.MustCompile(`@everyone|@here|<@(!|&)?([0-9]{1,20})>`)

// templateMentions lists the mentions written in a message template itself, so
// that a customized template keeps notifying the people it names. Discord
// takes at most 100 users and 100 roles.
func templateMentions(source string) discordMentions {
	var m discordMentions
	add := func(list *[]string, value string) {
		if len(*list) < 100 && !slices.Contains(*list, value) {
			*list = append(*list, value)
		}
	}
	for _, match := range discordMentionPattern.FindAllStringSubmatch(source, -1) {
		switch {
		case match[2] == "":
			add(&m.Parse, "everyone") // covers @here as well
		case match[1] == "&":
			add(&m.Roles, match[2])
		default:
			add(&m.Users, match[2])
		}
	}
	return m
}

func webhookBody(kind ChannelKind, notification Notification) ([]byte, error) {
	return webhookBodyRendered(kind, notification, notificationText(notification), messageStyle{})
}

func webhookBodyRendered(kind ChannelKind, notification Notification, message string, style messageStyle) ([]byte, error) {
	switch kind {
	case ChannelWebhook:
		if body, ok := ruleIssueWebhookBody(notification, message); ok {
			return json.Marshal(body)
		}
		return json.Marshal(webhookPayload{
			Alert: notification.Kind, Site: notification.SiteID, Value: notification.Value,
			Threshold: notification.Threshold, FiredAt: notification.FiredAt, Message: message,
			Test: notification.Test, webhookRule: newWebhookRule(notification),
		})
	case ChannelSlack:
		body := slackMessage{Text: message, Mrkdwn: style.customized}
		if !style.customized {
			body.UnfurlLinks, body.UnfurlMedia = new(bool), new(bool)
		}
		return json.Marshal(body)
	case ChannelDiscord:
		body := discordMessage{Content: clipDiscord(message), AllowedMentions: style.mentions}
		if !style.customized {
			body.Flags = discordSuppressEmbeds
		}
		return json.Marshal(body)
	default:
		return nil, fmt.Errorf("unsupported webhook channel %q", kind)
	}
}

func signWebhook(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func guardedDial(resolver Resolver, dial DialContextFunc, allowPrivate bool) DialContextFunc {
	return safehttp.GuardedDial(resolver, dial, allowPrivate)
}

func blockedAddress(address netip.Addr) bool {
	return safehttp.BlockedAddress(address)
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
