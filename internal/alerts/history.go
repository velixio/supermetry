package alerts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/mail"
	"supermetry/internal/scheduler"
)

const (
	DefaultHistoryRetentionDays = 30
	minHistoryRetentionDays     = 1
	maxHistoryRetentionDays     = 3650
	maxHistoryPageSize          = 100
)

var channelKinds = []ChannelKind{ChannelEmail, ChannelSlack, ChannelDiscord, ChannelTelegram, ChannelPagerDuty, ChannelWebhook}

func (s *Service) RecordDelivery(ctx context.Context, alertID int64, channel DeliveryChannel, notification Notification, attempts int, status DeliveryStatus, failure DeliveryFailure, at time.Time) error {
	encoded, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("encode delivery notification: %w", err)
	}
	if channel.OrgID == 0 {
		if err := s.store.Pool.QueryRow(ctx, `select org_id from sites where id=$1`, notification.SiteID).Scan(&channel.OrgID); err != nil {
			return fmt.Errorf("resolve delivery organization: %w", err)
		}
	}
	if channel.Name == "" {
		channel.Name = "Notification channel"
	}
	_, err = s.store.Pool.Exec(ctx, `insert into alert_delivery_log
		(org_id,site_id,alert_id,channel_id,channel_kind,channel_name,status,attempts,error_text,notification,fired_at,last_attempt_at,delivered_at,updated_at,recipients_failed,recipients_total)
		values($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,case when $8::integer>0 then $12::timestamptz end,case when $7::text='succeeded' then $12::timestamptz end,$12::timestamptz,nullif($13,0),nullif($14,0))
		on conflict(alert_id,channel_id,fired_at) do update set
		status=excluded.status,attempts=greatest(alert_delivery_log.attempts,excluded.attempts),error_text=excluded.error_text,
		last_attempt_at=coalesce(excluded.last_attempt_at,alert_delivery_log.last_attempt_at),
		delivered_at=coalesce(excluded.delivered_at,alert_delivery_log.delivered_at),updated_at=excluded.updated_at,
		recipients_failed=excluded.recipients_failed,recipients_total=excluded.recipients_total`,
		channel.OrgID, notification.SiteID, alertID, channel.ID, channel.Kind, channel.Name, status, attempts,
		scrubDeliveryError(channel, failure.Text), encoded, notification.FiredAt, at, failure.RecipientsFailed, failure.RecipientsTotal)
	if err != nil {
		return fmt.Errorf("record alert delivery: %w", err)
	}
	return nil
}

// describeFailure describes err for the history. An email error has no address.
func describeFailure(channel DeliveryChannel, err error) DeliveryFailure {
	if errors.Is(err, ErrChannelUnreadable) {
		return DeliveryFailure{Text: ErrChannelUnreadable.Error()}
	}
	var recipients *mail.RecipientsError
	if errors.As(err, &recipients) {
		return DeliveryFailure{
			Text:             scrubDeliveryError(channel, mail.PublicDetail(recipients.Unwrap())),
			RecipientsFailed: recipients.Failed, RecipientsTotal: recipients.Total,
		}
	}
	return DeliveryFailure{Text: scrubDeliveryError(channel, mail.PublicDetail(err))}
}

// SentTo reads who already has the email of a recorded delivery.
func (s *Service) SentTo(ctx context.Context, alertID, channelID int64, firedAt time.Time) (*mail.SentTo, error) {
	var id int64
	var keys [][]byte
	err := s.store.Pool.QueryRow(ctx, `select id,coalesce(sent_to,'{}') from alert_delivery_log where alert_id=$1 and channel_id=$2 and fired_at=$3`,
		alertID, channelID, firedAt).Scan(&id, &keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // the history was purged
	}
	if err != nil {
		return nil, fmt.Errorf("read who has the email: %w", err)
	}
	return mail.NewSentTo(fmt.Sprintf("alert:%d:%d", id, channelID), keys, func(ctx context.Context, key []byte) error {
		_, err := s.store.Pool.Exec(ctx, `update alert_delivery_log set sent_to=array_append(sent_to,$2) where id=$1`, id, key)
		return err
	}), nil
}

// ForgetRecipients removes who has the email of a delivery that everybody has. After a
// failed one it stays for the retry.
func (s *Service) ForgetRecipients(ctx context.Context, alertID, channelID int64, firedAt time.Time) error {
	if _, err := s.store.Pool.Exec(ctx, `update alert_delivery_log set sent_to=null where alert_id=$1 and channel_id=$2 and fired_at=$3 and status='succeeded' and sent_to is not null`,
		alertID, channelID, firedAt); err != nil {
		return fmt.Errorf("forget who has the email: %w", err)
	}
	return nil
}

// ListHistory returns one page, newest first, and where the next one starts: nil after
// the last page.
func (s *Service) ListHistory(ctx context.Context, principal authz.Principal, siteID int32, filter HistoryFilter) ([]DeliveryRecord, *HistoryPosition, error) {
	if !authz.Can(principal, authz.ActionAlertsManage, siteID) {
		return nil, nil, ErrForbidden
	}
	if filter.Limit <= 0 || filter.Limit > maxHistoryPageSize {
		filter.Limit = 50
	}
	result, err := s.historyRows(ctx, principal.OrgID, siteID, filter, `l.alert_id>=0 and ($5=0 or l.alert_id=$5)`, "l.created_at")
	if err != nil {
		return nil, nil, err
	}
	if !filter.IssueWebhooks {
		for i := range result {
			result[i].RecipientsFailed, result[i].RecipientsTotal = 0, 0
		}
		page, next := cutPage(result, filter.Limit)
		return page, next, nil
	}
	for i := range result {
		result[i].Source = SourceAlert
	}
	if filter.AlertID != 0 {
		page, next := cutPage(result, filter.Limit)
		return page, next, nil
	}
	webhooks, err := s.historyRows(ctx, principal.OrgID, siteID, filter, `l.alert_id=-$1::bigint and $5=0`, "l.updated_at")
	if err != nil {
		return nil, nil, err
	}
	for _, item := range webhooks {
		item.Source, item.AlertID = SourceIssueWebhook, 0
		if item.LastAttemptAt != nil {
			item.FiredAt = *item.LastAttemptAt
		}
		result = append(result, item)
	}
	slices.SortFunc(result, func(a, b DeliveryRecord) int {
		x, y := positionOf(a), positionOf(b)
		return cmp.Or(y.at.Compare(x.at), cmp.Compare(y.id, x.id))
	})
	page, next := cutPage(result, filter.Limit)
	return page, next, nil
}

// cutPage cuts rows, of which there is one more than limit if another page follows.
func cutPage(rows []DeliveryRecord, limit int) ([]DeliveryRecord, *HistoryPosition) {
	if len(rows) <= limit {
		return rows, nil
	}
	next := positionOf(rows[limit-1])
	return rows[:limit], &next
}

func (s *Service) historyRows(ctx context.Context, orgID int64, siteID int32, filter HistoryFilter, which, newest string) ([]DeliveryRecord, error) {
	// One row more than the page tells whether there is a next one.
	args := []any{siteID, orgID, filter.Status, filter.ChannelKind, filter.AlertID, filter.Limit + 1}
	if filter.After != nil {
		which += ` and (` + newest + `,l.id)<($7,$8)`
		args = append(args, filter.After.at, filter.After.id)
	}
	rows, err := s.store.Pool.Query(ctx, `select l.id,l.alert_id,l.site_id,l.channel_id,l.channel_kind,l.channel_name,l.status,l.attempts,l.error_text,
		l.fired_at,l.last_attempt_at,l.delivered_at,l.created_at,l.updated_at,
		case when l.alert_id<0 then (l.notification->>'events')::bigint else 0 end,
		coalesce(l.recipients_failed,0),coalesce(l.recipients_total,0)
		from alert_delivery_log l join sites s on s.id=l.site_id
		where l.site_id=$1 and s.org_id=$2 and s.deleted_at is null
		and ($3='' or l.status=$3) and ($4='' or l.channel_kind=$4) and `+which+`
		order by `+newest+` desc,l.id desc limit $6`, args...)
	if err != nil {
		return nil, fmt.Errorf("list notification history: %w", err)
	}
	defer rows.Close()
	result := make([]DeliveryRecord, 0)
	for rows.Next() {
		var item DeliveryRecord
		if err := rows.Scan(&item.ID, &item.AlertID, &item.SiteID, &item.ChannelID, &item.ChannelKind, &item.ChannelName,
			&item.Status, &item.Attempts, &item.ErrorText, &item.FiredAt, &item.LastAttemptAt, &item.DeliveredAt, &item.CreatedAt, &item.UpdatedAt, &item.Events, &item.RecipientsFailed, &item.RecipientsTotal); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

const retrySaveTimeout = 5 * time.Second

func (s *Service) RetryDelivery(ctx context.Context, principal authz.Principal, siteID int32, id int64) (DeliveryRecord, error) {
	if !authz.Can(principal, authz.ActionAlertsManage, siteID) {
		return DeliveryRecord{}, ErrForbidden
	}
	var record DeliveryRecord
	var encoded []byte
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `select l.id,l.alert_id,l.site_id,l.channel_id,l.channel_kind,l.channel_name,l.status,l.attempts,l.error_text,
			l.notification,l.fired_at,l.last_attempt_at,l.delivered_at,l.created_at,l.updated_at
			from alert_delivery_log l join sites s on s.id=l.site_id
			where l.id=$1 and l.site_id=$2 and s.org_id=$3 and s.deleted_at is null for update`, id, siteID, principal.OrgID)
		if err := row.Scan(&record.ID, &record.AlertID, &record.SiteID, &record.ChannelID, &record.ChannelKind, &record.ChannelName,
			&record.Status, &record.Attempts, &record.ErrorText, &encoded, &record.FiredAt, &record.LastAttemptAt, &record.DeliveredAt, &record.CreatedAt, &record.UpdatedAt); err != nil {
			return err
		}
		if record.Status != DeliveryFailed || record.AlertID < 0 { // an issue webhook has no alert to send again
			return ErrInvalid
		}
		if err := json.Unmarshal(encoded, &record.Notification); err != nil {
			return fmt.Errorf("decode recorded notification: %w", err)
		}
		command, err := tx.Exec(ctx, `update alert_delivery_log set status='pending',error_text='',updated_at=$2 where id=$1 and status='failed'`, id, s.now())
		if err != nil {
			return err
		}
		if command.RowsAffected() != 1 {
			return ErrInvalid
		}
		return nil
	})
	if err != nil {
		return DeliveryRecord{}, err
	}

	channel, deliveryErr := s.deliveryChannel(ctx, record.ChannelID, principal.OrgID)
	if errors.Is(deliveryErr, pgx.ErrNoRows) {
		deliveryErr = errors.New("delivery channel was deleted")
	} else if deliveryErr != nil {
		slog.Error("read notification channel", "channel_id", record.ChannelID, "error", deliveryErr)
		deliveryErr = ErrChannelUnreadable
	}
	if deliveryErr == nil && !channel.Enabled {
		deliveryErr = errors.New("delivery channel is disabled")
	}
	if deliveryErr == nil && s.deliverer == nil {
		deliveryErr = errors.New("alert delivery is unavailable")
	}
	if deliveryErr == nil && channel.Kind == ChannelEmail {
		channel.SentTo, deliveryErr = s.SentTo(ctx, record.AlertID, channel.ID, record.FiredAt)
		if deliveryErr != nil {
			slog.Error("read who has the email", "delivery_id", record.ID, "error", deliveryErr)
			deliveryErr = errors.New("it could not be read who already has the email")
		}
	}
	if deliveryErr == nil {
		// The last email starts early enough to end before the request does. One
		// that is cut off could arrive twice.
		channel.Allowance = &mail.Allowance{Start: mail.RequestTimeout / 2, Each: mail.RequestTimeout}
		sendCtx, cancel := context.WithTimeout(ctx, mail.RequestTimeout)
		deliveryErr = s.deliverer.Deliver(sendCtx, channel, record.Notification)
		cancel()
	}
	record.Attempts++
	record.Status = DeliverySucceeded
	record.ErrorText = ""
	var failure DeliveryFailure
	if deliveryErr != nil {
		failure = describeFailure(channel, deliveryErr)
		record.Status = DeliveryFailed
		record.ErrorText = failure.Text
	}
	now := s.now()
	record.LastAttemptAt = &now
	if record.Status == DeliverySucceeded {
		record.DeliveredAt = &now
	}
	// Save the result also when the person has left the page. Otherwise the
	// delivery stays pending and cannot be retried again.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), retrySaveTimeout)
	defer cancel()
	err = s.store.Tx(saveCtx, func(tx pgx.Tx) error {
		_, err := tx.Exec(saveCtx, `update alert_delivery_log set status=$2,attempts=$3,error_text=$4,last_attempt_at=$5,
			delivered_at=case when $2='succeeded' then $5 else delivered_at end,updated_at=$5,
			sent_to=case when $2='succeeded' then null else sent_to end,
			recipients_failed=nullif($6,0),recipients_total=nullif($7,0) where id=$1 and status='pending'`,
			record.ID, record.Status, record.Attempts, record.ErrorText, now, failure.RecipientsFailed, failure.RecipientsTotal)
		if err != nil {
			return err
		}
		return audit.Write(saveCtx, tx, principal, "alert_delivery.retried", "alert_delivery", record.ID,
			map[string]any{"site_id": siteID, "status": record.Status, "channel_kind": record.ChannelKind})
	})
	return record, err
}

func (s *Service) ListTemplates(ctx context.Context, principal authz.Principal) ([]MessageTemplate, NotificationSettings, error) {
	if !authz.Can(principal, authz.ActionChannelsRead, 0) {
		return nil, NotificationSettings{}, ErrForbidden
	}
	byKind := make(map[ChannelKind]MessageTemplate)
	rows, err := s.store.Pool.Query(ctx, `select kind,subject_template,body_template,updated_at from notification_templates where org_id=$1`, principal.OrgID)
	if err != nil {
		return nil, NotificationSettings{}, err
	}
	for rows.Next() {
		var item MessageTemplate
		if err := rows.Scan(&item.Kind, &item.Subject, &item.Body, &item.UpdatedAt); err != nil {
			rows.Close()
			return nil, NotificationSettings{}, err
		}
		byKind[item.Kind] = item
	}
	rows.Close()
	items := make([]MessageTemplate, 0, len(channelKinds))
	for _, kind := range channelKinds {
		if item, ok := byKind[kind]; ok {
			items = append(items, item)
			continue
		}
		items = append(items, MessageTemplate{Kind: kind, IsDefault: true})
	}
	settings := NotificationSettings{HistoryRetentionDays: DefaultHistoryRetentionDays}
	err = s.store.Pool.QueryRow(ctx, `select history_retention_days from notification_settings where org_id=$1`, principal.OrgID).Scan(&settings.HistoryRetentionDays)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return items, settings, err
}

func (s *Service) SaveTemplate(ctx context.Context, principal authz.Principal, kind ChannelKind, input TemplateInput) (MessageTemplate, error) {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) {
		return MessageTemplate{}, ErrForbidden
	}
	if _, err := checkTemplate(kind, input, sampleNotification(s.now())); err != nil {
		return MessageTemplate{}, err
	}
	var item MessageTemplate
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `insert into notification_templates(org_id,kind,subject_template,body_template)
			values($1,$2,$3,$4) on conflict(org_id,kind) do update set subject_template=$3,body_template=$4,updated_at=now()
			returning kind,subject_template,body_template,updated_at`, principal.OrgID, kind, input.Subject, input.Body).
			Scan(&item.Kind, &item.Subject, &item.Body, &item.UpdatedAt); err != nil {
			return err
		}
		return audit.Write(ctx, tx, principal, "notification_template.updated", "notification_template", 0, map[string]any{"kind": kind})
	})
	return item, err
}

func (s *Service) ResetTemplate(ctx context.Context, principal authz.Principal, kind ChannelKind) (MessageTemplate, error) {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) || !validChannelKind(kind) {
		return MessageTemplate{}, ErrForbidden
	}
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from notification_templates where org_id=$1 and kind=$2`, principal.OrgID, kind); err != nil {
			return err
		}
		return audit.Write(ctx, tx, principal, "notification_template.reset", "notification_template", 0, map[string]any{"kind": kind})
	})
	return MessageTemplate{Kind: kind, IsDefault: true}, err
}

// PreviewTemplate shows an alert of a metric rule with a template, or with an empty
// body without one. Send test sends the same, except to webhook channels.
func (s *Service) PreviewTemplate(_ context.Context, principal authz.Principal, kind ChannelKind, input TemplateInput) (RenderedMessage, error) {
	if !authz.Can(principal, authz.ActionChannelsRead, 0) {
		return RenderedMessage{}, ErrForbidden
	}
	sample := withLink(sampleNotification(s.now()), "https://stats.example.com")
	if input.Body == "" && validChannelKind(kind) {
		return renderDefault(kind, sample)
	}
	if _, err := checkTemplate(kind, input, sample); err != nil {
		return RenderedMessage{}, err
	}
	message, _, err := renderMessage(DeliveryChannel{Kind: kind, Template: input}, sample)
	return message, err
}

func (s *Service) SaveSettings(ctx context.Context, principal authz.Principal, retentionDays int) (NotificationSettings, error) {
	if !authz.Can(principal, authz.ActionChannelsManage, 0) {
		return NotificationSettings{}, ErrForbidden
	}
	if retentionDays < minHistoryRetentionDays || retentionDays > maxHistoryRetentionDays {
		return NotificationSettings{}, ErrInvalid
	}
	err := s.store.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into notification_settings(org_id,history_retention_days) values($1,$2)
			on conflict(org_id) do update set history_retention_days=$2,updated_at=now()`, principal.OrgID, retentionDays); err != nil {
			return err
		}
		return audit.Write(ctx, tx, principal, "notification_settings.updated", "organization", principal.OrgID,
			map[string]any{"history_retention_days": retentionDays})
	})
	return NotificationSettings{HistoryRetentionDays: retentionDays}, err
}

// PurgeHistory deletes what is older than the retention. The row of an issue webhook
// counts from its last failure, because it stays the same row for all of them.
func (s *Service) PurgeHistory(ctx context.Context, now time.Time) (int64, error) {
	command, err := s.store.Pool.Exec(ctx, `with doomed as (
		select l.id from alert_delivery_log l left join notification_settings n on n.org_id=l.org_id
		where l.created_at < $1::timestamptz - make_interval(days => coalesce(n.history_retention_days,30)::int)
		and (l.alert_id>=0 or l.updated_at < $1::timestamptz - make_interval(days => coalesce(n.history_retention_days,30)::int))
		order by l.created_at,l.id limit 5000 for update of l skip locked
	) delete from alert_delivery_log l using doomed where l.id=doomed.id`, now)
	if err != nil {
		return 0, fmt.Errorf("purge notification history: %w", err)
	}
	return command.RowsAffected(), nil
}

func (s *Service) RetentionJob() scheduler.Job {
	return scheduler.Job{Name: "notification-history-retention", Every: time.Hour, Run: func(ctx context.Context) error {
		_, err := s.PurgeHistory(ctx, s.now())
		return err
	}}
}

// sampleNotification is what previews show and Send test sends to people: a metric
// rule that fired. The fields of an issue are there for customized templates; without an
// issue id the default message does not use them.
func sampleNotification(now time.Time) Notification {
	to := now.UTC().Truncate(time.Minute)
	return Notification{
		Kind: AlertRule, Value: 125, Threshold: 100, From: to.Add(-time.Hour), To: to, FiredAt: now,
		App: &AppNotification{
			AppName: "Test project", Metric: MetricErrorCount, Op: "above", Release: "1.4.0", IssueURL: "/",
			IssueTitle: "Test issue", IssueKind: "error", IssueLevel: "error", Events: 125, Baseline: 20,
		},
		Rule: &RuleNotification{Name: "Test notification", TriggerType: TriggerMetric, Severity: severityCritical, Status: ruleStatusFiring},
	}
}
