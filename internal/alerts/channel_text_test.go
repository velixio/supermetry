package alerts

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEscapeTemplateValue(t *testing.T) {
	for _, c := range []struct {
		kind     ChannelKind
		in, want string
	}{
		{ChannelSlack, `KeyError: 'a' "b" <c> & d`, `KeyError: 'a' "b" &lt;c&gt; &amp; d`},
		{ChannelDiscord, "[a](b) <@1> @here", `\[a\]\(b\) \<@` + "\u200b" + `1\> @` + "\u200b" + "here"},
		{ChannelDiscord, "see_this https://x.test/a_b?c=d_e and_that", `see\_this https://x.test/a_b?c=d_e and\_that`},
		{ChannelDiscord, "https://x.test/@everyone|", "https://x.test/@\u200beveryone\\|"},
		{ChannelDiscord, "https://!~x~ http://a.test~~b~~", `https://!\~x\~ http://a.test\~\~b\~\~`},
		{ChannelDiscord, "http://localhost:3000/a_b#c_d x_y", `http://localhost:3000/a_b#c_d x\_y`},
		{ChannelDiscord, "http://my_service:8080/api_v1/x a_b", `http://my_service:8080/api_v1/x a\_b`},
		{ChannelDiscord, "http://a.test./x_y http://a__x__", `http://a.test./x_y http://a\_\_x\_\_`},
		{ChannelTelegram, "@someone <b>", "@\u200bsomeone <b>"},
		{ChannelEmail, "<b> @a", "<b> @a"},
		{ChannelWebhook, "<b> @a", "<b> @a"},
		{ChannelPagerDuty, "<b> @a", "<b> @a"},
	} {
		if got := escapeTemplateValue(c.kind, c.in); got != c.want {
			t.Errorf("%s %q = %q, want %q", c.kind, c.in, got, c.want)
		}
	}
}

// The people a customized Discord template names are notified.
func TestDiscordMentionsComeFromTheTemplate(t *testing.T) {
	var body string
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer sink.Close()
	d := NewDispatcher(nil, NewWebhookClient(WebhookOptions{AllowPrivate: true}), nil)
	n := Notification{Kind: AlertAppNewIssue, App: &AppNotification{IssueTitle: "@everyone <@9> <@&8>", Release: "12"}}
	const title = `@\u200beveryone \\\u003c@\u200b9\\\u003e \\\u003c@\u200b\u00268\\\u003e`
	for _, c := range []struct{ template, content, mentions string }{
		{"{{.issue_title}}", title, `{"parse":[]}`},
		{"<@{{.release}}>", `\u003c@12\u003e`, `{"parse":[]}`},
		{"@here {{.issue_title}}", "@here " + title, `{"parse":["everyone"]}`},
		{"<@12> <@!12> <@&34> {{.issue_title}}", `\u003c@12\u003e \u003c@!12\u003e \u003c@\u002634\u003e ` + title, `{"parse":[],"users":["12"],"roles":["34"]}`},
	} {
		if err := d.Deliver(context.Background(), DeliveryChannel{Kind: ChannelDiscord, URL: sink.URL, Template: TemplateInput{Body: c.template}}, n); err != nil {
			t.Fatal(err)
		}
		want := `{"content":"` + c.content + `","allowed_mentions":` + c.mentions + `}`
		if got := escapeZWSP(body); got != want {
			t.Errorf("template %q\n got %s\nwant %s", c.template, got, want)
		}
	}
}

func escapeZWSP(s string) string {
	out := ""
	for _, r := range s {
		if r == '\u200b' {
			out += `\u200b`
			continue
		}
		out += string(r)
	}
	return out
}

// Values neither format a customized Slack template nor lose their links.
func TestSlackValuesInCustomizedTemplates(t *testing.T) {
	for in, want := range map[string]string{
		"*bold* _it_ ~s~ `code`":           "\u2217bold\u2217 \u02cdit\u02cd \u223cs\u223c \u02cbcode\u02cb",
		"snake_case_name 2*3":              "snake_case_name 2*3",
		"__init__ <a>":                     "\u02cd\u02cdinit\u02cd\u02cd &lt;a&gt;",
		"https://!~x~":                     "https://!\u223cx\u223c",
		"http://my_service:8080/api_v1/x":  "http://my_service:8080/api_v1/x",
		"> quoted > text":                  "\u203a quoted &gt; text",
		"see https://x.test/_a_?b=~c~ _d_": "see https://x.test/_a_?b=~c~ \u02cdd\u02cd",
	} {
		n := Notification{Kind: AlertAppNewIssue, App: &AppNotification{IssueTitle: in}}
		got, err := RenderTemplate(ChannelSlack, TemplateInput{Body: "*{{.issue_title}}*"}, n)
		if err != nil || got.Body != "*"+want+"*" {
			t.Errorf("%q = %q, %v; want %q", in, got.Body, err, want)
		}
		if got, err := renderDefault(ChannelSlack, n); err != nil || !strings.Contains(got.Body, slackReplacer.Replace(in)) {
			t.Errorf("default message %q, %v", got.Body, err)
		}
	}
}

// A customized template may use Slack's formatting; other messages do not.
func TestSlackFormattingNeedsACustomizedTemplate(t *testing.T) {
	var body string
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}))
	defer sink.Close()
	d := NewDispatcher(nil, NewWebhookClient(WebhookOptions{AllowPrivate: true}), nil)
	for template, want := range map[string]string{"*new* {{.alert_id}}": `"mrkdwn":true`, "": `"mrkdwn":false`} {
		channel := DeliveryChannel{Kind: ChannelSlack, URL: sink.URL, Template: TemplateInput{Body: template}}
		if err := d.Deliver(context.Background(), channel, Notification{Kind: AlertAppNewIssue}); err != nil || !strings.Contains(body, want) {
			t.Errorf("template %q: %s, %v; want %s", template, body, err, want)
		}
	}
}

// Characters that change the text direction never reach a message.
func TestMessagesKeepTheirDirection(t *testing.T) {
	var bodies []string
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
	}))
	defer sink.Close()
	d := NewDispatcher(nil, NewWebhookClient(WebhookOptions{AllowPrivate: true}), nil)
	const title = "a\u202eb\u2066c\u200fd"
	for _, kind := range []ChannelKind{ChannelSlack, ChannelDiscord} {
		channel := DeliveryChannel{Kind: kind, URL: sink.URL}
		if err := d.DeliverEvent(context.Background(), channel, "created", title, title, nil); err != nil {
			t.Fatal(err)
		}
		if err := d.Deliver(context.Background(), channel, Notification{Kind: AlertAppNewIssue, App: &AppNotification{IssueTitle: title}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range bodies {
		if !strings.Contains(body, "abcd") {
			t.Errorf("body %q", body)
		}
	}
	if len(bodies) != 4 {
		t.Errorf("%d messages", len(bodies))
	}
}
