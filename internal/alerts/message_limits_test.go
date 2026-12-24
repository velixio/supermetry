package alerts

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

func units(s string) int { return len(utf16.Encode([]rune(s))) }

func TestClipDiscord(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"at the limit", strings.Repeat("a", 2000), strings.Repeat("a", 2000)},
		{"one more", strings.Repeat("a", 2001), strings.Repeat("a", 1999) + "…"},
		{"wide characters at the limit", strings.Repeat("😀", 1000), strings.Repeat("😀", 1000)},
		{"wide characters over it", strings.Repeat("😀", 1001), strings.Repeat("😀", 999) + "…"},
		{"not after a backslash", strings.Repeat("a", 1998) + `\*bc`, strings.Repeat("a", 1998) + "…"},
	} {
		if got := clipDiscord(c.in); got != c.want || units(got) > discordMessageMax {
			t.Errorf("%s: %d units, end %q", c.name, units(got), got[len(got)-8:])
		}
	}
}

// The longest names still leave room for the link in every default message.
func TestLongValuesKeepTheLink(t *testing.T) {
	long := strings.Repeat("*", 5000)
	rule := &RuleNotification{Name: long, Severity: severityCritical, Status: ruleStatusFiring}
	const link = "https://stats.example.test/app/some-organization/some-project/issues/123456789"
	from := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	for name, app := range map[string]AppNotification{
		"issue":   {IssueID: 1, IssueTitle: long, Reason: reasonSpike},
		"metric":  {Metric: "transaction_p95", Transaction: long, Op: "above", ChangeWindow: "1w"},
		"monitor": {MonitorSlug: long, MonitorEnvironment: long, MonitorStatus: "missed"},
	} {
		app.AppName, app.Release, app.Link = long, long, link
		if name == "monitor" {
			app.Release = "" // check-ins have none
		}
		n := Notification{Kind: AlertRule, Value: 123456, Threshold: 1000, From: from, To: from.Add(time.Hour), App: &app, Rule: rule}
		for _, kind := range channelKinds {
			got, err := renderDefault(kind, n)
			if err != nil {
				t.Fatal(err)
			}
			if kind != ChannelPagerDuty && !strings.Contains(got.Body, link) {
				t.Errorf("%s on %s lacks the link", name, kind)
			}
			if kind == ChannelDiscord && units(got.Body) > discordMessageMax {
				t.Errorf("%s on Discord has %d characters", name, units(got.Body))
			}
			if len(got.Subject) > MaxTemplateSubjectBytes || (kind == ChannelEmail) != strings.HasSuffix(got.Subject, "…") {
				t.Errorf("%s on %s: subject of %d bytes", name, kind, len(got.Subject))
			}
		}
	}
}

func TestMessageValueLimit(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{strings.Repeat("é", maxMessageValue), strings.Repeat("é", maxMessageValue)},
		{strings.Repeat("é", maxMessageValue+1), strings.Repeat("é", maxMessageValue-1) + "…"},
		{strings.Repeat("a \n", maxMessageValue/2), strings.TrimSpace(strings.Repeat("a ", maxMessageValue/2))},
	} {
		if got := messageValue(ChannelEmail, c.in); got != c.want {
			t.Errorf("%d characters became %d", utf8.RuneCountInString(c.in), utf8.RuneCountInString(got))
		}
	}
}

// A long title is cut, not a reason to refuse the message.
func TestCustomizedTemplateWithLongValues(t *testing.T) {
	n := sampleNotification(time.Now())
	n.App.IssueTitle = strings.Repeat("é", 4000)
	for _, kind := range channelKinds {
		got, err := RenderTemplate(kind, TemplateInput{Body: "Title: {{.issue_title}}"}, n)
		if err != nil || !strings.HasPrefix(got.Body, "Title: éé") || !strings.HasSuffix(got.Body, "é…") || len(got.Body) > MaxTemplateBodyBytes {
			t.Errorf("%s: %d bytes, %v", kind, len(got.Body), err)
		}
		if kind == ChannelDiscord && units(got.Body) != discordMessageMax {
			t.Errorf("Discord got %d characters", units(got.Body))
		}
	}
}

func TestEmailTemplateWithoutASubject(t *testing.T) {
	got, err := RenderTemplate(ChannelEmail, TemplateInput{Body: "x"}, sampleNotification(time.Now()))
	if want := "Error count in Test project: 125 (critical: above 100)"; err != nil || got.Subject != want || got.Body != "x" {
		t.Errorf("%+v, %v; want subject %q", got, err, want)
	}
}

// Send test sends what the preview shows, and default messages have no link previews.
func TestSendTestMatchesThePreview(t *testing.T) {
	r := newMessageRig(t)
	ctx := context.Background()
	r.service.deliverer = r.dispatcher
	paths := map[ChannelKind]string{ChannelSlack: "text", ChannelDiscord: "content", ChannelTelegram: "text", ChannelWebhook: "message"}
	previews := map[ChannelKind][]string{ChannelSlack: {"unfurl_links", "unfurl_media"}, ChannelDiscord: {"flags"}, ChannelTelegram: {"link_preview_options"}}
	kinds := []ChannelKind{ChannelEmail, ChannelSlack, ChannelDiscord, ChannelTelegram, ChannelPagerDuty, ChannelWebhook}
	send := func(t *testing.T, i int, body string) string {
		t.Helper()
		kind := kinds[i]
		preview, err := r.service.PreviewTemplate(ctx, r.principal, kind, TemplateInput{Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.service.TestChannel(ctx, r.principal, r.channels[i]); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		want := strings.ReplaceAll(preview.Body, "https://stats.example.com/", "https://stats.example.test/")
		var got any
		switch kind {
		case ChannelEmail:
			m := r.lastMail(t)
			got = m.Text
			if m.Subject != preview.Subject {
				t.Errorf("subject %q, preview %q", m.Subject, preview.Subject)
			}
		case ChannelPagerDuty: // the last event ended the incident
			if r.json(t, "/pagerduty")["event_action"] != "resolve" {
				t.Error("the test incident stays open")
			}
			got = want
		default:
			got = r.json(t, "/"+string(kind))[paths[kind]]
			sent := r.json(t, "/"+string(kind))
			for _, field := range previews[kind] {
				if _, off := sent[field]; off != (body == "") {
					t.Errorf("%s with template %q: %s = %v", kind, body, field, sent[field])
				}
			}
		}
		if got != want {
			t.Errorf("%s sent %q, preview %q", kind, got, want)
		}
		return preview.Body
	}
	for i, kind := range kinds {
		if body := send(t, i, ""); !strings.HasPrefix(body, "Error count in Test project: 125 (critical: above 100)") {
			t.Errorf("%s = %q", kind, body)
		}
		const custom = "{{.issue_title}} {{.rule_name}} {{.issue_link}}"
		if _, err := r.service.SaveTemplate(ctx, r.principal, kind, TemplateInput{Body: custom}); err != nil {
			t.Fatal(err)
		}
		if body := send(t, i, custom); body != "Test issue Test notification https://stats.example.com/" {
			t.Errorf("%s = %q", kind, body)
		}
	}
	items, _, err := r.service.ListTemplates(ctx, r.principal)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.IsDefault || item.Body == "" {
			t.Errorf("%+v", item)
		}
	}
	item, err := r.service.ResetTemplate(ctx, r.principal, ChannelEmail)
	if err != nil || !item.IsDefault || item.Body != "" || item.Subject != "" {
		t.Errorf("reset = %+v, %v", item, err)
	}
}

func TestTelegramLinkPreviews(t *testing.T) {
	for _, c := range []struct {
		message telegramMessage
		want    string
	}{
		{telegramMessage{ChatID: "1", Text: "x"}, `{"chat_id":"1","text":"x"}`},
		{telegramMessage{ChatID: "1", Text: "x", Preview: &telegramPreview{Disabled: true}}, `{"chat_id":"1","text":"x","link_preview_options":{"is_disabled":true}}`},
	} {
		if got, err := json.Marshal(c.message); err != nil || string(got) != c.want {
			t.Errorf("%s, %v; want %s", got, err, c.want)
		}
	}
}
