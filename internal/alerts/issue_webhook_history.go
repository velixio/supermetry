package alerts

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrChannelUnreadable stands for every error of loading a channel, such as
// settings that cannot be decrypted. The log has the cause.
var ErrChannelUnreadable = errors.New("the channel could not be read")

// What a row of the notification history is about.
const (
	SourceAlert        = "alert"
	SourceIssueWebhook = "issue_webhook"
)

// Issue webhooks share the table of the history with alerts. Their rows have the
// negative ID of the site as alert_id, so they belong to no alert, and one fixed time
// as fired_at: with the unique key of the table this is one row for each site and
// channel, however many events fail. Their notification has the number of events and an
// alert_id that is no number. A version that does not know these rows can list them,
// but not send them again as an alert.
const issueWebhookFiredAt = "1970-01-01T00:00:00Z"

// RecordIssueWebhookFailure notes that a channel did not get an issue event and will
// not get it. The cause must not have content of the issue.
func (s *Service) RecordIssueWebhookFailure(ctx context.Context, siteID int32, channelID int64, attempts int, cause error, at time.Time) error {
	channels, err := s.DeliveryChannels(ctx, []int64{channelID})
	if err != nil {
		return err
	}
	if len(channels) == 0 {
		return nil // deleted meanwhile
	}
	channel := channels[0]
	if channel.Unreadable {
		// Without its settings no secret can be taken out of the cause.
		cause = ErrChannelUnreadable
	}
	failure := describeFailure(channel, cause)
	if _, err := s.store.Pool.Exec(ctx, `insert into alert_delivery_log
		(org_id,site_id,alert_id,channel_id,channel_kind,channel_name,status,attempts,error_text,notification,fired_at,last_attempt_at,updated_at,recipients_failed,recipients_total)
		select org_id,id,-id::bigint,$2,$3,$4,'failed',$5,$6,'{"alert_id":"issue webhook","events":1}',$7::text::timestamptz,$8,$8,nullif($10,0),nullif($11,0) from sites where id=$1 and org_id=$9
		on conflict(alert_id,channel_id,fired_at) do update set
		channel_kind=excluded.channel_kind,channel_name=excluded.channel_name,attempts=excluded.attempts,error_text=excluded.error_text,
		notification=jsonb_set(alert_delivery_log.notification,'{events}',to_jsonb((alert_delivery_log.notification->>'events')::bigint+1)),
		last_attempt_at=excluded.last_attempt_at,updated_at=excluded.updated_at,
		recipients_failed=excluded.recipients_failed,recipients_total=excluded.recipients_total`,
		siteID, channelID, channel.Kind, channel.Name, attempts, failure.Text, issueWebhookFiredAt, at, channel.OrgID,
		failure.RecipientsFailed, failure.RecipientsTotal); err != nil {
		return fmt.Errorf("record issue webhook failure: %w", err)
	}
	return nil
}
