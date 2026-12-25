package alerts

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxTemplateSubjectBytes = 200
	MaxTemplateBodyBytes    = 4096
	MaxDeliveryErrorBytes   = 512
)

var (
	ErrInvalidTemplate = errors.New("invalid notification template")
	secretErrorPattern = regexp.MustCompile(`(?i)(?:bearer|token|secret|authorization)[\s=:]+[^\s,;]+`)
	TemplateVariables  = []string{"alert_id", "alert_kind", "site_id", "value", "threshold", "from", "to", "fired_at",
		"app_name", "issue_title", "issue_kind", "release", "events", "installs", "crash_free", "metric", "baseline", "issue_url",
		"rule_name", "rule_trigger", "severity", "status",
		"issue_link", "monitor_slug", "monitor_environment", "monitor_status"}
)

type TemplateInput struct {
	Subject string `json:"subject,omitempty"`
	Body    string `json:"body"`
}

type MessageTemplate struct {
	Kind      ChannelKind `json:"kind"`
	Subject   string      `json:"subject,omitempty"`
	Body      string      `json:"body"`
	IsDefault bool        `json:"is_default"`
	UpdatedAt *time.Time  `json:"updated_at,omitempty"`
}

type RenderedMessage struct {
	Subject string `json:"subject,omitempty"`
	Body    string `json:"body"`
}

func DefaultTemplate(kind ChannelKind) TemplateInput {
	body := "{{.alert_kind}} alert for site {{.site_id}}: value {{.value}}, threshold {{.threshold}}"
	if kind == ChannelEmail {
		return TemplateInput{Subject: "Supermetry analytics alert", Body: body}
	}
	return TemplateInput{Body: body}
}

// DefaultTemplateFor is the default message for an alert kind on a channel
// kind: the generic text for traffic and goal alerts, a written one per app
// kind. Alert rules have no template of their own, see renderDefault. Messages
// carry no stack frames or tags.
func DefaultTemplateFor(kind ChannelKind, alert AlertKind) TemplateInput {
	var subject, body string
	switch alert {
	case AlertAppNewIssue:
		subject = "New issue in {{.app_name}}"
		body = "New issue in {{.app_name}} ({{.issue_kind}}, release {{.release}}): {{.issue_title}} ({{.events}} events)\n{{.issue_link}}"
	case AlertAppIssueRegressed:
		subject = "Regression in {{.app_name}}"
		body = "Regression in {{.app_name}} ({{.issue_kind}}, release {{.release}}): {{.issue_title}}\n{{.issue_link}}"
	case AlertAppCrashFreeBelow:
		subject = "Crash-free {{.metric}} below threshold in {{.app_name}}"
		body = "Crash-free {{.metric}} for {{.app_name}} {{.release}} is {{.crash_free}}%, below the {{.threshold}}% threshold ({{.installs}} installs in the last 24 hours)"
	case AlertAppIssueSpike:
		subject = "Spike in {{.app_name}}"
		body = "Spike in {{.app_name}} ({{.issue_kind}}, release {{.release}}): {{.issue_title}}\n{{.events}} events in the last full hour against an average of {{.baseline}} for this hour of the day\n{{.issue_link}}"
	default:
		return DefaultTemplate(kind)
	}
	if kind != ChannelEmail {
		subject = ""
	}
	return TemplateInput{Subject: subject, Body: body}
}

// RenderTemplate fills in a customized template. An email template without a
// subject gets the one of the default message.
func RenderTemplate(kind ChannelKind, input TemplateInput, notification Notification) (RenderedMessage, error) {
	out, err := renderTemplate(kind, input, notification, true)
	if err != nil {
		return out, err
	}
	if kind == ChannelEmail && input.Subject == "" {
		standard, err := renderDefault(kind, notification)
		if err != nil {
			return RenderedMessage{}, err
		}
		out.Subject = standard.Subject
	}
	out.Body = clipTemplateBody(kind, out.Body)
	return out, nil
}

// checkTemplate renders a template with the example alert. Unlike RenderTemplate, it
// refuses a text that is too long.
func checkTemplate(kind ChannelKind, input TemplateInput, example Notification) (RenderedMessage, error) {
	full, err := renderTemplate(kind, input, example, true)
	if err != nil {
		return RenderedMessage{}, err
	}
	if len(full.Body) > MaxTemplateBodyBytes {
		return RenderedMessage{}, ErrInvalidTemplate
	}
	return RenderTemplate(kind, input, example)
}

// clipTemplateBody shortens the text of a customized template, because long names and
// titles must not keep an alert from being sent.
func clipTemplateBody(kind ChannelKind, body string) string {
	if len(body) > MaxTemplateBodyBytes {
		body = clipBefore(kind, body, len(clipBytes(body, MaxTemplateBodyBytes))-len("…"))
	}
	if kind == ChannelDiscord {
		body = clipDiscord(body)
	}
	return body
}

var (
	// These parts of a message are useless or wrong when they are cut: links, and by
	// channel tags, entities, links with a text and characters after a backslash.
	wholeLink    = regexp.MustCompile(`https?://[^\s<>]+`)
	wholeSlack   = regexp.MustCompile(`<[^<>\n]*>|&(?:amp|lt|gt);|` + wholeLink.String())
	wholeDiscord = regexp.MustCompile(`\[[^\[\]\n]*\]\([^()\s]*\)|<[^<>\s]*>|\\[!-/:-@\[-` + "`" + `{-~]|` + wholeLink.String())
)

// clipBefore cuts the text at a byte and adds an ellipsis. If that is inside a part
// that has to stay whole, it cuts before the part.
func clipBefore(kind ChannelKind, text string, cut int) string {
	whole := wholeLink
	switch kind {
	case ChannelSlack:
		whole = wholeSlack
	case ChannelDiscord:
		whole = wholeDiscord
	}
	for _, part := range whole.FindAllStringIndex(text, -1) {
		// An ellipsis right after a link would become part of it.
		if part[0] < cut && (cut < part[1] || cut == part[1] && text[part[0]] == 'h') {
			cut = part[0]
			break
		}
	}
	return text[:cut] + "…"
}

// templateNote is added to the standard text when a stored template cannot be used or
// gives an empty message.
const templateNote = "Supermetry sent this standard text because your message template for this type of channel cannot be used or gives no text here. Check it in Organization settings, Notifications, Message templates."

// renderMessage writes the message for a channel. An alert is never lost because of a
// template: if it cannot be used, or if its text or subject is empty for this alert,
// the message is the standard text with a note, and customized is false.
func renderMessage(channel DeliveryChannel, n Notification) (message RenderedMessage, customized bool, err error) {
	if channel.Template.Body != "" {
		message, err = RenderTemplate(channel.Kind, channel.Template, n)
		if err == nil && (strings.TrimSpace(message.Body) == "" || channel.Kind == ChannelEmail && strings.TrimSpace(message.Subject) == "") {
			err = errEmptyMessage
		}
		if err == nil {
			return message, true, nil
		}
	}
	message, standardErr := renderDefault(channel.Kind, n)
	if err != nil && standardErr == nil {
		separator := "\n\n"
		if channel.Kind == ChannelPagerDuty { // one line
			separator = " "
		}
		message.Body += separator + templateNote
	}
	return message, false, standardErr
}

func renderTemplate(kind ChannelKind, input TemplateInput, notification Notification, customized bool) (RenderedMessage, error) {
	if !validChannelKind(kind) || input.Body == "" || len(input.Body) > MaxTemplateBodyBytes || len(input.Subject) > MaxTemplateSubjectBytes {
		return RenderedMessage{}, ErrInvalidTemplate
	}
	if kind != ChannelEmail && input.Subject != "" {
		return RenderedMessage{}, ErrInvalidTemplate
	}
	if strings.ContainsAny(input.Subject, "\r\n") || containsUnsafeControl(input.Subject) || containsUnsafeControl(input.Body) {
		return RenderedMessage{}, ErrInvalidTemplate
	}
	values := templateValues(kind, notification, customized)
	body, err := executeTemplate("body", input.Body, values)
	if errors.Is(err, ErrInvalidTemplate) {
		return RenderedMessage{}, err
	}
	if err != nil {
		return RenderedMessage{}, ErrInvalidTemplate
	}
	subject := ""
	if input.Subject != "" {
		subject, err = executeTemplate("subject", input.Subject, values)
		if errors.Is(err, ErrInvalidTemplate) {
			return RenderedMessage{}, err
		}
		if err != nil || strings.ContainsAny(subject, "\r\n") {
			return RenderedMessage{}, ErrInvalidTemplate
		}
		subject = clipBytes(subject, MaxTemplateSubjectBytes)
	}
	return RenderedMessage{Subject: subject, Body: body}, nil
}

func templateValues(kind ChannelKind, notification Notification, customized bool) map[string]string {
	escape := func(value string) string {
		value = oneLine(value)
		if customized && kind == ChannelSlack {
			if rest, ok := strings.CutPrefix(value, ">"); ok { // a quote, if the line starts with it
				value = "\u203a" + rest
			}
			value = outsideLinks(value, plainSlack)
		}
		return escapeTemplateValue(kind, value)
	}
	app := AppNotification{}
	crashFree := ""
	if notification.App != nil {
		app = *notification.App
	}
	if notification.Kind == AlertAppCrashFreeBelow {
		crashFree = fmt.Sprintf("%.2f", notification.Value)
	}
	values := map[string]string{
		"app_name": escape(app.AppName), "issue_title": escape(app.IssueTitle), "issue_kind": escape(app.IssueKind),
		"release": escape(app.Release), "events": strconv.FormatInt(app.Events, 10), "installs": strconv.FormatInt(app.Installs, 10),
		"crash_free": crashFree, "metric": escape(app.Metric), "baseline": fmt.Sprintf("%.2f", app.Baseline), "issue_url": escape(app.IssueURL), "issue_link": linkText(kind, issueLink(app), customized),
		"monitor_slug": escape(app.MonitorSlug), "monitor_status": escape(app.MonitorStatus),
		"monitor_environment": escape(app.MonitorEnvironment),
	}
	rule := RuleNotification{}
	if notification.Rule != nil {
		rule = *notification.Rule
	}
	values["rule_name"], values["rule_trigger"] = escape(rule.Name), escape(rule.TriggerType)
	values["severity"], values["status"] = escape(rule.Severity), escape(rule.Status)
	if notification.App == nil {
		values["events"], values["installs"], values["baseline"] = "", "", ""
	}
	for key, value := range map[string]string{
		"alert_id": strconv.FormatInt(notification.AlertID, 10), "site_id": strconv.FormatInt(int64(notification.SiteID), 10),
		"alert_kind": escape(string(notification.Kind)), "value": fmt.Sprintf("%.2f", notification.Value),
		"threshold": fmt.Sprintf("%.2f", notification.Threshold), "from": notification.From.UTC().Format(time.RFC3339),
		"to": notification.To.UTC().Format(time.RFC3339), "fired_at": notification.FiredAt.UTC().Format(time.RFC3339),
	} {
		values[key] = value
	}
	return values
}

var (
	slackReplacer   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	discordReplacer = strings.NewReplacer("\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "~", "\\~", "<", "\\<", ">", "\\>", "|", "\\|",
		"[", "\\[", "]", "\\]", "(", "\\(", ")", "\\)", "@", "@\u200b")
	telegramReplacer = strings.NewReplacer("@", "@\u200b")

	// plainURL matches the part of a link that needs no formatting: a host name and
	// what follows it.
	plainURL = regexp.MustCompile(`https?://[A-Za-z0-9-]+(?:[._][A-Za-z0-9-]+)*\.?(?::[0-9]+)?(?:[/?#][A-Za-z0-9._~:/?#&=%+,;$!-]*)?`)
)

// escapeTemplateValue formats plain text so that a channel shows it as written.
// Slack asks for exactly three entities; its formatting is switched off for the
// whole message, or see plainSlack for customized templates. Discord gets its markdown escaped,
// except inside a link, where a backslash would become part of the address.
// Telegram messages are plain text, but names after an @ are linked.
func escapeTemplateValue(kind ChannelKind, value string) string {
	switch kind {
	case ChannelSlack:
		return slackReplacer.Replace(value)
	case ChannelDiscord:
		return outsideLinks(value, discordReplacer.Replace)
	case ChannelTelegram:
		return telegramReplacer.Replace(value)
	default:
		return value
	}
}

// outsideLinks applies format to value except to the links in it.
func outsideLinks(value string, format func(string) string) string {
	var out strings.Builder
	at := 0
	for _, link := range plainURL.FindAllStringIndex(value, -1) {
		out.WriteString(format(value[at:link[0]]))
		out.WriteString(value[link[0]:link[1]])
		at = link[1]
	}
	out.WriteString(format(value[at:]))
	return out.String()
}

// plainSlack keeps a value from changing the formatting of a customized Slack
// template. Slack has no escape for these characters, so lookalikes replace
// them: a backtick anywhere, the others where a word starts or ends.
func plainSlack(value string) string {
	lookalike := map[rune]rune{'*': '\u2217', '_': '\u02cd', '~': '\u223c'}
	in := []rune(value)
	out := slices.Clone(in)
	inWord := func(i int) bool {
		return i >= 0 && i < len(in) && (unicode.IsLetter(in[i]) || unicode.IsDigit(in[i]))
	}
	for i, r := range in {
		if r == '`' {
			out[i] = '\u02cb'
		} else if other, ok := lookalike[r]; ok && !(inWord(i-1) && inWord(i+1)) {
			out[i] = other
		}
	}
	return string(out)
}

// withoutBidi removes the invisible characters that change the direction of the
// text around them, so that a title cannot reorder the rest of a message.
func withoutBidi(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, value)
}

func containsUnsafeControl(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return (unicode.IsControl(r) && r != '\n' && r != '\t') || r == utf8.RuneError
	}) >= 0
}

func validChannelKind(kind ChannelKind) bool {
	switch kind {
	case ChannelEmail, ChannelWebhook, ChannelSlack, ChannelDiscord, ChannelTelegram, ChannelPagerDuty:
		return true
	default:
		return false
	}
}

func scrubDeliveryError(channel DeliveryChannel, raw string) string {
	clean := raw
	for _, secret := range []string{channel.URL, channel.Secret, channel.BotToken, channel.RoutingKey} {
		if secret != "" {
			clean = strings.ReplaceAll(clean, secret, "[redacted]")
		}
	}
	clean = secretErrorPattern.ReplaceAllString(clean, "[redacted]")
	clean = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != ' ' {
			return ' '
		}
		return r
	}, clean)
	clean = strings.Join(strings.Fields(clean), " ")
	if len(clean) > MaxDeliveryErrorBytes {
		clean = clean[:MaxDeliveryErrorBytes]
		for !utf8.ValidString(clean) {
			clean = clean[:len(clean)-1]
		}
	}
	return clean
}
