package appissues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/platform/mail"
)

// Webhook kinds a project can subscribe to.
const (
	WebhookCreated      = "created"
	WebhookResolved     = "resolved"
	WebhookRegressed    = "regressed"
	WebhookAssigned     = "assigned"
	WebhookEscalated    = "escalated"
	WebhookGitHubLinked = "github_linked"
)

// WebhookKinds lists every subscribable kind.
var WebhookKinds = []string{WebhookCreated, WebhookResolved, WebhookRegressed, WebhookAssigned, WebhookEscalated, WebhookGitHubLinked}

const (
	webhookBatch       = 20
	webhookMaxAttempts = 6
	// webhookLease is longer than one email or another channel can take, and starts
	// again with each of them.
	webhookLease       = 5 * time.Minute
	webhookBackoff     = 30 * time.Second
	webhookKeepDone    = 7 * 24 * time.Hour
	webhookSaveTimeout = 5 * time.Second
	// The emails that have to wait take no place of the batch, but no run goes
	// through more than webhookMaxWaiting of them. They are given up after
	// webhookMaxAge, when the mail server got as far as no recipient in that time.
	webhookMaxWaiting = 1000
	webhookMaxAge     = 24 * time.Hour
)

// webhookEmails is for all emails of one run.
var webhookEmails = mail.Allowance{Start: time.Minute, Each: time.Minute}

// ErrWaitedTooLong is why a waiting email is given up.
var ErrWaitedTooLong = errors.New("given up after 24 hours, because the mail server does not answer")

// WebhookSettings is a project's issue webhook setting: existing notification
// channels of its organisation and the event kinds sent to them.
type WebhookSettings struct {
	ChannelIDs []int64  `json:"channel_ids"`
	Kinds      []string `json:"kinds"`
}

// WebhookSettings reads a project's setting; an unset project has none.
func (s *Service) WebhookSettings(ctx context.Context, siteID int32) (WebhookSettings, error) {
	out := WebhookSettings{ChannelIDs: []int64{}, Kinds: []string{}}
	err := s.pool.QueryRow(ctx, `select channel_ids, kinds from app_issue_webhooks where site_id = $1`, siteID).Scan(&out.ChannelIDs, &out.Kinds)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("read issue webhooks: %w", err)
	}
	if out.ChannelIDs == nil {
		out.ChannelIDs = []int64{}
	}
	if out.Kinds == nil {
		out.Kinds = []string{}
	}
	return out, nil
}

// SetWebhookSettings replaces a project's setting. Every channel must belong
// to orgID; kinds are de-duplicated and sorted.
func (s *Service) SetWebhookSettings(ctx context.Context, orgID int64, siteID int32, in WebhookSettings) error {
	return s.setWebhookSettings(ctx, s.pool, orgID, siteID, in)
}

// SetWebhookSettingsTx is SetWebhookSettings inside the caller's transaction,
// so the audit row commits with the change.
func (s *Service) SetWebhookSettingsTx(ctx context.Context, tx pgx.Tx, orgID int64, siteID int32, in WebhookSettings) error {
	return s.setWebhookSettings(ctx, tx, orgID, siteID, in)
}

type execQuerier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s *Service) setWebhookSettings(ctx context.Context, q execQuerier, orgID int64, siteID int32, in WebhookSettings) error {
	kinds := []string{}
	for _, k := range in.Kinds {
		if !slices.Contains(WebhookKinds, k) {
			return invalid("unknown webhook kind %q", k)
		}
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	slices.Sort(kinds)
	ids := []int64{}
	for _, id := range in.ChannelIDs {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) > 10 {
		return invalid("at most 10 channels")
	}
	if len(ids) > 0 {
		var n int
		if err := q.QueryRow(ctx, `select count(*) from notification_channels where org_id = $1 and id = any($2)`, orgID, ids).Scan(&n); err != nil {
			return fmt.Errorf("check channels: %w", err)
		}
		if n != len(ids) {
			return invalid("every channel must be a notification channel of this organisation")
		}
	}
	if _, err := q.Exec(ctx, `insert into app_issue_webhooks (site_id, channel_ids, kinds, updated_at) values ($1, $2, $3, $4)
on conflict (site_id) do update set channel_ids = excluded.channel_ids, kinds = excluded.kinds, updated_at = excluded.updated_at`,
		siteID, ids, kinds, s.now()); err != nil {
		return fmt.Errorf("save issue webhooks: %w", err)
	}
	return nil
}

// webhookKind maps an activity row to the webhook kind it triggers, or "".
func webhookKind(kind string, data map[string]any) string {
	switch kind {
	case KindFirstSeen:
		return WebhookCreated
	case KindRegressed:
		return WebhookRegressed
	case KindAssigned:
		return WebhookAssigned
	case KindEscalated:
		return WebhookEscalated
	case KindGitHubLinked:
		if data["url"] != nil {
			return WebhookGitHubLinked
		}
	case KindStatus:
		if data["to"] == "resolved" {
			return WebhookResolved
		}
	}
	return ""
}

// enqueueWebhook adds an outbox row in the caller's transaction when the
// project subscribes to the kind. It is one statement and never delivers.
func enqueueWebhook(ctx context.Context, tx pgx.Tx, siteID int32, issueID int64, at time.Time, actor any, kind string) error {
	if _, err := tx.Exec(ctx, `insert into app_issue_webhook_outbox (site_id, issue_id, kind, actor_user_id, channel_ids, created_at, next_at)
select $1, $2, $3, $4::bigint, w.channel_ids, $5, $5 from app_issue_webhooks w
where w.site_id = $1 and $3 = any(w.kinds) and cardinality(w.channel_ids) > 0`, siteID, issueID, kind, actor, at); err != nil {
		return fmt.Errorf("queue issue webhook: %w", err)
	}
	return nil
}

// WebhookIssue is the issue part of a webhook payload.
type WebhookIssue struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Culprit   string    `json:"culprit"`
	Level     string    `json:"level"`
	Status    string    `json:"status"`
	URL       string    `json:"url"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	Events    int64     `json:"events"`
}

// WebhookActor says who caused the event: a user (name only when it is a
// plain display name) or the system.
type WebhookActor struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// WebhookPayload is the body sent to webhook channels. It carries no end-user
// data and no emails.
type WebhookPayload struct {
	Type  string       `json:"type"`
	Issue WebhookIssue `json:"issue"`
	Actor WebhookActor `json:"actor"`
}

// WebhookMessage is a payload with the plain text for chat and email channels.
type WebhookMessage struct {
	Type    string
	Subject string
	Text    string
	Payload WebhookPayload
	// SentTo remembers who of an email channel already has the message.
	SentTo *mail.SentTo
	// Emails is the time that the emails of this run have. When it says that they
	// wait, the sender returns ErrPostponed for an email channel.
	Emails *mail.Allowance
}

// WebhookSender delivers a message to one notification channel. The adapter
// signs webhook channels like alert webhooks. An error that wraps ErrRefused is
// final for this message and channel; after any other the channel is tried again.
type WebhookSender interface {
	Send(ctx context.Context, channelID int64, m WebhookMessage) error
}

// WebhookFailures is an optional part of a WebhookSender: it hears of each message that
// a channel did not get and will not get. The cause has no content of the issue.
type WebhookFailures interface {
	WebhookFailed(ctx context.Context, siteID int32, channelID int64, attempts int, cause error, at time.Time) error
}

// ErrPostponed marks a message that was not tried. It uses up no attempt. The error can
// also wrap a mail.RecipientsError for the case that the message is given up.
var ErrPostponed = errors.New("message postponed")

// ErrRefused marks a message that the receiver will not accept later either.
var ErrRefused = errors.New("message refused")

type outboxRow struct {
	id, siteID, issueID int64
	kind                string
	actor               *int64
	channels            []int64
	attempts            int
	sentTo              [][]byte
	created             time.Time
}

// DeliverWebhooks sends the due outbox rows once. The channels of a row are
// independent: one that has the message, or refused it for good, leaves the row at
// once, so a failure of another one and a restart do not repeat it. Only a server
// that dies between sending and that change repeats one channel. The channels that
// are left are tried again with growing delays (30 s, 1 min, 2 min, ...) and dropped
// after six attempts. Emails that the run has no time for wait without an attempt and
// are given up after a day. baseURL prefixes the issue link in payloads.
func (s *Service) DeliverWebhooks(ctx context.Context, sender WebhookSender, baseURL string) error {
	now := s.now()
	var errs []error
	run := webhookRun{emails: webhookEmails, now: now}
	for sent, waiting := 0, 0; sent < webhookBatch && waiting < webhookMaxWaiting; {
		// One row at a time, so that slow receivers of one do not use up the lease
		// of the others.
		r, ok, err := s.claimWebhook(ctx, &run)
		if err != nil {
			errs = append(errs, err)
			break
		}
		if !ok {
			break
		}
		waits, err := s.deliverWebhook(ctx, sender, baseURL, r, &run)
		if err != nil {
			errs = append(errs, err)
		}
		if waits {
			waiting++
		} else {
			sent++
		}
	}
	if _, err := s.pool.Exec(ctx, `delete from app_issue_webhook_outbox where done_at < $1`, now.Add(-webhookKeepDone)); err != nil {
		errs = append(errs, fmt.Errorf("purge webhook outbox: %w", err))
	}
	return errors.Join(errs...)
}

// webhookRun is one run of DeliverWebhooks.
type webhookRun struct {
	now    time.Time
	emails mail.Allowance
	silent *bool // see giveUp
}

// giveUp reports whether the emails that wait and are too old are given up in this
// run: only when the mail server got as far as no recipient for that long. Otherwise
// each still gets its turn.
func (s *Service) giveUp(ctx context.Context, run *webhookRun) (bool, error) {
	if !run.emails.Waits() {
		return false, nil
	}
	if run.silent == nil {
		var silent bool
		if err := s.pool.QueryRow(ctx, `select not exists(select 1 from app_issue_webhook_outbox where email_heard_at > $1)`, run.now.Add(-webhookMaxAge)).Scan(&silent); err != nil {
			return false, fmt.Errorf("read the times of webhook emails: %w", err)
		}
		run.silent = &silent
	}
	return *run.silent, nil
}

// claimWebhook takes the next row that was due when the run began. While emails wait it
// leaves out those that have only emails. They keep their time, so the one that has
// waited longest is the first when emails go on. Those that are too old are given up.
func (s *Service) claimWebhook(ctx context.Context, run *webhookRun) (r outboxRow, ok bool, err error) {
	giveUp, err := s.giveUp(ctx, run)
	if err != nil {
		return r, false, err
	}
	err = s.pool.QueryRow(ctx, `update app_issue_webhook_outbox set next_at = $2
where id = (select id from app_issue_webhook_outbox o where done_at is null and next_at <= $1
  and (not $3 or ($5 and created_at <= $4) or exists(select 1 from notification_channels c where c.id = any(o.channel_ids) and c.kind <> 'email'))
  order by next_at, id limit 1 for update skip locked)
returning id, site_id, issue_id, kind, actor_user_id, channel_ids, attempts, coalesce(sent_to, '{}'), created_at`, run.now, s.now().Add(webhookLease), run.emails.Waits(), run.now.Add(-webhookMaxAge), giveUp).
		Scan(&r.id, &r.siteID, &r.issueID, &r.kind, &r.actor, &r.channels, &r.attempts, &r.sentTo, &r.created)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("claim webhook: %w", err)
	}
	return r, true, nil
}

// deliverWebhook sends one row to the channels that are left in it. waits says that
// it has only emails, and that none was tried.
func (s *Service) deliverWebhook(ctx context.Context, sender WebhookSender, baseURL string, r outboxRow, run *webhookRun) (waits bool, err error) {
	msg, ok, failed := s.webhookMessage(ctx, r, baseURL)
	causes := map[int64]error{}
	postponed := []int64{}
	unsent := map[int64]error{}
	tried := false
	if failed != nil {
		for _, ch := range r.channels {
			causes[ch] = errors.New("the message could not be built")
		}
	}
	if failed == nil && ok {
		for _, ch := range r.channels {
			msg.SentTo = mail.NewSentTo(fmt.Sprintf("issue webhook:%d:%d", r.id, ch), r.sentTo, func(ctx context.Context, key []byte) error {
				_, err := s.pool.Exec(ctx, `update app_issue_webhook_outbox set sent_to = array_append(sent_to, $2), next_at = $3 where id = $1`, r.id, key, s.now().Add(webhookLease))
				return err
			})
			msg.Emails = &run.emails
			heard := run.emails.Heard()
			err := sender.Send(ctx, ch, msg)
			if errors.Is(err, ErrPostponed) {
				postponed = append(postponed, ch)
				unsent[ch] = ErrWaitedTooLong
				if some := (*mail.RecipientsError)(nil); errors.As(err, &some) {
					unsent[ch] = some
				}
				continue
			}
			tried = true
			if run.emails.Heard() > heard {
				if err := s.saveWebhook(ctx, `update app_issue_webhook_outbox set email_heard_at = $2 where id = $1`, r.id, s.now()); err != nil {
					slog.Error("save the time of a webhook email", "outbox_id", r.id, "error", err)
				}
			}
			if mail.GotOn(err) {
				postponed = append(postponed, ch)
				continue
			}
			if err != nil && ctx.Err() != nil {
				return false, ctx.Err() // the server stops: the rest is due again after the lease
			}
			if err != nil && !errors.Is(err, ErrRefused) {
				failed = errors.Join(failed, fmt.Errorf("channel %d: %w", ch, err))
				causes[ch] = err
				if err := s.saveWebhook(ctx, `update app_issue_webhook_outbox set next_at = $2 where id = $1`, r.id, s.now().Add(webhookLease)); err != nil {
					return false, err
				}
				continue
			}
			if err != nil {
				slog.Warn("issue webhook refused", "outbox_id", r.id, "kind", r.kind, "channel_id", ch, "error", err)
				reportWebhook(ctx, sender, r, ch, err, s.now())
			}
			if err := s.saveWebhook(ctx, `update app_issue_webhook_outbox set channel_ids = array_remove(channel_ids, $2), next_at = $3 where id = $1`,
				r.id, ch, s.now().Add(webhookLease)); err != nil {
				return false, err
			}
		}
	}
	now := s.now()
	if failed != nil && r.attempts+1 < webhookMaxAttempts {
		return false, s.saveWebhook(ctx, `update app_issue_webhook_outbox set attempts = attempts + 1, next_at = $2 where id = $1`, r.id, now.Add(webhookBackoff<<r.attempts))
	}
	if failed != nil {
		slog.Warn("issue webhook dropped", "outbox_id", r.id, "kind", r.kind, "error", failed)
		for ch, cause := range causes {
			reportWebhook(ctx, sender, r, ch, cause, now)
		}
	}
	giveUp, err := s.giveUp(ctx, run)
	if err != nil {
		return false, err // the row is due again after the lease
	}
	if len(postponed) > 0 && !tried && giveUp && now.Sub(r.created) >= webhookMaxAge {
		slog.Warn("issue webhook dropped", "outbox_id", r.id, "kind", r.kind, "error", ErrWaitedTooLong)
		r.attempts-- // reportWebhook counts one that just failed, and here none was made
		for _, ch := range postponed {
			reportWebhook(ctx, sender, r, ch, unsent[ch], now)
		}
		waits = true
	} else if len(postponed) > 0 {
		// Only these are left, because the others have the message or lost it. The
		// attempts of a lost one do not count for them.
		attempts := r.attempts
		if failed != nil {
			attempts = 0
		}
		return !tried, s.saveWebhook(ctx, `update app_issue_webhook_outbox set channel_ids = $2, next_at = $3, attempts = $4 where id = $1`, r.id, postponed, now.Add(webhookBackoff), attempts)
	}
	return waits, s.saveWebhook(ctx, `update app_issue_webhook_outbox set done_at = $2, attempts = attempts + 1, sent_to = null where id = $1`, r.id, now)
}

// reportWebhook tells the sender about a message that is lost. The delivery goes on
// without that: the log has the cause too.
func reportWebhook(ctx context.Context, sender WebhookSender, r outboxRow, channelID int64, cause error, at time.Time) {
	failures, ok := sender.(WebhookFailures)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookSaveTimeout)
	defer cancel()
	if err := failures.WebhookFailed(ctx, int32(r.siteID), channelID, r.attempts+1, cause, at); err != nil {
		slog.Warn("issue webhook failure not recorded", "outbox_id", r.id, "channel_id", channelID, "error", err)
	}
}

// saveWebhook records what was sent, also when the server is just being stopped.
func (s *Service) saveWebhook(ctx context.Context, query string, args ...any) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookSaveTimeout)
	defer cancel()
	if _, err := s.pool.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("save webhook delivery: %w", err)
	}
	return nil
}

// webhookMessage builds the payload from the issue as it is now. ok is false
// when the issue is gone (merged away or deleted): nothing to send.
func (s *Service) webhookMessage(ctx context.Context, r outboxRow, baseURL string) (WebhookMessage, bool, error) {
	var (
		p                  WebhookPayload
		orgSlug, siteSlug  string
		merged             *int64
		actorName          *string
		siteName, issueRef string
	)
	err := s.pool.QueryRow(ctx, `select i.title, i.culprit, i.level, i.status, i.first_seen, i.last_seen, i.event_count, i.merged_into,
  o.slug, s.slug, s.name, u.name
from app_issues i join sites s on s.id = i.site_id join orgs o on o.id = s.org_id left join users u on u.id = $2
where i.id = $1`, r.issueID, r.actor).Scan(&p.Issue.Title, &p.Issue.Culprit, &p.Issue.Level, &p.Issue.Status, &p.Issue.FirstSeen, &p.Issue.LastSeen, &p.Issue.Events, &merged,
		&orgSlug, &siteSlug, &siteName, &actorName)
	if errors.Is(err, pgx.ErrNoRows) {
		return WebhookMessage{}, false, nil
	}
	if err != nil {
		return WebhookMessage{}, false, fmt.Errorf("read issue for webhook: %w", err)
	}
	p.Type = r.kind
	p.Issue.ID = r.issueID
	issueRef = fmt.Sprintf("/app/%s/%s/issues/%d", orgSlug, siteSlug, r.issueID)
	p.Issue.URL = strings.TrimRight(baseURL, "/") + issueRef
	p.Actor = WebhookActor{Kind: "system"}
	if r.actor != nil {
		p.Actor.Kind = "user"
		// A display name that looks like an address is withheld.
		if actorName != nil && !strings.ContainsAny(*actorName, "@<>") {
			p.Actor.Name = *actorName
		}
	}
	title := strings.Join(strings.Fields(p.Issue.Title), " ")
	if len(title) > 200 {
		title = strings.ToValidUTF8(title[:200], "") // the cut can be inside a character
	}
	text := fmt.Sprintf("Issue %s in %s: %s\n%s", r.kind, siteName, title, p.Issue.URL)
	return WebhookMessage{Type: r.kind, Subject: fmt.Sprintf("Issue %s: %s", r.kind, title), Text: text, Payload: p}, true, nil
}
