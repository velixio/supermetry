package alerts

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestTemplateContent(t *testing.T) {
	values := map[string]string{}
	for _, name := range TemplateVariables {
		values[name] = name
	}
	values["severity"], values["release"] = "critical", ""
	for source, want := range map[string]string{
		"plain text":                       "plain text",
		"{{.value}} {{- /* note */}} end":  "value end",
		"{{if .release}}r{{else}}n{{end}}": "n",
		`{{if eq .severity "critical"}}a{{else if eq .severity "warning" "x"}}b{{end}}`:             "a",
		`{{if ne .status "resolved"}}a{{end}}`:                                                      "a",
		`{{if and .value (not .release) (or .release (eq .severity "critical"))}}a{{end}}`:          "a",
		`{{if (lt .value "a")}}a{{else}}{{if ge .value .value}}b{{end}}{{end}}`:                     "b",
		`{{or .release "unknown"}} {{or .value "x"}} {{and .release "x"}}{{and .value "a\"b" "c"}}`: "unknown value c",
		`{{if gt .value "a"}}{{if le .value "a"}}a{{else}}b{{end}}{{end}}`:                          "b",
	} {
		if got, err := executeTemplate("t", source, values); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", source, got, err, want)
		}
	}
	deep := strings.Repeat("{{if .value}}", 150) + strings.Repeat("{{end}}", 150)
	for _, source := range []string{
		`{{range 3}}{{end}}`, `{{range .}}x{{end}}`, `{{range $i, $v := .}}x{{end}}`, `{{$x := .value}}`, `{{$x := .value}}{{$x = "a"}}{{$x}}`,
		`{{with .value}}{{.}}{{end}}`, `{{.}}`, `{{$.value}}`, `{{.value.x}}`, `{{.other}}`, `{{if .other}}{{end}}`,
		`{{define "a"}}x{{end}}`, `{{define "a"}}{{end}}{{template "a"}}`, `{{block "a" .}}x{{end}}`, `{{template "t"}}`,
		`{{print .value}}`, `{{printf "%s" .value}}`, `{{println 1}}`, `{{call .value}}`, `{{index . "value"}}`, `{{slice .value 1}}`, `{{len .value}}`,
		`{{html .value}}`, `{{js .value}}`, `{{urlquery .value}}`, `{{.value | print}}`, `{{"text"}}`, `{{1}}`, `{{true}}`, `{{nil}}`,
		`{{if printf "%s" .value}}{{end}}`, `{{if .value | not}}{{end}}`, `{{if $x := .value}}{{end}}`, `{{if gt .value 1}}{{end}}`, `{{if gt (len .value) 1}}{{end}}`,
		`{{if eq .value}}{{end}}`, `{{if lt .value "a" "b"}}{{end}}`, `{{if not .value .value}}{{end}}`, `{{if and}}{{end}}`, `{{if eq (not .value) "a"}}{{end}}`,
		`{{if "text"}}{{end}}`, `{{if not (print 1)}}{{end}}`, `{{if .value}}{{range 3}}{{end}}{{end}}`, `{{if .value}}{{else}}{{print 1}}{{end}}`,
		`{{or}}`, `{{and}}`, `{{or (print 1) "x"}}`, `{{or (or .value "a") "b"}}`, `{{or .other "x"}}`, `{{or .release 1}}`, `{{or .release .}}`, `{{or .release nil}}`,
		`{{or .release "x" | print}}`, `{{or .release "a\x00b"}}`, `{{or .release "\u001b"}}`, `{{or .release "\xff"}}`, `{{$x := or .release "x"}}`, `{{not .value}}`, `{{eq .value "a"}}`,
		`{{if or .release "x"}}{{end}}`, `{{if .value}}`, `{{`, deep,
	} {
		if got, err := executeTemplate("t", source, values); err == nil {
			t.Errorf("%.60s was accepted: %.40q", source, got)
		}
	}
}

func TestTemplateWithALongResult(t *testing.T) {
	values := map[string]string{"issue_title": strings.Repeat("x", maxTemplateOutput)}
	got, err := executeTemplate("t", "Title: {{.issue_title}} {{.issue_title}}", values)
	if err != nil || len(got) != maxTemplateOutput {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

// deliverTemplate sends an alert with a stored template and returns what arrives as the
// text. For chat services raw is the whole request.
func (r *messageRig) deliverTemplate(t *testing.T, i int, template TemplateInput, n Notification) (text string, raw map[string]any) {
	t.Helper()
	ctx := context.Background()
	kind := templateTestKinds[i]
	channel, err := r.service.deliveryChannel(ctx, r.channels[i], r.principal.OrgID)
	if err != nil {
		t.Fatal(err)
	}
	channel.Template = template
	if err := r.dispatcher.Deliver(ctx, channel, n); err != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	switch kind {
	case ChannelEmail:
		return r.lastMail(t).Text, nil
	case ChannelPagerDuty:
		raw = r.json(t, "/pagerduty")
		return raw["payload"].(map[string]any)["summary"].(string), raw
	default:
		raw = r.json(t, "/"+string(kind))
		field := map[ChannelKind]string{ChannelSlack: "text", ChannelDiscord: "content", ChannelTelegram: "text", ChannelWebhook: "message"}[kind]
		return raw[field].(string), raw
	}
}

var templateTestKinds = []ChannelKind{ChannelEmail, ChannelSlack, ChannelDiscord, ChannelTelegram, ChannelPagerDuty, ChannelWebhook}

// checkStandard checks that a message is the standard one with the note, and that chat
// services get it like the standard one: without link previews and formatting.
func checkStandard(t *testing.T, kind ChannelKind, got string, raw map[string]any) {
	t.Helper()
	if !strings.HasPrefix(got, "New issue in VoiceStudio") || !strings.HasSuffix(got, templateNote) || strings.Contains(got, "everyone") {
		t.Errorf("%s = %q", kind, got)
	}
	for _, field := range map[ChannelKind][]string{ChannelSlack: {"unfurl_links", "unfurl_media"}, ChannelDiscord: {"flags"}, ChannelTelegram: {"link_preview_options"}}[kind] {
		if _, ok := raw[field]; !ok {
			t.Errorf("%s lacks %s: %v", kind, field, raw)
		}
	}
	if kind == ChannelSlack && raw["mrkdwn"] != false {
		t.Errorf("Slack formats the text: %v", raw)
	}
}

// Save and preview refuse such a template. A stored one sends the standard text with a
// note, on every channel.
func TestTemplateThatIsNotAllowed(t *testing.T) {
	r := newMessageRig(t)
	ctx := context.Background()
	input := TemplateInput{Body: `{{range 3}}@everyone {{end}}`}
	for i, kind := range templateTestKinds {
		if _, err := r.service.SaveTemplate(ctx, r.principal, kind, input); !errors.Is(err, errTemplateContent) {
			t.Errorf("%s: save = %v", kind, err)
		}
		if _, err := r.service.PreviewTemplate(ctx, r.principal, kind, input); !errors.Is(err, errTemplateContent) {
			t.Errorf("%s: preview = %v", kind, err)
		}
		got, raw := r.deliverTemplate(t, i, input, appNotification(AlertAppNewIssue))
		checkStandard(t, kind, got, raw)
	}
	// Send test does the same, and a webhook still sees that it is a test.
	r.service.deliverer = r.dispatcher
	if _, err := r.service.SaveTemplate(ctx, r.principal, ChannelWebhook, TemplateInput{Body: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update notification_templates set body_template = '{{range 3}}x{{end}}'`); err != nil {
		t.Fatal(err)
	}
	if err := r.service.TestChannel(ctx, r.principal, r.channels[5]); err != nil {
		t.Fatal(err)
	}
	if sent := r.json(t, "/webhook"); sent["test"] != true || !strings.HasSuffix(sent["message"].(string), templateNote) {
		t.Errorf("webhook test = %v", sent)
	}
}

// A template can be right and still give no text for an alert.
func TestTemplateWithoutTextForAnAlert(t *testing.T) {
	r := newMessageRig(t)
	ctx := context.Background()
	critical, warning := appNotification(AlertAppNewIssue), appNotification(AlertAppNewIssue)
	critical.Rule = &RuleNotification{Name: "Checkout", Severity: "critical"}
	warning.Rule = &RuleNotification{Name: "Checkout", Severity: "warning"}
	const body = "{{if eq .severity \"critical\"}}Critical: {{.rule_name}}{{end}}\n "
	for i, kind := range templateTestKinds {
		if _, err := r.service.SaveTemplate(ctx, r.principal, kind, TemplateInput{Body: body}); err != nil {
			t.Errorf("%s: save = %v", kind, err)
		}
		if got, _ := r.deliverTemplate(t, i, TemplateInput{Body: body}, critical); strings.TrimSpace(got) != "Critical: Checkout" {
			t.Errorf("%s: a critical alert is %q", kind, got)
		}
		got, raw := r.deliverTemplate(t, i, TemplateInput{Body: body}, warning)
		checkStandard(t, kind, got, raw)
	}
	got, _ := r.deliverTemplate(t, 0, TemplateInput{Subject: `{{if eq .severity "critical"}}Critical{{end}}`, Body: "Text"}, warning)
	checkStandard(t, ChannelEmail, got, nil)
	if subject := r.lastMail(t).Subject; subject != "New issue in VoiceStudio" {
		t.Errorf("subject = %q", subject)
	}
}

// A long alert is cut and not replaced by the standard text.
func TestTemplateWithALongAlert(t *testing.T) {
	r := newMessageRig(t)
	n := appNotification(AlertAppNewIssue)
	app := *n.App
	app.IssueTitle = strings.Repeat("é", 5000)
	n.App = &app
	for _, i := range []int{1, 2, 3} {
		got, raw := r.deliverTemplate(t, i, TemplateInput{Body: "Title: {{.issue_title}}"}, n)
		if !strings.HasPrefix(got, "Title: éé") || !strings.HasSuffix(got, "é…") || len(got) > MaxTemplateBodyBytes {
			t.Errorf("%s: %d bytes, end %q", templateTestKinds[i], len(got), got[max(0, len(got)-20):])
		}
		for _, field := range []string{"unfurl_links", "flags", "link_preview_options"} {
			if _, ok := raw[field]; ok {
				t.Errorf("%s: %s is set for a customized template", templateTestKinds[i], field)
			}
		}
	}
}
