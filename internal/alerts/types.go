// Package alerts manages alert rules, notification channels, evaluation, and delivery.
package alerts

import (
	"time"

	"supermetry/internal/platform/mail"
)

type ChannelKind string

const (
	ChannelEmail    ChannelKind = "email"
	ChannelWebhook  ChannelKind = "webhook"
	ChannelSlack    ChannelKind = "slack"
	ChannelDiscord  ChannelKind = "discord"
	ChannelTelegram ChannelKind = "telegram"
	// ChannelPagerDuty pages through the PagerDuty Events API v2; its routing
	// key is a secret stored sealed like a webhook secret.
	ChannelPagerDuty ChannelKind = "pagerduty"
)

type ChannelConfig struct {
	Recipients []string `json:"recipients,omitempty"`
	ChatID     string   `json:"chat_id,omitempty"`
	Region     string   `json:"region,omitempty"` // of PagerDuty channels
	Configured bool     `json:"configured"`
}

type Channel struct {
	ID        int64         `json:"id"`
	OrgID     int64         `json:"org_id"`
	Kind      ChannelKind   `json:"kind"`
	Name      string        `json:"name"`
	Enabled   bool          `json:"enabled"`
	Config    ChannelConfig `json:"config"`
	CreatedAt time.Time     `json:"created_at"`
}

type ChannelInput struct {
	Kind       ChannelKind `json:"kind"`
	Name       string      `json:"name"`
	Recipients []string    `json:"recipients,omitempty"`
	URL        string      `json:"url,omitempty"`
	Secret     string      `json:"secret,omitempty"`
	BotToken   string      `json:"bot_token,omitempty"`
	ChatID     string      `json:"chat_id,omitempty"`
	// RoutingKey is the PagerDuty integration key. Write-only: it is never
	// returned, logged or put in delivery history.
	RoutingKey string `json:"routing_key,omitempty"`
	// Region is the PagerDuty service region. Empty is US for a new channel and
	// keeps the region of an existing one.
	Region  string `json:"region,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

type AlertKind string

const (
	AlertTrafficSpike AlertKind = "traffic_spike"
	AlertTrafficDrop  AlertKind = "traffic_drop"
	AlertGoalReached  AlertKind = "goal_reached"
)

type Alert struct {
	ID            int64          `json:"id"`
	SiteID        int32          `json:"site_id"`
	Kind          AlertKind      `json:"kind"`
	Threshold     float64        `json:"threshold"`
	GoalID        *int64         `json:"goal_id,omitempty"`
	Config        *AlertConfig   `json:"config,omitempty"`
	Name          string         `json:"name,omitempty"`
	Rule          *Rule          `json:"rule,omitempty"`
	ChannelIDs    []int64        `json:"channel_ids"`
	Enabled       bool           `json:"enabled"`
	LastFiredAt   *time.Time     `json:"last_fired_at,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	DeliveryState *DeliveryState `json:"-"`
}

type AlertInput struct {
	Kind       AlertKind    `json:"kind"`
	Threshold  float64      `json:"threshold"`
	GoalID     *int64       `json:"goal_id,omitempty"`
	Config     *AlertConfig `json:"config,omitempty"`
	Name       string       `json:"name,omitempty"`
	Rule       *Rule        `json:"rule,omitempty"`
	ChannelIDs []int64      `json:"channel_ids"`
	Enabled    *bool        `json:"enabled,omitempty"`
}

type DeliveryChannel struct {
	ID         int64
	OrgID      int64
	Kind       ChannelKind
	Name       string
	Enabled    bool
	Recipients []string
	URL        string
	Secret     string
	BotToken   string
	ChatID     string
	RoutingKey string
	Region     string
	Template   TemplateInput
	// Unreadable says that the stored settings cannot be read, for example after a
	// change of the secret key. Every delivery then fails with ErrChannelUnreadable.
	Unreadable bool
	// SentTo remembers who has an email that may be tried again. Without it each
	// attempt goes to every recipient.
	SentTo *mail.SentTo
	// Allowance limits the time of an email channel; nil is the default limit.
	Allowance *mail.Allowance
}

// DeliveryFailure is what the history says about a failed delivery.
type DeliveryFailure struct {
	Text string
	// Of how many recipients of an email how many do not have it; 0 of 0 for
	// other channels.
	RecipientsFailed, RecipientsTotal int
}

type Notification struct {
	AlertID   int64     `json:"alert_id"`
	SiteID    int32     `json:"site_id"`
	Kind      AlertKind `json:"kind"`
	Value     float64   `json:"value"`
	Threshold float64   `json:"threshold"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	FiredAt   time.Time `json:"fired_at"`
	// App carries the app-alert details; nil for traffic and goal alerts.
	App *AppNotification `json:"app,omitempty"`
	// Rule carries the rule context of an app_rule alert; nil for other kinds.
	Rule *RuleNotification `json:"rule,omitempty"`
	// Test marks the test of a webhook channel.
	Test bool `json:"test,omitempty"`
}

// DeliveryState is the durable progress for one fired evaluation. ChannelIDs
// captures the enabled targets at firing time so later configuration changes
// cannot replay the notification to a newly enabled channel. DeliveredChannelIDs
// contains every settled target, including disabled, deleted, or permanently
// failed channels that must not be retried.
type DeliveryState struct {
	Notification        Notification  `json:"notification"`
	ChannelIDs          []int64       `json:"channel_ids"`
	DeliveredChannelIDs []int64       `json:"delivered_channel_ids"`
	AttemptCounts       map[int64]int `json:"attempt_counts,omitempty"`
}

type DeliveryStatus string

const (
	DeliveryPending   DeliveryStatus = "pending"
	DeliverySucceeded DeliveryStatus = "succeeded"
	DeliveryFailed    DeliveryStatus = "failed"
)

type DeliveryRecord struct {
	ID            int64          `json:"id"`
	AlertID       int64          `json:"alert_id"`
	SiteID        int32          `json:"site_id"`
	ChannelID     int64          `json:"channel_id"`
	ChannelKind   ChannelKind    `json:"channel_kind"`
	ChannelName   string         `json:"channel_name"`
	Status        DeliveryStatus `json:"status"`
	Attempts      int            `json:"attempts"`
	ErrorText     string         `json:"error_text,omitempty"`
	Notification  Notification   `json:"-"`
	FiredAt       time.Time      `json:"fired_at"`
	LastAttemptAt *time.Time     `json:"last_attempt_at,omitempty"`
	DeliveredAt   *time.Time     `json:"delivered_at,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	// Source and Events are set only if the filter asks for issue webhooks. AlertID is
	// then 0 in their rows, and Events is how many events the channel did not get.
	Source string `json:"source,omitempty"`
	Events int64  `json:"events,omitempty"`
	// RecipientsFailed of RecipientsTotal do not have the email. Set like Source.
	RecipientsFailed int `json:"recipients_failed,omitempty"`
	RecipientsTotal  int `json:"recipients_total,omitempty"`
}

type HistoryFilter struct {
	// IssueWebhooks adds failed issue webhooks and says for each row what it is.
	IssueWebhooks bool
	Status        DeliveryStatus
	ChannelKind   ChannelKind
	AlertID       int64
	// After is where the page before this one ended, read with the same filter.
	After *HistoryPosition
	Limit int
}

type NotificationSettings struct {
	HistoryRetentionDays int `json:"history_retention_days"`
}
