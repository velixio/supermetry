package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
		"/slack": {"mrkdwn": false, "text": "Issue created in My_shop: Error: &lt;!channel&gt; 'a' &amp; @everyone [text](https://example.test/a_b)" + link},
		"/discord": {"content": `Issue created in My\_shop: Error: \<!channel\> 'a' & @` + "\u200b" + `everyone \[text\]\(https://example.test/a_b\)` + link,
			"allowed_mentions": map[string]any{"parse": []any{}}},
		"/telegram": {"chat_id": "-100123", "text": "Issue created in My_shop: Error: <!channel> 'a' & @\u200beveryone [text](https://example.test/a_b)" + link},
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
