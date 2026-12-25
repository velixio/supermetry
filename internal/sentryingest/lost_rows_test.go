package sentryingest

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"supermetry/internal/appissues"
	"supermetry/internal/appsessions"
	"supermetry/internal/obslogs"
	"supermetry/internal/spans"
)

type fullSessions struct{}

func (fullSessions) Enqueue(appsessions.Update) bool { return false }

// oneFeedback has room for a single report.
type oneFeedback struct{ got int }

func (f *oneFeedback) Add(appissues.FeedbackItem) bool { f.got++; return f.got == 1 }

type oneLog struct{}

func (oneLog) Enqueue([]obslogs.Record) int { return 1 }

// What finds its queue full while something else of the envelope is accepted is lost, because
// the answer is 200. An envelope that is refused counts as one request, although a Sentry
// client does not send it again. It is told what to hold back, so that it goes on with errors.
func TestRowsThatFindAFullQueueAreCounted(t *testing.T) {
	const busy = "42/app_request_busy"
	spansFull := func(e *dropEnv) { e.h.WithSpans(&spanSink{full: true}, spans.NewBudget(1000)) }
	logsFull := func(e *dropEnv) { e.h.WithLogs(&logSink{full: true}, nil) }
	reportsFull := func(e *dropEnv) { e.h.WithFeedback(&feedbackSink{full: true}) }
	transaction := itemEnv(txEventID, txItem(txPayload("", txSpan("1111111111111111", txRoot, "db.query", "select 1", 0, 0.01))))
	file := `{"type":"attachment","length":2,"filename":"a.txt"}` + "\nhi\n"
	rest := func(envelope string) string { _, items, _ := strings.Cut(envelope, "\n"); return items }
	event := eventEnvelope(fmt.Sprintf("%032d", 1))
	session := `{"type":"session"}` + "\n" + `{"sid":"6e2b9c7a8f1d4a0b9c3d5e7f12345678","init":true,"started":"2026-11-17T13:50:00Z","status":"ok"}` + "\n"
	for name, tc := range map[string]struct {
		envelope string
		prepare  func(*dropEnv)
		code     int
		limits   string // of a refused envelope
		want     map[string]int
	}{
		"event details": {event, func(e *dropEnv) { e.bodies.full = true }, 200, "", map[string]int{"42/app_details_skipped": 1}},
		"feedback with an event": {event + rest(feedbackEnvelope), reportsFull, 200, "",
			map[string]int{"42/app_not_stored": 2}},
		"feedback alone":               {feedbackEnvelope, reportsFull, 503, "5:feedback:project:queue_full", map[string]int{busy: 1}},
		"feedback with a file":         {feedbackEnvelope + file, reportsFull, 503, "5:feedback:project:queue_full", map[string]int{busy: 1}},
		"feedback alone, room for one": {feedbackEnvelope, func(e *dropEnv) { e.h.WithFeedback(&oneFeedback{}) }, 200, "", map[string]int{"42/app_not_stored": 1}},
		"log records with an event": {event + rest(jsLogEnvelope(t)), logsFull, 200, "",
			map[string]int{"42/app_not_stored": 3}},
		"log records alone":         {jsLogEnvelope(t), logsFull, 503, "5:log_item;log_byte:project:queue_full", map[string]int{busy: 1}},
		"log records, room for one": {jsLogEnvelope(t), func(e *dropEnv) { e.h.WithLogs(oneLog{}, nil) }, 200, "", map[string]int{"42/app_not_stored": 2}},
		"spans with an event":       {event + rest(transaction), spansFull, 200, "", map[string]int{"42/app_not_stored": 2}},
		"spans alone":               {transaction, spansFull, 503, "5:transaction;span:project:queue_full", map[string]int{busy: 1}},
		"logs and feedback": {jsLogEnvelope(t) + rest(feedbackEnvelope), func(e *dropEnv) { logsFull(e); reportsFull(e) }, 503,
			"5:feedback;log_item;log_byte:project:queue_full", map[string]int{busy: 1}},
		"a session's end and logs, all refused": {jsLogEnvelope(t) + strings.Replace(session, `"init":true`, `"init":false`, 1),
			func(e *dropEnv) { logsFull(e); e.h.WithSessions(fullSessions{}) }, 503, "5:log_item;log_byte:project:queue_full", map[string]int{busy: 1}},
		"a session": {event + session, func(e *dropEnv) { e.h.WithSessions(fullSessions{}) }, 200, "", map[string]int{"42/app_not_stored": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDropEnv(t)
			e.reg.sites[42].App.HashSecret = testSecret // without one no session is kept
			tc.prepare(e)
			w := e.do(post(fdPath, fdQuery, tc.envelope, nil))
			if w.Code != tc.code || (w.Code == http.StatusServiceUnavailable) != (w.Header().Get("Retry-After") != "") {
				t.Errorf("status %d, headers %v", w.Code, w.Header())
			}
			if got := w.Header().Get("X-Sentry-Rate-Limits"); tc.code == http.StatusServiceUnavailable && got != tc.limits {
				t.Errorf("limits %q, want %q", got, tc.limits)
			}
			if got := e.rows(t); !maps.Equal(got, tc.want) {
				t.Errorf("counted %v, want %v", got, tc.want)
			}
		})
	}
}
