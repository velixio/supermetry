package alerts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Service regions of PagerDuty. An account belongs to one of them.
const (
	PagerDutyUS = "us"
	PagerDutyEU = "eu"
)

// pagerDutyEndpoints has the Events API v2 endpoint of each region. The list is
// fixed: a channel names a region, never an address.
var pagerDutyEndpoints = map[string]string{
	PagerDutyUS: "https://events.pagerduty.com/v2/enqueue",
	PagerDutyEU: "https://events.eu.pagerduty.com/v2/enqueue",
}

// ValidPagerDutyRegion reports whether region is one that PagerDuty has.
func ValidPagerDutyRegion(region string) bool { return pagerDutyEndpoints[region] != "" }

const pagerDutySummaryMax = 1024

var pagerDutyRoutingKeyPattern = regexp.MustCompile(`^[A-Za-z0-9]{20,64}$`)

// ValidPagerDutyRoutingKey reports whether key has the shape of a PagerDuty
// Events API v2 integration (routing) key.
func ValidPagerDutyRoutingKey(key string) bool { return pagerDutyRoutingKeyPattern.MatchString(key) }

// permanentError marks a delivery failure that retrying cannot fix, so the
// delivery state settles it as failed at once instead of retrying.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// IsPermanentDelivery reports whether sending the same message again cannot help.
func IsPermanentDelivery(err error) bool {
	var permanent permanentError
	return errors.As(err, &permanent)
}

type pagerDutyEvent struct {
	RoutingKey  string            `json:"routing_key"`
	EventAction string            `json:"event_action"`
	DedupKey    string            `json:"dedup_key"`
	Payload     *pagerDutyPayload `json:"payload,omitempty"`
	Links       []pagerDutyLink   `json:"links,omitempty"`
}

type pagerDutyPayload struct {
	Summary   string `json:"summary"`
	Source    string `json:"source"`
	Severity  string `json:"severity"`
	Timestamp string `json:"timestamp"`
	// Details is shown below the summary.
	Details map[string]string `json:"custom_details,omitempty"`
}

type pagerDutyLink struct {
	Href string `json:"href"`
}

// pagerDutyDedupKey ties the trigger and resolve events of one incident (or
// one keyed candidate) together. It holds no secret.
func pagerDutyDedupKey(n Notification) string {
	suffix := ""
	switch {
	case n.Rule != nil && n.Rule.IncidentID != 0:
		suffix = strconv.FormatInt(n.Rule.IncidentID, 10)
	case n.Rule != nil && n.Rule.OpenedBy != "":
		suffix = n.Rule.OpenedBy
	case n.Rule != nil && n.Rule.Key != "":
		suffix = n.Rule.Key
	case n.App != nil && n.App.IssueID != 0:
		// From is when the issue was new, came back or had many events, so it stays
		// the same if a crash of the server makes the alert fire again.
		suffix = strconv.FormatInt(n.From.Unix(), 10) + "-issue-" + strconv.FormatInt(n.App.IssueID, 10)
	default:
		suffix = strconv.FormatInt(n.FiredAt.Unix(), 10)
	}
	return "supermetry-" + strconv.FormatInt(n.AlertID, 10) + "-" + suffix
}

func pagerDutySeverity(n Notification) string {
	if n.Rule != nil {
		switch n.Rule.Severity {
		case severityCritical:
			return "critical"
		case "warning":
			return "warning"
		}
	}
	return "error"
}

// BuildPagerDutyEvent renders the Events API v2 body for a notification: a
// trigger, or a resolve when the rule's incident recovered. summary is the
// rendered message text; baseURL (optional) makes the issue link absolute.
// Resolve events carry only the routing key, action and dedup key.
func BuildPagerDutyEvent(routingKey string, n Notification, summary, baseURL string) ([]byte, error) {
	event := pagerDutyEvent{RoutingKey: routingKey, EventAction: "trigger", DedupKey: pagerDutyDedupKey(n)}
	if n.Rule != nil && n.Rule.Status == ruleStatusResolve {
		event.EventAction = "resolve"
		return json.Marshal(event)
	}
	source := "Supermetry"
	if n.App != nil && n.App.AppName != "" {
		source = n.App.AppName
	}
	event.Payload = &pagerDutyPayload{
		Summary: pagerDutySummary(summary), Source: source, Severity: pagerDutySeverity(n),
		Timestamp: n.FiredAt.UTC().Format(time.RFC3339),
	}
	if n.App != nil {
		if link := absoluteLink(baseURL, n.App.IssueURL); link != "" {
			event.Links = []pagerDutyLink{{Href: link}}
		}
	}
	return json.Marshal(event)
}

// pagerDutySummary is the text of an event in one line, within PagerDuty's limit.
func pagerDutySummary(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return "Supermetry alert"
	}
	if runes := []rune(text); len(runes) > pagerDutySummaryMax {
		text = string(runes[:pagerDutySummaryMax-1]) + "…"
	}
	return text
}

// PagerDutyMessage is an event that does not come from an alert.
type PagerDutyMessage struct {
	Key      string // the events of one incident share it
	Resolve  bool   // ends the incident; the fields below are not sent
	Summary  string
	Severity string // critical, error, warning or info
	Text     string // details, optional
	Link     string // absolute, optional
}

// DeliverPagerDuty sends one such event to a PagerDuty channel.
func (d *Dispatcher) DeliverPagerDuty(ctx context.Context, channel DeliveryChannel, m PagerDutyMessage) error {
	if channel.Unreadable {
		return ErrChannelUnreadable
	}
	m.Summary, m.Text = withoutBidi(m.Summary), withoutBidi(m.Text)
	event := pagerDutyEvent{RoutingKey: channel.RoutingKey, EventAction: "resolve", DedupKey: m.Key}
	if !m.Resolve {
		event.EventAction = "trigger"
		event.Payload = &pagerDutyPayload{
			Summary: pagerDutySummary(m.Summary), Source: "Supermetry", Severity: m.Severity,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}
		if m.Text != "" {
			event.Payload.Details = map[string]string{"message": m.Text}
		}
		if parsed, err := url.Parse(m.Link); err == nil && parsed.Host != "" {
			event.Links = []pagerDutyLink{{Href: m.Link}}
		}
	}
	body, err := json.Marshal(event)
	if err != nil {
		return errors.New("encode PagerDuty event")
	}
	return d.sendPagerDuty(ctx, channel.Region, body)
}

func (d *Dispatcher) sendPagerDuty(ctx context.Context, region string, body []byte) error {
	if d.webhooks == nil {
		return errors.New("PagerDuty delivery is unavailable")
	}
	endpoint := d.pagerDutyURL
	if endpoint == "" {
		if region == "" {
			region = PagerDutyUS // channels from before there was a choice
		}
		endpoint = pagerDutyEndpoints[region]
	}
	return d.webhooks.SendPagerDuty(ctx, endpoint, body)
}

// messageKey makes each message an incident of its own. The same one sent again
// within the minute is the same incident.
func messageKey(kind, subject, text string, at time.Time) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + subject + "\x00" + text))
	return "supermetry-" + kind + "-" + strconv.FormatInt(at.Unix()/60, 10) + "-" + hex.EncodeToString(sum[:8])
}

// SendPagerDuty posts one event body to endpoint in a single attempt, through
// the same guarded transport as webhooks. The delivery state retries pending
// failures, so this does not: 2xx succeeds, 408, 425, 429 and 5xx are transient,
// any other status is permanent. Errors never carry the body (which holds the key).
func (c *WebhookClient) SendPagerDuty(ctx context.Context, endpoint string, body []byte) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil {
		return permanentError{errors.New("invalid PagerDuty endpoint")}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return permanentError{errors.New("build PagerDuty request")}
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("PagerDuty request failed")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	_ = response.Body.Close()
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		return nil
	case response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooEarly ||
		response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500:
		return fmt.Errorf("PagerDuty returned status %d", response.StatusCode)
	default:
		return permanentError{fmt.Errorf("PagerDuty rejected the event with status %d", response.StatusCode)}
	}
}
