package alerts

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformmail "supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
)

var (
	ErrForbidden = errors.New("forbidden")
	ErrInvalid   = errors.New("invalid alert configuration")
	// ErrTestDelivery is safe to return to channel managers after a provider rejects a test.
	ErrTestDelivery = errors.New("test notification could not be delivered; verify the channel credentials and destination")
	// ErrChannelInUse means alerts still reference the channel.
	ErrChannelInUse = errors.New("notification channel is used by one or more alerts")
	// ErrChannelInUseByStars means star alerts of a GitHub repository go to the channel.
	ErrChannelInUseByStars = errors.New("notification channel is used by the star alerts of one or more GitHub repositories")
	// ErrChannelInUseByIssues means issue webhooks of an app project go to the channel.
	ErrChannelInUseByIssues = errors.New("notification channel is used by the issue webhooks of one or more app projects")
	ErrRateLimited          = errors.New("notification test rate limit exceeded")
)

type Service struct {
	store     *store.Store
	box       *platformcrypto.SecretBox
	deliverer Deliverer
	now       func() time.Time
	testMu    sync.Mutex
	testSends map[string][]time.Time
}

func New(data *store.Store, box *platformcrypto.SecretBox, deliverer Deliverer) *Service {
	return &Service{store: data, box: box, deliverer: deliverer, now: time.Now, testSends: make(map[string][]time.Time)}
}

type storedChannelConfig struct {
	Recipients []string `json:"recipients,omitempty"`
	URL        string   `json:"url,omitempty"`
	Secret     string   `json:"secret,omitempty"`
	BotToken   string   `json:"bot_token,omitempty"`
	ChatID     string   `json:"chat_id,omitempty"`
	RoutingKey string   `json:"routing_key,omitempty"`
	Region     string   `json:"region,omitempty"`
}

func (s *Service) ListChannels(ctx context.Context, principal authz.Principal) ([]Channel, error) {
	if !authz.Can(principal, authz.ActionChannelsRead, 0) {
		return nil, ErrForbidden
	}
	rows, err := s.store.Pool.Query(ctx, `select id,org_id,kind,name,enabled,config,created_at from notification_channels where org_id=$1 order by id`, principal.OrgID)
	if err != nil {
		return nil, fmt.Errorf("list notification channels: %w", err)
	}
	defer rows.Close()
	channels := make([]Channel, 0)
	for rows.Next() {
		channel, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		channels = append(channels, channel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate notification channels: %w", err)
	}
	return channels, nil
}

func (s *Service) CreateChannel(ctx context.Context, principal authz.Principal, input ChannelInput) (Channel, error) {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) {
		return Channel{}, ErrForbidden
	}
	encoded, err := s.encodeChannel(input, nil)
	if err != nil {
		return Channel{}, err
	}
	var created Channel
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	err = s.store.Tx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `insert into notification_channels(org_id,kind,name,enabled,config) values ($1,$2,$3,$4,$5) returning id,org_id,kind,name,enabled,config,created_at`, principal.OrgID, input.Kind, strings.TrimSpace(input.Name), enabled, encoded)
		created, err = scanChannel(row)
		if err != nil {
			return fmt.Errorf("create notification channel: %w", err)
		}
		return audit.Write(ctx, tx, principal, "notification_channel.created", "notification_channel", created.ID, map[string]any{"kind": created.Kind})
	})
	return created, err
}

func (s *Service) UpdateChannel(ctx context.Context, principal authz.Principal, id int64, input ChannelInput) (Channel, error) {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) {
		return Channel{}, ErrForbidden
	}
	var updated Channel
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		var currentKind ChannelKind
		var currentEnabled bool
		var raw []byte
		if err := tx.QueryRow(ctx, `select kind,enabled,config from notification_channels where id=$1 and org_id=$2 for update`, id, principal.OrgID).Scan(&currentKind, &currentEnabled, &raw); err != nil {
			return err
		}
		var current storedChannelConfig
		if err := json.Unmarshal(raw, &current); err != nil {
			return errors.New("decode channel config")
		}
		var existing *storedChannelConfig
		if currentKind == input.Kind {
			existing = &current
		}
		encoded, err := s.encodeChannel(input, existing)
		if err != nil {
			return err
		}
		enabled := currentEnabled
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		row := tx.QueryRow(ctx, `update notification_channels set kind=$3,name=$4,enabled=$5,config=$6 where id=$1 and org_id=$2 returning id,org_id,kind,name,enabled,config,created_at`, id, principal.OrgID, input.Kind, strings.TrimSpace(input.Name), enabled, encoded)
		updated, err = scanChannel(row)
		if err != nil {
			return fmt.Errorf("update notification channel: %w", err)
		}
		return audit.Write(ctx, tx, principal, "notification_channel.updated", "notification_channel", id, map[string]any{"kind": updated.Kind})
	})
	return updated, err
}

func (s *Service) DeleteChannel(ctx context.Context, principal authz.Principal, id int64) error {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) {
		return ErrForbidden
	}
	return s.store.Tx(ctx, func(tx pgx.Tx) error {
		// The lock waits for alerts and issue webhooks that are being saved with
		// this channel, so that the check below sees them.
		if err := tx.QueryRow(ctx, `select id from notification_channels where id=$1 and org_id=$2 for update`, id, principal.OrgID).Scan(&id); err != nil {
			return fmt.Errorf("lock notification channel: %w", err)
		}
		var alerts, stars, issues bool
		if err := tx.QueryRow(ctx, `select
			exists(select 1 from alerts a join sites s on s.id=a.site_id where s.org_id=$2 and ($1=any(a.channel_ids)
				or a.rule @> jsonb_build_object('actions', jsonb_build_array(jsonb_build_object('fallback_channel_ids', jsonb_build_array($1::bigint)))))),
			exists(select 1 from github_star_alert_channels g join notification_channels c on c.id=g.channel_id where c.id=$1 and c.org_id=$2),
			exists(select 1 from app_issue_webhooks w join sites s on s.id=w.site_id where s.org_id=$2 and s.deleted_at is null and $1=any(w.channel_ids))`,
			id, principal.OrgID).Scan(&alerts, &stars, &issues); err != nil {
			return fmt.Errorf("check notification channel usage: %w", err)
		}
		switch {
		case alerts:
			return ErrChannelInUse
		case stars:
			return ErrChannelInUseByStars
		case issues:
			return ErrChannelInUseByIssues
		}
		if _, err := tx.Exec(ctx, `delete from notification_channels where id=$1 and org_id=$2`, id, principal.OrgID); err != nil {
			return fmt.Errorf("delete notification channel: %w", err)
		}
		return audit.Write(ctx, tx, principal, "notification_channel.deleted", "notification_channel", id, nil)
	})
}

func (s *Service) TestChannel(ctx context.Context, principal authz.Principal, id int64) error {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) {
		return ErrForbidden
	}
	if s.deliverer == nil {
		return errors.New("alert delivery is unavailable")
	}
	if !s.allowTestSend(principal.UserID, id) {
		return ErrRateLimited
	}
	channel, err := s.deliveryChannel(ctx, id, principal.OrgID)
	if err != nil {
		return err
	}
	now := s.now()
	test := sampleNotification(now)
	test.Rule.Key = "test-" + strconv.FormatInt(now.Unix(), 10)
	switch channel.Kind {
	case ChannelPagerDuty:
		test.Rule.Severity = "" // an error, not critical
	case ChannelWebhook:
		// Receivers know the test by this format. With a template, the text in it is that of
		// the preview.
		test = Notification{Kind: AlertTrafficSpike, FiredAt: now, Test: true}
	}
	sendCtx, cancel := context.WithTimeout(ctx, platformmail.RequestTimeout)
	defer cancel()
	err = s.deliverer.Deliver(sendCtx, channel, test)
	if err == nil && channel.Kind == ChannelPagerDuty {
		// A test page is resolved straight away so it never leaves an open
		// incident on call.
		resolve := test
		rule := *test.Rule
		rule.Status = ruleStatusResolve
		resolve.Rule = &rule
		_ = s.deliverer.Deliver(sendCtx, channel, resolve)
	}
	if err != nil {
		_ = s.store.Tx(ctx, func(tx pgx.Tx) error {
			return audit.Write(ctx, tx, principal, "notification_channel.tested", "notification_channel", id, map[string]any{"status": "failed"})
		})
		return fmt.Errorf("%w: %v", ErrTestDelivery, err)
	}
	return s.store.Tx(ctx, func(tx pgx.Tx) error {
		return audit.Write(ctx, tx, principal, "notification_channel.tested", "notification_channel", id, map[string]any{"status": "succeeded"})
	})
}

func (s *Service) allowTestSend(userID, channelID int64) bool {
	now := s.now()
	key := fmt.Sprintf("%d:%d", userID, channelID)
	s.testMu.Lock()
	defer s.testMu.Unlock()
	window := s.testSends[key][:0]
	for _, sent := range s.testSends[key] {
		if now.Sub(sent) < time.Minute {
			window = append(window, sent)
		}
	}
	if len(window) >= 3 {
		s.testSends[key] = window
		return false
	}
	s.testSends[key] = append(window, now)
	return true
}

func (s *Service) ListAlerts(ctx context.Context, principal authz.Principal, siteID int32) ([]Alert, error) {
	if !authz.Can(principal, authz.ActionAlertsManage, siteID) {
		return nil, ErrForbidden
	}
	rows, err := s.store.Pool.Query(ctx, `select a.id,a.site_id,a.kind,a.threshold,a.goal_id,a.channel_ids,a.enabled,a.last_fired_at,a.created_at,a.config,a.name,a.rule from alerts a join sites s on s.id=a.site_id where a.site_id=$1 and s.org_id=$2 and s.deleted_at is null order by a.id`, siteID, principal.OrgID)
	if err != nil {
		return nil, fmt.Errorf("list alerts: %w", err)
	}
	defer rows.Close()
	alerts := make([]Alert, 0)
	for rows.Next() {
		alert, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		alerts = append(alerts, alert)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate alerts: %w", err)
	}
	return alerts, nil
}

func (s *Service) CreateAlert(ctx context.Context, principal authz.Principal, siteID int32, input AlertInput) (Alert, error) {
	if !authz.Can(principal, authz.ActionAlertsManage, siteID) {
		return Alert{}, ErrForbidden
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	if input.ChannelIDs == nil {
		input.ChannelIDs = []int64{}
	}
	input, err := validateAlertInput(input, enabled)
	if err != nil {
		return Alert{}, err
	}
	var created Alert
	err = s.store.Tx(ctx, func(tx pgx.Tx) error {
		if err := validateAlertRelations(ctx, tx, principal.OrgID, siteID, input); err != nil {
			return err
		}
		if input.Kind == AlertRule {
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from alerts where site_id=$1 and kind='app_rule'`, siteID).Scan(&count); err != nil {
				return err
			}
			if count >= MaxRulesPerSite {
				return invalidField("rules", "a site can have at most %d alert rules", MaxRulesPerSite)
			}
		}
		var err error
		created, err = scanAlert(tx.QueryRow(ctx, `insert into alerts(site_id,kind,threshold,goal_id,channel_ids,enabled,config,name,rule) values ($1,$2,$3,$4,$5,$6,$7,$8,$9) returning id,site_id,kind,threshold,goal_id,channel_ids,enabled,last_fired_at,created_at,config,name,rule`, siteID, input.Kind, input.Threshold, input.GoalID, input.ChannelIDs, enabled, encodeAlertConfig(input.Config), input.Name, encodeRule(input.Rule)))
		if err != nil {
			return fmt.Errorf("create alert: %w", err)
		}
		return audit.Write(ctx, tx, principal, "alert.created", "alert", created.ID, map[string]any{"site_id": siteID, "kind": created.Kind})
	})
	return created, err
}

func (s *Service) UpdateAlert(ctx context.Context, principal authz.Principal, siteID int32, id int64, input AlertInput) (Alert, error) {
	if input.ChannelIDs == nil {
		input.ChannelIDs = []int64{}
	}
	var updated Alert
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from alerts a join sites s on s.id=a.site_id where a.id=$1 and a.site_id=$2 and s.org_id=$3 and s.deleted_at is null)`, id, siteID, principal.OrgID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return pgx.ErrNoRows
		}
		if !authz.Can(principal, authz.ActionAlertsManage, siteID) {
			return ErrForbidden
		}
		var existingKind AlertKind
		if err := tx.QueryRow(ctx, `select kind from alerts where id=$1`, id).Scan(&existingKind); err != nil {
			return err
		}
		if (existingKind == AlertRule) != (input.Kind == AlertRule) {
			return ErrInvalid
		}
		var enabled bool
		if input.Enabled == nil {
			if err := tx.QueryRow(ctx, `select enabled from alerts where id=$1`, id).Scan(&enabled); err != nil {
				return err
			}
		} else {
			enabled = *input.Enabled
		}
		var err error
		if input, err = validateAlertInput(input, enabled); err != nil {
			return err
		}
		if err := validateAlertRelations(ctx, tx, principal.OrgID, siteID, input); err != nil {
			return err
		}
		updated, err = scanAlert(tx.QueryRow(ctx, `update alerts set kind=$2,threshold=$3,goal_id=$4,channel_ids=$5,enabled=$6,config=$7,name=$8,rule=$9,delivery_state=null where id=$1 returning id,site_id,kind,threshold,goal_id,channel_ids,enabled,last_fired_at,created_at,config,name,rule`, id, input.Kind, input.Threshold, input.GoalID, input.ChannelIDs, enabled, encodeAlertConfig(input.Config), input.Name, encodeRule(input.Rule)))
		if err != nil {
			return fmt.Errorf("update alert: %w", err)
		}
		return audit.Write(ctx, tx, principal, "alert.updated", "alert", id, map[string]any{"site_id": siteID, "kind": updated.Kind})
	})
	return updated, err
}

func (s *Service) DeleteAlert(ctx context.Context, principal authz.Principal, siteID int32, id int64) error {
	return s.store.Tx(ctx, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from alerts a join sites s on s.id=a.site_id where a.id=$1 and a.site_id=$2 and s.org_id=$3 and s.deleted_at is null)`, id, siteID, principal.OrgID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return pgx.ErrNoRows
		}
		if !authz.Can(principal, authz.ActionAlertsManage, siteID) {
			return ErrForbidden
		}
		if _, err := tx.Exec(ctx, `delete from alerts where id=$1`, id); err != nil {
			return fmt.Errorf("delete alert: %w", err)
		}
		return audit.Write(ctx, tx, principal, "alert.deleted", "alert", id, map[string]any{"site_id": siteID})
	})
}

// EnabledAlerts lists the enabled web and legacy alerts; rules are evaluated by
// the alert-rules job through EnabledRules.
func (s *Service) EnabledAlerts(ctx context.Context) ([]Alert, error) {
	return s.enabled(ctx, "<>")
}

// EnabledRules lists the enabled app_rule alerts.
func (s *Service) EnabledRules(ctx context.Context) ([]Alert, error) {
	return s.enabled(ctx, "=")
}

// enabled starts with the alerts whose last email is the longest ago, so that each
// gets its turn when a run has no time for all emails.
func (s *Service) enabled(ctx context.Context, op string) ([]Alert, error) {
	rows, err := s.store.Pool.Query(ctx, fmt.Sprintf(`select a.id,a.site_id,a.kind,a.threshold,a.goal_id,a.channel_ids,a.enabled,a.last_fired_at,a.created_at,a.config,a.delivery_state,a.name,a.rule from alerts a join sites s on s.id=a.site_id join orgs o on o.id=s.org_id where a.enabled and a.kind %s 'app_rule' and s.deleted_at is null and o.deleted_at is null order by a.email_tried_at nulls first,a.id`, op))
	if err != nil {
		return nil, fmt.Errorf("load enabled alerts: %w", err)
	}
	defer rows.Close()
	result := make([]Alert, 0)
	for rows.Next() {
		alert, err := scanAlertWithDeliveryState(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, alert)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enabled alerts: %w", err)
	}
	return result, nil
}

// EmailTried puts an alert behind the others in the next run. The time is the one of
// the database, so that the order is right also within a run.
func (s *Service) EmailTried(ctx context.Context, id int64) error {
	if _, err := s.store.Pool.Exec(ctx, `update alerts set email_tried_at=clock_timestamp() where id=$1`, id); err != nil {
		return fmt.Errorf("save the time of an alert email: %w", err)
	}
	return nil
}

func (s *Service) SaveDeliveryState(ctx context.Context, id int64, state DeliveryState) error {
	encoded, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode alert delivery state: %w", err)
	}
	command, err := s.store.Pool.Exec(ctx, `update alerts set delivery_state=$2 where id=$1 and enabled`, id, encoded)
	if err != nil {
		return fmt.Errorf("save alert delivery state: %w", err)
	}
	if command.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// DeliveryChannels loads channels to deliver to. One that cannot be read does not
// keep the others from it: it is returned with Unreadable set.
func (s *Service) DeliveryChannels(ctx context.Context, ids []int64) ([]DeliveryChannel, error) {
	rows, err := s.store.Pool.Query(ctx, `select nc.id,nc.org_id,nc.kind,nc.name,nc.enabled,nc.config,nt.subject_template,nt.body_template
		from notification_channels nc left join notification_templates nt on nt.org_id=nc.org_id and nt.kind=nc.kind
		where nc.id=any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("load delivery channels: %w", err)
	}
	defer rows.Close()
	byID := make(map[int64]DeliveryChannel, len(ids))
	for rows.Next() {
		channel, err := s.scanDeliveryChannel(rows)
		if errors.Is(err, errUnreadableConfig) {
			slog.Error("read notification channel", "channel_id", channel.ID, "error", err)
		} else if err != nil {
			return nil, err
		}
		byID[channel.ID] = channel
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate delivery channels: %w", err)
	}
	result := make([]DeliveryChannel, 0, len(ids))
	for _, id := range ids {
		if channel, ok := byID[id]; ok {
			result = append(result, channel)
		}
	}
	return result, nil
}

func (s *Service) MarkFired(ctx context.Context, id int64, at time.Time) error {
	command, err := s.store.Pool.Exec(ctx, `update alerts set last_fired_at=$2,delivery_state=null where id=$1 and enabled`, id, at)
	if err != nil {
		return fmt.Errorf("mark alert fired: %w", err)
	}
	if command.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (s *Service) encodeChannel(input ChannelInput, existing *storedChannelConfig) ([]byte, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || s.box == nil || input.Region != "" && input.Kind != ChannelPagerDuty {
		return nil, ErrInvalid
	}
	config := storedChannelConfig{}
	switch input.Kind {
	case ChannelEmail:
		if len(input.Recipients) == 0 || input.URL != "" || input.Secret != "" {
			return nil, ErrInvalid
		}
		for _, recipient := range input.Recipients {
			address, err := mail.ParseAddress(recipient)
			if err != nil || address.Address != recipient {
				return nil, ErrInvalid
			}
		}
		config.Recipients = append([]string(nil), input.Recipients...)
	case ChannelWebhook, ChannelSlack, ChannelDiscord:
		parsed, err := url.ParseRequestURI(input.URL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || len(input.Recipients) != 0 {
			return nil, ErrInvalid
		}
		config.URL = base64.StdEncoding.EncodeToString(s.box.Seal([]byte(input.URL)))
		if input.Kind == ChannelWebhook && input.Secret != "" {
			config.Secret = base64.StdEncoding.EncodeToString(s.box.Seal([]byte(input.Secret)))
		} else if input.Secret != "" {
			return nil, ErrInvalid
		}
	case ChannelTelegram:
		input.ChatID = strings.TrimSpace(input.ChatID)
		if len(input.Recipients) != 0 || input.URL != "" || input.Secret != "" || !ValidTelegramChatID(input.ChatID) {
			return nil, ErrInvalid
		}
		config.ChatID = input.ChatID
		if input.BotToken != "" {
			if !ValidTelegramToken(input.BotToken) {
				return nil, ErrInvalid
			}
			config.BotToken = base64.StdEncoding.EncodeToString(s.box.Seal([]byte(input.BotToken)))
		} else if existing != nil && existing.BotToken != "" {
			config.BotToken = existing.BotToken
		} else {
			return nil, ErrInvalid
		}
	case ChannelPagerDuty:
		if len(input.Recipients) != 0 || input.URL != "" || input.Secret != "" || input.BotToken != "" || input.ChatID != "" {
			return nil, ErrInvalid
		}
		switch {
		case input.RoutingKey != "":
			if !ValidPagerDutyRoutingKey(input.RoutingKey) {
				return nil, ErrInvalid
			}
			config.RoutingKey = base64.StdEncoding.EncodeToString(s.box.Seal([]byte(input.RoutingKey)))
		case existing != nil && existing.RoutingKey != "":
			config.RoutingKey = existing.RoutingKey
		default:
			return nil, ErrInvalid
		}
		config.Region = input.Region
		if config.Region == "" && existing != nil {
			config.Region = existing.Region
		}
		if config.Region != "" && !ValidPagerDutyRegion(config.Region) {
			return nil, ErrInvalid
		}
	default:
		return nil, ErrInvalid
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("encode channel config: %w", err)
	}
	return encoded, nil
}

type rowScanner interface{ Scan(...any) error }

func scanChannel(row rowScanner) (Channel, error) {
	var channel Channel
	var encoded []byte
	if err := row.Scan(&channel.ID, &channel.OrgID, &channel.Kind, &channel.Name, &channel.Enabled, &encoded, &channel.CreatedAt); err != nil {
		return Channel{}, err
	}
	var config storedChannelConfig
	if err := json.Unmarshal(encoded, &config); err != nil {
		return Channel{}, fmt.Errorf("decode channel config: %w", err)
	}
	channel.Config = ChannelConfig{
		Recipients: append([]string(nil), config.Recipients...), ChatID: config.ChatID,
		Configured: len(config.Recipients) > 0 || config.URL != "" || (config.BotToken != "" && config.ChatID != "") || config.RoutingKey != "",
	}
	if channel.Kind == ChannelPagerDuty {
		channel.Config.Region = cmp.Or(config.Region, PagerDutyUS)
	}
	return channel, nil
}

func scanAlert(row rowScanner) (Alert, error) {
	var alert Alert
	var rawConfig, rawRule []byte
	var err error
	if err := row.Scan(&alert.ID, &alert.SiteID, &alert.Kind, &alert.Threshold, &alert.GoalID, &alert.ChannelIDs, &alert.Enabled, &alert.LastFiredAt, &alert.CreatedAt, &rawConfig, &alert.Name, &rawRule); err != nil {
		return Alert{}, err
	}
	if alert.Config, err = decodeAlertConfig(rawConfig); err != nil {
		return Alert{}, err
	}
	if alert.Rule, err = decodeRule(rawRule); err != nil {
		return Alert{}, err
	}
	return alert, nil
}

func scanAlertWithDeliveryState(row rowScanner) (Alert, error) {
	var alert Alert
	var encoded, rawConfig, rawRule []byte
	var err error
	if err = row.Scan(&alert.ID, &alert.SiteID, &alert.Kind, &alert.Threshold, &alert.GoalID, &alert.ChannelIDs, &alert.Enabled, &alert.LastFiredAt, &alert.CreatedAt, &rawConfig, &encoded, &alert.Name, &rawRule); err != nil {
		return Alert{}, err
	}
	if alert.Config, err = decodeAlertConfig(rawConfig); err != nil {
		return Alert{}, err
	}
	if alert.Rule, err = decodeRule(rawRule); err != nil {
		return Alert{}, err
	}
	if len(encoded) > 0 {
		var state DeliveryState
		if err := json.Unmarshal(encoded, &state); err != nil {
			return Alert{}, fmt.Errorf("decode alert delivery state: %w", err)
		}
		alert.DeliveryState = &state
	}
	return alert, nil
}

func (s *Service) deliveryChannel(ctx context.Context, id, orgID int64) (DeliveryChannel, error) {
	return s.scanDeliveryChannel(s.store.Pool.QueryRow(ctx, `select nc.id,nc.org_id,nc.kind,nc.name,nc.enabled,nc.config,nt.subject_template,nt.body_template
		from notification_channels nc left join notification_templates nt on nt.org_id=nc.org_id and nt.kind=nc.kind
		where nc.id=$1 and nc.org_id=$2`, id, orgID))
}

// errUnreadableConfig marks a row that was read, but whose settings cannot be used.
var errUnreadableConfig = errors.New("unreadable channel settings")

// unreadable keeps only what a channel can be named by.
func unreadable(channel DeliveryChannel, cause error) (DeliveryChannel, error) {
	return DeliveryChannel{ID: channel.ID, OrgID: channel.OrgID, Kind: channel.Kind, Name: channel.Name, Enabled: channel.Enabled, Unreadable: true},
		fmt.Errorf("%w: %w", errUnreadableConfig, cause)
}

func (s *Service) scanDeliveryChannel(row rowScanner) (DeliveryChannel, error) {
	var channel DeliveryChannel
	var encoded []byte
	var subject, body *string
	if err := row.Scan(&channel.ID, &channel.OrgID, &channel.Kind, &channel.Name, &channel.Enabled, &encoded, &subject, &body); err != nil {
		return DeliveryChannel{}, err
	}
	// Without a customized template it stays empty: the message then depends on
	// the alert.
	if body != nil {
		channel.Template.Body = *body
		if subject != nil {
			channel.Template.Subject = *subject
		}
	}
	var config storedChannelConfig
	if err := json.Unmarshal(encoded, &config); err != nil {
		return unreadable(channel, fmt.Errorf("decode channel config: %w", err))
	}
	channel.Recipients = append([]string(nil), config.Recipients...)
	var err error
	if config.URL != "" {
		channel.URL, err = s.openConfig(config.URL)
		if err != nil {
			return unreadable(channel, err)
		}
	}
	if config.Secret != "" {
		channel.Secret, err = s.openConfig(config.Secret)
		if err != nil {
			return unreadable(channel, err)
		}
	}
	channel.ChatID, channel.Region = config.ChatID, config.Region
	if config.RoutingKey != "" {
		channel.RoutingKey, err = s.openConfig(config.RoutingKey)
		if err != nil {
			return unreadable(channel, err)
		}
	}
	if config.BotToken != "" {
		channel.BotToken, err = s.openConfig(config.BotToken)
		if err != nil {
			return unreadable(channel, err)
		}
	}
	return channel, nil
}

func (s *Service) openConfig(value string) (string, error) {
	sealed, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", errors.New("decode encrypted channel config")
	}
	plain, err := s.box.Open(sealed)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func validateAlertInput(input AlertInput, enabled bool) (AlertInput, error) {
	if input.Kind == AlertRule {
		return validateRuleInput(input)
	}
	if input.Kind.IsApp() {
		return input, fmt.Errorf("%w: use kind %s", ErrInvalid, AlertRule)
	}
	if input.Name != "" || input.Rule != nil {
		return input, ErrInvalid
	}
	if input.Threshold <= 0 || enabled && len(input.ChannelIDs) == 0 {
		return input, ErrInvalid
	}
	seen := make(map[int64]bool, len(input.ChannelIDs))
	for _, id := range input.ChannelIDs {
		if id <= 0 || seen[id] {
			return input, ErrInvalid
		}
		seen[id] = true
	}
	switch input.Kind {
	case AlertGoalReached:
		if input.GoalID == nil || *input.GoalID <= 0 {
			return input, ErrInvalid
		}
	case AlertTrafficSpike, AlertTrafficDrop:
		if input.GoalID != nil || input.Config != nil {
			return input, ErrInvalid
		}
	default:
		return input, ErrInvalid
	}
	return input, nil
}

// validateRuleInput checks an app_rule input and derives the row's channel
// list from the rule's actions; threshold and config do not apply.
func validateRuleInput(input AlertInput) (AlertInput, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len([]rune(name)) > 120 {
		return input, invalidField("name", "must be 1 to 120 characters")
	}
	if input.Rule == nil {
		return input, invalidField("rule", "is required")
	}
	if input.GoalID != nil || input.Config != nil {
		return input, ErrInvalid
	}
	rule, err := ValidateRule(*input.Rule)
	if err != nil {
		return input, err
	}
	input.Name, input.Rule = name, &rule
	input.Threshold = 1
	input.ChannelIDs = rule.ChannelIDs()
	return input, nil
}

func encodeRule(rule *Rule) []byte {
	if rule == nil {
		return nil
	}
	encoded, err := json.Marshal(rule)
	if err != nil {
		return nil
	}
	return encoded
}

func decodeRule(raw []byte) (*Rule, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var rule Rule
	if err := json.Unmarshal(raw, &rule); err != nil {
		return nil, fmt.Errorf("decode alert rule: %w", err)
	}
	return &rule, nil
}

func encodeAlertConfig(config *AlertConfig) []byte {
	if config == nil {
		return nil
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return nil
	}
	return encoded
}

func decodeAlertConfig(raw []byte) (*AlertConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var config AlertConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, fmt.Errorf("decode alert config: %w", err)
	}
	return &config, nil
}

// LockChannels returns the channels of the organisation among ids, only those of
// kind when it is not empty. It holds them until the transaction ends, so that
// none is deleted before the alert that names it is saved.
func LockChannels(ctx context.Context, tx pgx.Tx, orgID int64, ids []int64, kind ChannelKind) ([]int64, error) {
	rows, err := tx.Query(ctx, `select id from notification_channels
		where org_id=$1 and id=any($2) and ($3='' or kind=$3)
		order by id for key share`, orgID, ids, string(kind))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func validateAlertRelations(ctx context.Context, tx pgx.Tx, orgID int64, siteID int32, input AlertInput) error {
	var siteKind string
	if err := tx.QueryRow(ctx, `select kind from sites where id=$1 and org_id=$2 and deleted_at is null`, siteID, orgID).Scan(&siteKind); err != nil {
		return err
	}
	if !input.Kind.AllowedOnSiteKind(siteKind) {
		return ErrInvalid
	}
	held, err := LockChannels(ctx, tx, orgID, input.ChannelIDs, "")
	if err != nil {
		return err
	}
	if len(held) != len(input.ChannelIDs) {
		return ErrInvalid
	}
	if input.Rule != nil {
		for i, action := range input.Rule.Actions {
			path := "actions[" + strconv.Itoa(i) + "]"
			switch action.Type {
			case ActionAssign:
				var member bool
				if err := tx.QueryRow(ctx, `select exists (select 1 from memberships m join sites s on s.org_id=m.org_id where s.id=$1 and s.org_id=$2 and m.user_id=$3 and (m.site_ids is null or $1 = any(m.site_ids)))`, siteID, orgID, action.UserID).Scan(&member); err != nil {
					return err
				}
				if !member {
					return invalidField(path+".user_id", "must be a member of the organisation with access to this project")
				}
			case ActionNotifyOwner:
				fallbacks := uniqueIDs(action.FallbackChannelIDs)
				found, err := LockChannels(ctx, tx, orgID, fallbacks, "")
				if err != nil {
					return err
				}
				if len(found) != len(fallbacks) {
					return invalidField(path+".fallback_channel_ids", "has a channel that does not exist")
				}
			}
		}
		if hooks := input.Rule.WebhookChannelIDs(); len(hooks) > 0 {
			webhooks, err := LockChannels(ctx, tx, orgID, hooks, ChannelWebhook)
			if err != nil {
				return err
			}
			if len(webhooks) != len(uniqueIDs(hooks)) {
				return invalidField("actions", "a webhook action needs channels of kind webhook")
			}
		}
	}
	if input.GoalID != nil {
		var goalExists bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from goals where id=$1 and site_id=$2)`, *input.GoalID, siteID).Scan(&goalExists); err != nil {
			return err
		}
		if !goalExists {
			return ErrInvalid
		}
	}
	return nil
}

var _ Repository = (*Service)(nil)

func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
