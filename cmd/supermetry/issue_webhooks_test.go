package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"supermetry/internal/alerts"
	"supermetry/internal/appissues"
	"supermetry/internal/db"
	"supermetry/internal/platform/mail"
	"supermetry/internal/testpg"
)

type channelMap map[int64]alerts.DeliveryChannel

func (m channelMap) DeliveryChannels(_ context.Context, ids []int64) ([]alerts.DeliveryChannel, error) {
	var out []alerts.DeliveryChannel
	for _, id := range ids {
		out = append(out, m[id])
	}
	return out, nil
}

// One issue is one PagerDuty incident: it opens and closes with the issue, also
// when a message is sent late.
func TestIssueWebhooksOfPagerDuty(t *testing.T) {
	type event struct {
		Action string `json:"event_action"`
		Key    string `json:"dedup_key"`
		Links  []struct {
			Href string `json:"href"`
		} `json:"links"`
		Payload struct {
			Summary  string `json:"summary"`
			Severity string `json:"severity"`
		} `json:"payload"`
	}
	var got []event
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		got = append(got, e)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer sink.Close()
	d := alerts.NewDispatcher(nil, alerts.NewWebhookClient(alerts.WebhookOptions{AllowPrivate: true}), nil)
	d.SetPagerDuty(sink.URL, "")
	sender := issueWebhookSender{channels: channelMap{1: {Kind: alerts.ChannelPagerDuty, Enabled: true, RoutingKey: strings.Repeat("a", 32)}}, dispatcher: d}
	const link = "https://stats.example.test/app/org/shop/issues/5"
	for _, c := range []struct{ kind, status, level, action, severity string }{
		{"created", "open", "error", "trigger", "error"},
		{"created", "open", "fatal", "trigger", "critical"},
		{"escalated", "open", "info", "trigger", "info"},
		{"regressed", "regressed", "warning", "trigger", "warning"},
		{"resolved", "resolved", "error", "resolve", ""},
		{"created", "resolved", "error", "resolve", ""}, // sent again after the issue was resolved
		{"resolved", "regressed", "error", "", ""},      // sent again after the issue came back
	} {
		got = nil
		m := appissues.WebhookMessage{Type: c.kind, Subject: "Issue " + c.kind + ": E", Text: "Issue " + c.kind + " in Shop: E\n" + link,
			Payload: appissues.WebhookPayload{Type: c.kind, Issue: appissues.WebhookIssue{ID: 5, Status: c.status, Level: c.level, URL: link}}}
		if err := sender.Send(context.Background(), 1, m); err != nil {
			t.Fatal(err)
		}
		if c.action == "" {
			if len(got) != 0 {
				t.Errorf("%+v: sent %+v", c, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Action != c.action || got[0].Key != "supermetry-issue-5" || got[0].Payload.Severity != c.severity {
			t.Errorf("%+v: sent %+v", c, got)
			continue
		}
		if c.action == "trigger" && (got[0].Payload.Summary != "Issue "+c.kind+" in Shop: E" || len(got[0].Links) != 1 || got[0].Links[0].Href != link) {
			t.Errorf("%+v: sent %+v", c, got)
		}
	}
}

// PagerDuty's documentation says to send again after 429, 5xx and network errors, and
// not after 400.
func TestIssueWebhooksThatPagerDutyRefuses(t *testing.T) {
	m := appissues.WebhookMessage{Type: "created", Text: "Issue created", Payload: appissues.WebhookPayload{Issue: appissues.WebhookIssue{ID: 5, Status: "open"}}}
	for status, final := range map[int]bool{http.StatusBadRequest: true, http.StatusForbidden: true, http.StatusTooManyRequests: false, http.StatusInternalServerError: false, http.StatusServiceUnavailable: false, 0: false} {
		sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if status == 0 {
				panic(http.ErrAbortHandler) // the connection breaks
			}
			w.WriteHeader(status)
		}))
		d := alerts.NewDispatcher(nil, alerts.NewWebhookClient(alerts.WebhookOptions{AllowPrivate: true}), nil)
		d.SetPagerDuty(sink.URL, "")
		sender := issueWebhookSender{channels: channelMap{1: {Kind: alerts.ChannelPagerDuty, Enabled: true, RoutingKey: strings.Repeat("a", 32)}}, dispatcher: d}
		err := sender.Send(context.Background(), 1, m)
		sink.Close()
		if err == nil || errors.Is(err, appissues.ErrRefused) != final || strings.Contains(err.Error(), strings.Repeat("a", 32)) {
			t.Errorf("status %d: %v, want final %t", status, err, final)
		}
	}
}

// A server that dies after sending and before it saves that sends the event again
// after the start. The key is the same, so PagerDuty keeps it one incident.
func TestIssueWebhookSentTwiceIsOneIncident(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,slug,timezone,retention_class,kind) overriding system value values(7,1,'appsite00001','Shop','shop','UTC',30,'app');
insert into app_issues(id,site_id,fingerprint,kind,title,first_seen,last_seen,event_count) overriding system value values(5,7,'a','crash','E',now(),now(),1);
insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at) values(7,5,'created','{1}',now(),now())`); err != nil {
		t.Fatal(err)
	}
	var got []string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e struct {
			Action string `json:"event_action"`
			Key    string `json:"dedup_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		got = append(got, e.Action+" "+e.Key)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer sink.Close()
	d := alerts.NewDispatcher(nil, alerts.NewWebhookClient(alerts.WebhookOptions{AllowPrivate: true}), nil)
	d.SetPagerDuty(sink.URL, "")
	sender := issueWebhookSender{channels: channelMap{1: {Kind: alerts.ChannelPagerDuty, Enabled: true, RoutingKey: strings.Repeat("a", 32)}}, dispatcher: d}
	now := time.Now()
	for range 2 {
		now = now.Add(time.Hour)
		if err := appissues.New(pool, func() time.Time { return now }).DeliverWebhooks(ctx, sender, ""); err != nil {
			t.Fatal(err)
		}
		// What the row looked like before the result was saved.
		if _, err := pool.Exec(ctx, `update app_issue_webhook_outbox set channel_ids='{1}', attempts=0, done_at=null, next_at=$1`, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[0] != "trigger supermetry-issue-5" || got[1] != got[0] {
		t.Fatalf("sent %q", got)
	}
}

type fakeHistory []string

func (h *fakeHistory) RecordIssueWebhookFailure(_ context.Context, siteID int32, channelID int64, attempts int, cause error, _ time.Time) error {
	*h = append(*h, fmt.Sprintf("%d/%d/%d: %v", siteID, channelID, attempts, cause))
	return nil
}

// The history says why, without the text of the issue.
func TestRefusedIssueWebhookIsInTheHistory(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,slug,timezone,retention_class,kind) overriding system value values(7,1,'appsite00001','Shop','shop','UTC',30,'app');
insert into app_issues(id,site_id,fingerprint,kind,title,first_seen,last_seen,event_count) overriding system value values(5,7,'a','crash','Private title',now(),now(),1);
insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at) values(7,5,'created','{1}',now(),now())`); err != nil {
		t.Fatal(err)
	}
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }))
	defer sink.Close()
	d := alerts.NewDispatcher(nil, alerts.NewWebhookClient(alerts.WebhookOptions{AllowPrivate: true}), nil)
	d.SetPagerDuty(sink.URL, "")
	history := &fakeHistory{}
	sender := issueWebhookSender{channels: channelMap{1: {Kind: alerts.ChannelPagerDuty, Enabled: true, RoutingKey: strings.Repeat("a", 32)}}, dispatcher: d, history: history}
	if err := appissues.New(pool, func() time.Time { return time.Now().Add(time.Minute) }).DeliverWebhooks(ctx, sender, ""); err != nil {
		t.Fatal(err)
	}
	if len(*history) != 1 || (*history)[0] != "7/1/1: PagerDuty rejected the event with status 400" {
		t.Fatalf("history = %q", *history)
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An issue event travels from the outbox to a local receiver per channel kind:
// chat channels show the title as written, webhook receivers get it unchanged.
func TestIssueWebhookTextPerChannel(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const title = "Error: <!channel> 'a' & @everyone\n[text](https://example.test/a_b)"
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,slug,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','My_shop','my-shop','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_issues(id,site_id,fingerprint,kind,title,first_seen,last_seen,event_count) overriding system value
values(5,7,'a','crash',$1,now(),now(),1)`, title); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at) values(7,5,'created','{1,2,3,4,5}',now(),now())`); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got[r.URL.Path] = string(body)
	}))
	defer sink.Close()
	telegram := alerts.NewTelegramClient(alerts.TelegramOptions{Transport: transport(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		got["/telegram"] = string(body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})})
	mailer := &mail.Fake{}
	sender := issueWebhookSender{
		channels: channelMap{
			1: {Kind: alerts.ChannelSlack, Enabled: true, URL: sink.URL + "/slack"},
			2: {Kind: alerts.ChannelDiscord, Enabled: true, URL: sink.URL + "/discord"},
			3: {Kind: alerts.ChannelTelegram, Enabled: true, BotToken: "123456:fake-token-value-for-tests", ChatID: "-100123"},
			4: {Kind: alerts.ChannelWebhook, Enabled: true, URL: sink.URL + "/webhook"},
			5: {Kind: alerts.ChannelEmail, Enabled: true, Recipients: []string{"a@example.test"}},
		},
		dispatcher: alerts.NewDispatcher(mailer, alerts.NewWebhookClient(alerts.WebhookOptions{AllowPrivate: true}), telegram),
	}
	svc := appissues.New(pool, func() time.Time { return time.Now().Add(time.Minute) })
	if err := svc.DeliverWebhooks(ctx, sender, "https://stats.example.test"); err != nil {
		t.Fatal(err)
	}

	const link = "\nhttps://stats.example.test/app/org/my-shop/issues/5"
	for path, want := range map[string]map[string]any{
		"/slack": {"mrkdwn": false, "unfurl_links": false, "unfurl_media": false, "text": "Issue created in My_shop: Error: &lt;!channel&gt; 'a' &amp; @everyone [text](https://example.test/a_b)" + link},
		"/discord": {"content": `Issue created in My\_shop: Error: \<!channel\> 'a' & @` + "\u200b" + `everyone \[text\]\(https://example.test/a_b\)` + link,
			"allowed_mentions": map[string]any{"parse": []any{}}, "flags": 4},
		"/telegram": {"chat_id": "-100123", "link_preview_options": map[string]any{"is_disabled": true}, "text": "Issue created in My_shop: Error: <!channel> 'a' & @\u200beveryone [text](https://example.test/a_b)" + link},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(got[path]), &body); err != nil {
			t.Fatalf("%s: %v in %q", path, err, got[path])
		}
		a, _ := json.Marshal(body)
		b, _ := json.Marshal(want)
		if string(a) != string(b) {
			t.Errorf("%s body\n got %s\nwant %s", path, a, b)
		}
	}
	var hook appissues.WebhookPayload
	if err := json.Unmarshal([]byte(got["/webhook"]), &hook); err != nil || hook.Issue.Title != title {
		t.Errorf("webhook title = %q, %v; want it unchanged", hook.Issue.Title, err)
	}
	if len(mailer.Sent) != 1 || strings.ContainsAny(mailer.Sent[0].Subject, "\r\n") || !strings.Contains(mailer.Sent[0].Text, "<!channel> 'a' & @everyone [text]") {
		t.Errorf("mail = %+v", mailer.Sent)
	}
}

type brokenChannels struct{}

func (brokenChannels) DeliveryChannels(context.Context, []int64) ([]alerts.DeliveryChannel, error) {
	return nil, errors.New("the raw cause")
}

func TestIssueWebhookOfAChannelThatCannotBeRead(t *testing.T) {
	err := issueWebhookSender{channels: brokenChannels{}}.Send(context.Background(), 1, appissues.WebhookMessage{Type: "created"})
	if !errors.Is(err, alerts.ErrChannelUnreadable) || strings.Contains(err.Error(), "raw") || errors.Is(err, appissues.ErrRefused) {
		t.Fatalf("Send() = %v", err)
	}
}

// inboxes is a mail server that refuses some addresses.
type inboxes struct {
	refused map[string]bool
	got     map[string]int
}

func (*inboxes) Enabled() bool { return true }

func (m *inboxes) Send(_ context.Context, message mail.Message) error {
	if m.refused[message.To] {
		return fmt.Errorf("set SMTP recipient: %w", &textproto.Error{Code: 550, Msg: "<" + message.To + "> unknown"})
	}
	m.got[message.To]++
	return nil
}

type countingHistory struct{ causes []error }

func (h *countingHistory) RecordIssueWebhookFailure(_ context.Context, _ int32, _ int64, _ int, cause error, _ time.Time) error {
	h.causes = append(h.causes, cause)
	return nil
}

// Each recipient of an email channel gets an issue event once, whatever happens to
// the other addresses, channels and attempts.
func TestIssueWebhookEmailsGoToEachRecipientOnce(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,slug,timezone,retention_class,kind) overriding system value values(7,1,'appsite00001','Shop','shop','UTC',30,'app');
insert into app_issues(id,site_id,fingerprint,kind,title,first_seen,last_seen,event_count) overriding system value values(5,7,'a','crash','E',now(),now(),1);
insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at) values(7,5,'created','{1,2}',now(),now())`); err != nil {
		t.Fatal(err)
	}
	mailer := &inboxes{refused: map[string]bool{"wrong@example.test": true, "late@example.test": true}, got: map[string]int{}}
	history := &countingHistory{}
	sender := issueWebhookSender{channels: channelMap{
		1: {ID: 1, Kind: alerts.ChannelEmail, Enabled: true, Recipients: []string{"wrong@example.test", "a@example.test", "late@example.test"}},
		2: {ID: 2, Kind: alerts.ChannelEmail, Enabled: true, Recipients: []string{"a@example.test", "late@example.test"}},
	}, dispatcher: alerts.NewDispatcher(mailer, nil, nil), history: history}
	now := time.Now()
	for i := range 8 {
		if i == 2 {
			delete(mailer.refused, "late@example.test")
		}
		now = now.Add(time.Hour)
		if err := appissues.New(pool, func() time.Time { return now }).DeliverWebhooks(ctx, sender, ""); err != nil {
			t.Fatal(err)
		}
	}
	// Both channels have the two good addresses.
	if mailer.got["a@example.test"] != 2 || mailer.got["late@example.test"] != 2 {
		t.Errorf("got %v, want 2 each", mailer.got)
	}
	var failed *mail.RecipientsError
	if len(history.causes) != 1 || !errors.As(history.causes[0], &failed) || failed.Failed != 1 || failed.Total != 3 {
		t.Errorf("history = %v", history.causes)
	}
	var open, remembered int
	if err := pool.QueryRow(ctx, `select count(*) filter (where done_at is null), count(sent_to) from app_issue_webhook_outbox`).Scan(&open, &remembered); err != nil || open != 0 || remembered != 0 {
		t.Errorf("%d open, %d with addresses, %v", open, remembered, err)
	}
}

func TestIssueWebhookEmailWaitsForAStuckMailServer(t *testing.T) {
	sender := issueWebhookSender{channels: channelMap{1: {Kind: alerts.ChannelEmail, Enabled: true, Recipients: []string{"a@example.test"}}}, dispatcher: alerts.NewDispatcher(&mail.Fake{}, nil, nil)}
	for limit, want := range map[time.Duration]error{0: appissues.ErrPostponed, time.Minute: nil} {
		if err := sender.Send(context.Background(), 1, appissues.WebhookMessage{Type: "created", Emails: &mail.Allowance{Start: limit, Each: limit}}); !errors.Is(err, want) {
			t.Errorf("limit %s: %v", limit, err)
		} else if unsent := (*mail.RecipientsError)(nil); err != nil && (!errors.As(err, &unsent) || unsent.Failed != 1 || unsent.Total != 1) {
			t.Errorf("limit %s: %v does not say who has no email", limit, err)
		}
	}
}
