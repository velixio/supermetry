package alerts

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/appmonitors"
)

// Why an issue or event rule fired (AppNotification.Reason).
const (
	reasonNew       = "new"
	reasonRegressed = "regressed"
	reasonEscalated = "escalated"
	reasonFrequency = "frequency"
	reasonSpike     = "spike"
)

// maxMessageValue bounds one name or title in a message, in characters.
const maxMessageValue = 200

// renderDefault writes the message of a channel without a customized template.
func renderDefault(kind ChannelKind, n Notification) (RenderedMessage, error) {
	if n.Kind != AlertRule {
		return renderTemplate(kind, DefaultTemplateFor(kind, n.Kind), n, false)
	}
	headline, details := ruleMessage(kind, n)
	if kind == ChannelPagerDuty { // one line; the event carries the link itself
		if n.Rule != nil && n.App != nil {
			headline += " (rule: " + messageValue(kind, n.Rule.Name) + ")"
		}
		return RenderedMessage{Body: headline}, nil
	}
	out := RenderedMessage{Body: strings.Join(append([]string{headline}, details...), "\n")}
	if kind == ChannelEmail {
		out.Subject = clipBytes(headline, MaxTemplateSubjectBytes)
	}
	return out, nil
}

// ruleMessage says what an alert rule saw: a headline and the lines below it.
// Names and titles are formatted for the channel. Notifications stored by an
// earlier version lack the newer fields and get a plainer headline.
func ruleMessage(kind ChannelKind, n Notification) (headline string, details []string) {
	rule, app := RuleNotification{}, AppNotification{}
	if n.Rule != nil {
		rule = *n.Rule
	}
	if n.App != nil {
		app = *n.App
	}
	text := func(v string) string { return messageValue(kind, v) }
	line := func(label, v string) {
		if v != "" {
			details = append(details, label+": "+v)
		}
	}
	resolved := rule.Status == ruleStatusResolve
	project := text(app.AppName)
	switch {
	case app.IssueID != 0:
		headline = issueHeadline(app.Reason) + " in " + project + ": " + text(app.IssueTitle)
		switch app.Reason {
		case reasonFrequency:
			details = append(details, fmt.Sprintf("%s %s in %s (rule: more than %s)", number(n.Value), measureName(app.Measure), duration(n.To.Sub(n.From)), number(n.Threshold)))
		case reasonSpike:
			seen := fmt.Sprintf("%s events from %s to %s, usually %s in this hour", number(n.Value),
				n.From.UTC().Format("15:04"), n.To.UTC().Format("15:04 UTC"), number(app.Baseline))
			if n.Threshold > 0 {
				seen += " (rule: at least " + number(n.Threshold) + ")"
			}
			details = append(details, seen)
		}
	case app.MonitorSlug != "":
		headline = "Cron monitor " + text(app.MonitorSlug) + " in " + project + monitorVerb(app.MonitorStatus, resolved)
		if !resolved && app.MonitorStatus == appmonitors.StatusMissed {
			line("Expected", messageTime(n.From))
		}
		line("Environment", text(app.MonitorEnvironment))
	case app.Metric != "":
		headline = metricHeadline(n, rule, app, project, text(app.Transaction))
		line("Window", duration(n.To.Sub(n.From))+" until "+messageTime(n.To))
	default:
		return text(rule.Name), nil
	}
	line("Rule", text(rule.Name))
	line("Release", text(app.Release))
	if link := issueLink(app); link != "" {
		details = append(details, linkText(kind, link, false))
	}
	return headline, details
}

func issueHeadline(reason string) string {
	switch reason {
	case reasonNew:
		return "New issue"
	case reasonRegressed:
		return "Regression"
	case reasonEscalated:
		return "Escalated issue"
	case reasonFrequency:
		return "Frequent issue"
	case reasonSpike:
		return "Spike"
	default:
		return "Issue"
	}
}

func measureName(measure string) string {
	if measure == "users" {
		return "affected users"
	}
	return "events"
}

func monitorVerb(status string, resolved bool) string {
	switch {
	case status == appmonitors.StatusDisabled:
		return ": monitoring was turned off"
	case resolved:
		return " recovered"
	case status == appmonitors.StatusMissed:
		return " missed its check-in"
	case status == appmonitors.StatusTimeout:
		return " ran past its maximum runtime"
	default:
		return " reported an error"
	}
}

func metricHeadline(n Notification, rule RuleNotification, app AppNotification, project, transaction string) string {
	name := metricLabel(app.Metric)
	if transaction != "" {
		name += " of " + transaction
	}
	unit := metricUnit(app.Metric)
	value, threshold := number(n.Value)+unit, number(n.Threshold)+unit
	if app.ChangeWindow != "" {
		earlier := "a day earlier"
		if app.ChangeWindow == "1w" {
			earlier = "a week earlier"
		}
		value, threshold = signed(n.Value)+"% against "+earlier, signed(n.Threshold)+"%"
	}
	op := app.Op
	if op == "" {
		op = "threshold"
	}
	if rule.Status == ruleStatusResolve {
		return fmt.Sprintf("Resolved: %s in %s is back at %s (rule: %s %s)", name, project, value, op, threshold)
	}
	return fmt.Sprintf("%s in %s: %s (%s: %s %s)", name, project, value, rule.Severity, op, threshold)
}

func metricLabel(name string) string {
	switch name {
	case MetricErrorCount:
		return "Error count"
	case MetricCrashFreeSessions:
		return "Crash-free sessions"
	case MetricCrashFreeUsers:
		return "Crash-free users"
	case MetricTransactionCount:
		return "Transaction count"
	case MetricTransactionFailRate:
		return "Transaction failure rate"
	}
	if p, ok := strings.CutPrefix(name, "transaction_p"); ok {
		return "Transaction duration p" + p
	}
	return name
}

func metricUnit(name string) string {
	switch {
	case isCrashFreeMetric(name), name == MetricTransactionFailRate:
		return "%"
	case strings.HasPrefix(name, "transaction_p"):
		return " ms"
	default:
		return ""
	}
}

// metricPage is the project page a metric alert links to.
func metricPage(info AppSite, name string) string {
	page := "issues"
	switch {
	case isCrashFreeMetric(name):
		page = "releases"
	case isTransactionMetric(name):
		page = "performance"
	}
	return "/app/" + info.OrgSlug + "/" + info.SiteSlug + "/" + page
}

// number writes at most two decimals, without trailing zeros.
func number(v float64) string {
	s := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(v, 'f', 2, 64), "0"), ".")
	if s == "-0" {
		return "0"
	}
	return s
}

func signed(v float64) string {
	if s := number(v); v <= 0 || s == "0" {
		return s
	}
	return "+" + number(v)
}

func duration(d time.Duration) string {
	count, unit := int64(d.Round(time.Minute)/time.Minute), "minute"
	if count >= 120 && count%60 == 0 {
		count, unit = count/60, "hour"
	}
	if count != 1 {
		unit += "s"
	}
	return strconv.FormatInt(count, 10) + " " + unit
}

func messageTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// messageValue formats one name or title for a channel: on one line, not
// longer than maxMessageValue.
func messageValue(kind ChannelKind, v string) string {
	v = oneLine(v)
	if r := []rune(v); len(r) > maxMessageValue {
		v = string(r[:maxMessageValue-1]) + "…"
	}
	return escapeTemplateValue(kind, v)
}

// oneLine turns line breaks and other control characters into single spaces, and
// drops those that change the direction of the text.
func oneLine(v string) string {
	return strings.Join(strings.FieldsFunc(withoutBidi(v), func(r rune) bool {
		return r <= ' ' || r == 0x7f || (r >= 0x80 && r <= 0xa0) || r == '\u2028' || r == '\u2029'
	}), " ")
}

// clipBytes shortens s to at most n bytes at a character boundary.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const more = "…"
	return strings.ToValidUTF8(s[:n-len(more)], "") + more
}

// withLink returns the notification with its absolute link filled in. The link
// is not stored: the address of the server may change before a retry.
func withLink(n Notification, baseURL string) Notification {
	if n.App == nil {
		return n
	}
	app := *n.App
	app.Link = absoluteLink(baseURL, app.IssueURL)
	n.App = &app
	return n
}

// absoluteLink joins a page path to the server's address, or returns "".
func absoluteLink(baseURL, path string) string {
	if baseURL == "" || !strings.HasPrefix(path, "/") {
		return ""
	}
	parsed, err := url.Parse(strings.TrimRight(baseURL, "/") + path)
	if err != nil || parsed.Host == "" {
		return ""
	}
	return parsed.String()
}

// issueLink is the absolute link, or the path on a server without an address.
func issueLink(app AppNotification) string {
	if app.Link != "" {
		return app.Link
	}
	return app.IssueURL
}

// linkText formats a link made by the server. In Discord, brackets mark where an
// address ends; a customized template may have a link syntax of its own.
func linkText(kind ChannelKind, link string, customized bool) string {
	switch {
	case kind == ChannelSlack:
		return escapeTemplateValue(kind, link)
	case kind == ChannelDiscord && !customized && strings.HasPrefix(link, "http"):
		return "<" + link + ">"
	}
	return link
}
