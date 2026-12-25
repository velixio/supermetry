package alerts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/appmonitors"
	"supermetry/internal/platform/mail"
)

type fakeMonitorEvents []appmonitors.AlertEvent

func (f fakeMonitorEvents) AlertEvents(context.Context, appmonitors.AlertQuery) ([]appmonitors.AlertEvent, error) {
	return f, nil
}

// messageRig sends rule notices through stored channels and the real senders to
// local receivers.
type messageRig struct {
	*ruleFixture
	mailer     *mail.Fake
	dispatcher *Dispatcher
	channels   []int64
	mu         sync.Mutex
	bodies     map[string]string
}

func newMessageRig(t *testing.T) *messageRig {
	t.Helper()
	r := &messageRig{ruleFixture: newRuleFixture(t), mailer: &mail.Fake{}, bodies: map[string]string{}}
	r.source.site = AppSite{Name: "My_shop", OrgSlug: "acme", SiteSlug: "shop"}
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.bodies[req.URL.Path] = string(body)
		r.mu.Unlock()
		if req.URL.Path == "/pagerduty" {
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(sink.Close)
	telegram := NewTelegramClient(TelegramOptions{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.bodies["/telegram"] = string(body)
		r.mu.Unlock()
		return telegramResponse(http.StatusOK, `{"ok":true}`), nil
	})})
	r.dispatcher = NewDispatcher(r.mailer, NewWebhookClient(WebhookOptions{AllowPrivate: true}), telegram)
	r.dispatcher.SetPagerDuty(sink.URL+"/pagerduty", "https://stats.example.test/")
	r.channels = []int64{r.channelID}
	for _, in := range []ChannelInput{
		{Kind: ChannelSlack, Name: "Slack", URL: sink.URL + "/slack"},
		{Kind: ChannelDiscord, Name: "Discord", URL: sink.URL + "/discord"},
		{Kind: ChannelTelegram, Name: "Telegram", BotToken: "123456:fake-token-value-for-tests", ChatID: "-1001234567890"},
		{Kind: ChannelPagerDuty, Name: "Pager", RoutingKey: testRoutingKey},
		{Kind: ChannelWebhook, Name: "Webhook", URL: sink.URL + "/webhook"},
	} {
		channel, err := r.service.CreateChannel(context.Background(), r.principal, in)
		if err != nil {
			t.Fatal(err)
		}
		r.channels = append(r.channels, channel.ID)
	}
	return r
}

func (r *messageRig) eval() *RuleEvaluator {
	return NewRuleEvaluator(r.service, r.service, r.source, NewAppStore(r.pool), r.dispatcher, staticRegistryFor(r.ruleFixture), func() time.Time { return r.now })
}

func (r *messageRig) json(t *testing.T, path string) map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out map[string]any
	if err := json.Unmarshal([]byte(r.bodies[path]), &out); err != nil {
		t.Fatalf("%s: %v in %q", path, err, r.bodies[path])
	}
	return out
}

func (r *messageRig) lastMail(t *testing.T) mail.Message {
	t.Helper()
	if len(r.mailer.Sent) == 0 {
		t.Fatal("no mail")
	}
	return r.mailer.Sent[len(r.mailer.Sent)-1]
}

func TestNewIssueMessageOnEveryChannel(t *testing.T) {
	r := newMessageRig(t)
	r.newRule(t, "Check_out <errors>", Rule{Trigger: Trigger{Type: TriggerIssue, Issue: &IssueTrigger{On: []string{"new"}}}, Actions: chanAction(r.channels...)})
	r.source.newIssues = []AppIssue{{ID: 23, Title: "KeyError: 'a_b' <x>\r\nBcc: x@example.test", Kind: "error", Level: "error", Status: "open", Release: "1.4.0", Events: 1, FirstSeen: r.now}}
	if err := r.eval().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	const link = "https://stats.example.test/app/acme/shop/issues/23"
	const zw = "\u200b"
	m := r.lastMail(t)
	if want := "New issue in My_shop: KeyError: 'a_b' <x> Bcc: x@example.test"; m.Subject != want {
		t.Errorf("subject = %q, want %q", m.Subject, want)
	}
	plain := "New issue in My_shop: KeyError: 'a_b' <x> Bcc: x@example.test\nRule: Check_out <errors>\nRelease: 1.4.0\n" + link
	if m.Text != plain {
		t.Errorf("mail = %q, want %q", m.Text, plain)
	}
	if got, want := r.json(t, "/slack")["text"], "New issue in My_shop: KeyError: 'a_b' &lt;x&gt; Bcc: x@example.test\nRule: Check_out &lt;errors&gt;\nRelease: 1.4.0\n"+link; got != want {
		t.Errorf("slack = %q, want %q", got, want)
	}
	if got, want := r.json(t, "/discord")["content"], `New issue in My\_shop: KeyError: 'a\_b' \<x\> Bcc: x@`+zw+"example.test\nRule: Check\\_out \\<errors\\>\nRelease: 1.4.0\n<"+link+">"; got != want {
		t.Errorf("discord = %q, want %q", got, want)
	}
	if got, want := r.json(t, "/telegram")["text"], strings.Replace(plain, "@", "@"+zw, 1); got != want {
		t.Errorf("telegram = %q, want %q", got, want)
	}
	pd := r.json(t, "/pagerduty")
	if got, want := pd["payload"].(map[string]any)["summary"], "New issue in My_shop: KeyError: 'a_b' <x> Bcc: x@example.test (rule: Check_out <errors>)"; got != want {
		t.Errorf("pagerduty = %q, want %q", got, want)
	}
	if got := pd["links"].([]any)[0].(map[string]any)["href"]; got != link {
		t.Errorf("pagerduty link = %v", got)
	}
	hook := r.json(t, "/webhook")
	issue := hook["issue"].(map[string]any)
	if issue["url"] != "/app/acme/shop/issues/23" || issue["link"] != link || issue["title"] != r.source.newIssues[0].Title ||
		hook["project"] != "My_shop" || hook["reason"] != "new" || hook["message"] != plain || hook["value"] != float64(1) {
		t.Errorf("webhook = %+v", hook)
	}
}

func TestEventRuleMessages(t *testing.T) {
	r := newMessageRig(t)
	r.newRule(t, "Busy", Rule{Trigger: Trigger{Type: TriggerEvent, Event: &EventTrigger{Measure: "users", WindowMinutes: 30, Above: 10}}, Actions: chanAction(r.channelID)})
	r.source.counts = []IssueCount{{AppIssue: AppIssue{ID: 5, Title: "Timeout", Events: 40}, Count: 12}}
	if err := r.eval().Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "Frequent issue in My_shop: Timeout\n12 affected users in 30 minutes (rule: more than 10)\nRule: Busy\nhttps://stats.example.test/app/acme/shop/issues/5"
	if got := r.lastMail(t).Text; got != want {
		t.Errorf("mail = %q, want %q", got, want)
	}
}

func TestMetricRuleMessages(t *testing.T) {
	r := newMessageRig(t)
	ctx := context.Background()
	r.newRule(t, "Stability", Rule{
		Trigger: Trigger{Type: TriggerMetric, Metric: &MetricTrigger{Name: MetricCrashFreeSessions, Op: "below", Critical: 98, WindowMinutes: 1440}},
		Actions: chanAction(r.channels...),
	})
	src := &fakeMetrics{ratio: 0.965, sample: 500}
	if err := r.eval().SetMetricSource(src).Run(ctx); err != nil {
		t.Fatal(err)
	}
	const link = "https://stats.example.test/app/acme/shop/releases"
	hour := r.now.Truncate(time.Hour).Format("2006-01-02 15:04 UTC")
	m := r.lastMail(t)
	if want := "Crash-free sessions in My_shop: 96.5% (critical: below 98%)"; m.Subject != want ||
		m.Text != want+"\nWindow: 24 hours until "+hour+"\nRule: Stability\n"+link {
		t.Errorf("mail = %+v", m)
	}
	hook := r.json(t, "/webhook")
	metric := hook["metric"].(map[string]any)
	if hook["alert"] != "app_rule" || hook["value"] != 96.5 || hook["threshold"] != float64(98) || hook["message"] != m.Text || hook["link"] != link ||
		hook["project"] != "My_shop" || hook["status"] != "firing" || hook["severity"] != "critical" || metric["name"] != MetricCrashFreeSessions || metric["op"] != "below" {
		t.Errorf("webhook = %+v", hook)
	}
	src.ratio = 0.99
	r.now = r.now.Add(time.Minute)
	if err := r.eval().SetMetricSource(src).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := r.lastMail(t).Subject, "Resolved: Crash-free sessions in My_shop is back at 99% (rule: below 98%)"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
}

func TestMonitorRuleMessages(t *testing.T) {
	r := newMessageRig(t)
	ctx := context.Background()
	alert := r.newRule(t, "Jobs", Rule{Trigger: Trigger{Type: TriggerMonitor, Monitor: &MonitorTrigger{On: []string{"missed", "failed", "timeout"}}}, Actions: chanAction(r.channels...)})
	r.now = alert.CreatedAt.Add(time.Hour).UTC().Truncate(time.Second)
	expected := r.now.Add(-10 * time.Minute)
	events := fakeMonitorEvents{{ID: 1, MonitorID: 4, Slug: "nightly_sync", Environment: "production", Status: "missed", At: r.now.Add(-5 * time.Minute), ExpectedAt: &expected}}
	if err := r.eval().WithMonitors(events).Run(ctx); err != nil {
		t.Fatal(err)
	}
	const link = "https://stats.example.test/app/acme/shop/settings/monitors"
	m := r.lastMail(t)
	if want := "Cron monitor nightly_sync in My_shop missed its check-in"; m.Subject != want ||
		m.Text != want+"\nExpected: "+messageTime(expected)+"\nEnvironment: production\nRule: Jobs\n"+link {
		t.Errorf("mail = %+v", m)
	}
	hook := r.json(t, "/webhook")
	monitor := hook["monitor"].(map[string]any)
	if hook["message"] != m.Text || hook["link"] != link || monitor["slug"] != "nightly_sync" || monitor["environment"] != "production" || monitor["status"] != "missed" {
		t.Errorf("webhook = %+v", hook)
	}
	events = append(events, appmonitors.AlertEvent{ID: 2, MonitorID: 4, Slug: "nightly_sync", Environment: "production", Status: "ok", At: r.now})
	r.now = r.now.Add(time.Minute)
	if err := r.eval().WithMonitors(events).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := r.lastMail(t).Subject, "Cron monitor nightly_sync in My_shop recovered"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
	events[1].ID, events[1].Status, events[1].At = 3, appmonitors.StatusDisabled, r.now
	r.now = r.now.Add(time.Minute)
	if err := r.eval().WithMonitors(events).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := r.lastMail(t).Subject, "Cron monitor nightly_sync in My_shop: monitoring was turned off"; got != want {
		t.Errorf("subject = %q, want %q", got, want)
	}
	hook = r.json(t, "/webhook")
	if status := hook["monitor"].(map[string]any)["status"]; status != "disabled" || hook["status"] != "resolved" {
		t.Errorf("webhook = %+v", hook)
	}
}

// A customized template is sent as written; its new variables are optional.
func TestCustomizedTemplateStaysForRules(t *testing.T) {
	r := newMessageRig(t)
	ctx := context.Background()
	if _, err := r.service.SaveTemplate(ctx, r.principal, ChannelEmail, TemplateInput{Subject: "{{.rule_name}}: {{.issue_title}}", Body: "{{.issue_url}} {{.value}}"}); err != nil {
		t.Fatal(err)
	}
	r.newIssueRule(t)
	r.source.newIssues = []AppIssue{{ID: 23, Title: strings.Repeat("é", 100) + "\nend", Events: 2, FirstSeen: r.now}}
	if err := r.eval().Run(ctx); err != nil {
		t.Fatal(err)
	}
	m := r.lastMail(t)
	if m.Text != "/app/acme/shop/issues/23 2.00" {
		t.Errorf("text = %q", m.Text)
	}
	if !strings.HasPrefix(m.Subject, "New issue: éé") || !strings.HasSuffix(m.Subject, "é…") || len(m.Subject) > MaxTemplateSubjectBytes {
		t.Errorf("subject = %q (%d bytes)", m.Subject, len(m.Subject))
	}
}

func TestRuleMessageTexts(t *testing.T) {
	from := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	rule := RuleNotification{Name: "R", Severity: severityWarning, Status: ruleStatusFiring}
	for _, c := range []struct {
		name             string
		value, threshold float64
		app              AppNotification
		want             string
	}{
		{"spike", 30, 15, AppNotification{AppName: "shop", IssueID: 1, IssueTitle: "Boom", Reason: reasonSpike, Baseline: 5},
			"Spike in shop: Boom\n30 events from 09:00 to 10:00 UTC, usually 5 in this hour (rule: at least 15)\nRule: R"},
		{"spike without a baseline", 30, 0, AppNotification{AppName: "shop", IssueID: 1, IssueTitle: "Boom", Reason: reasonSpike},
			"Spike in shop: Boom\n30 events from 09:00 to 10:00 UTC, usually 0 in this hour\nRule: R"},
		{"regression", 3, 1, AppNotification{AppName: "shop", IssueID: 1, IssueTitle: "Boom", Reason: reasonRegressed}, "Regression in shop: Boom\nRule: R"},
		{"escalated", 3, 1, AppNotification{AppName: "shop", IssueID: 1, IssueTitle: "Boom", Reason: reasonEscalated}, "Escalated issue in shop: Boom\nRule: R"},
		{"stored by an earlier version", 3, 1, AppNotification{AppName: "shop", IssueID: 1, IssueTitle: "Boom"}, "Issue in shop: Boom\nRule: R"},
		{"transaction", 1240.5, 800, AppNotification{AppName: "shop", Metric: "transaction_p95", Transaction: "GET /pay", Op: "above"},
			"Transaction duration p95 of GET /pay in shop: 1240.5 ms (warning: above 800 ms)\nWindow: 60 minutes until 2026-12-22 10:00 UTC\nRule: R"},
		{"change", 150, 100, AppNotification{AppName: "shop", Metric: MetricErrorCount, Op: "above", ChangeWindow: "1w"},
			"Error count in shop: +150% against a week earlier (warning: above +100%)\nWindow: 60 minutes until 2026-12-22 10:00 UTC\nRule: R"},
		{"timeout", 1, 1, AppNotification{AppName: "shop", MonitorSlug: "sync", MonitorStatus: "timeout"}, "Cron monitor sync in shop ran past its maximum runtime\nRule: R"},
		{"failed", 1, 1, AppNotification{AppName: "shop", MonitorSlug: "sync", MonitorStatus: "error"}, "Cron monitor sync in shop reported an error\nRule: R"},
	} {
		n := Notification{Kind: AlertRule, Value: c.value, Threshold: c.threshold, From: from, To: from.Add(time.Hour), App: &c.app, Rule: &rule}
		got, err := renderDefault(ChannelWebhook, n)
		if err != nil || got.Body != c.want {
			t.Errorf("%s = %q, %v\nwant %q", c.name, got.Body, err, c.want)
		}
	}
}
