package sentryingest

import (
	"maps"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appattach"
)

type omissionSink struct {
	t      *testing.T
	counts map[string]int64
}

func (s omissionSink) Add(id int32, day time.Time, reason, category string, n int64) {
	if id != fdSite || !day.Equal(time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)) {
		s.t.Fatalf("site/day = %d %v", id, day)
	}
	s.counts[category+"/"+reason] += n
}

func TestSentryOmissions(t *testing.T) {
	file := func(n int) string { return attachmentItem("text/plain", "", "a.txt", strings.Repeat("x", n)) }
	item := func(kind string) string { return `{"type":"` + kind + `"}` + "\n{}\n" }
	for _, c := range []struct {
		name, body string
		want       map[string]int64
	}{
		{"supported", attEvent + file(10), nil},
		{"unknown and disabled", attEvent + item("custom") + item("transaction") + item("log") + item("span") + item("csp"), map[string]int64{"sentry/server/unsupported_item": 5}},
		{"size", attEvent + file(MaxAttachment+1) + strings.Repeat(file(appattach.MaxFile), 6), map[string]int64{"sentry/server/attachment_limit": 2}},
		{"count", attEvent + strings.Repeat(file(1), appattach.MaxPerEvent+2), map[string]int64{"sentry/server/attachment_limit": 2}},
		{"content", attEvent + attachmentItem("image/png", "", "x.png", "bad") + attachmentItem("image/svg+xml", "", "x.svg", "bad"), map[string]int64{"sentry/server/attachment_content": 2}},
		{"only declared dumps are processed separately", attEvent + attachmentItem("", "", "x.dmp", "x") + attachmentItem("", "event.minidump", "y.dmp", "y"), map[string]int64{"sentry/server/attachment_content": 1}},
		{"without event", "{}\n" + file(1), map[string]int64{"sentry/server/attachment_no_event": 1}},
		{"client cannot set server category", attEvent + item("profile") + `{"type":"client_report"}
{"discarded_events":[{"reason":"unsupported_item","category":"sentry/server","quantity":9}]}
`, map[string]int64{"sentry/server/unsupported_item": 1, "sentry_server/unsupported_item": 9}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			site := e.reg.sites[fdSite]
			site.TZ = time.FixedZone("east", 11*3600)
			e.reg.sites[fdSite] = site
			sink := omissionSink{t, map[string]int64{}}
			e.h.WithClientReports(sink)
			if w := e.do(post(fdPath, fdQuery, c.body, nil)); w.Code != 200 || !maps.Equal(sink.counts, c.want) {
				t.Fatalf("status %d, counts %v, want %v", w.Code, sink.counts, c.want)
			}
		})
	}
}

func TestSentryOmissionsSymbolication(t *testing.T) {
	for _, closed := range []bool{false, true} {
		e := newEnv(t)
		site := e.reg.sites[fdSite]
		site.TZ = time.FixedZone("east", 11*3600)
		e.reg.sites[fdSite] = site
		sink := omissionSink{t, map[string]int64{}}
		s, _ := newSymb(t, newFakeArtifacts(), newMemBlobs())
		e.h.WithClientReports(sink).WithSymbolicator(s)
		want := map[string]int64{"sentry/server/attachment_symbolication": 1}
		if closed {
			s.Close()
			want = nil
		}
		body := jsEnvelope(loadVite(t), strings.Repeat("1", 32), "1.0.0") + attachmentItem("text/plain", "", "a.txt", strings.Repeat("x", symbolicationAttachmentBytes+1))
		w := e.do(post(fdPath, fdQuery, body, nil))
		s.Close()
		if w.Code != 200 || !maps.Equal(sink.counts, want) {
			t.Fatalf("closed=%v, status %d, counts %v, want %v", closed, w.Code, sink.counts, want)
		}
	}
}

func TestSentryOmissionsSkipRetryableRequest(t *testing.T) {
	e, logs, _ := newLogEnv(t, 0)
	logs.full = true
	sink := omissionSink{t, map[string]int64{}}
	e.h.WithClientReports(sink)
	body := strings.TrimRight(jsLogEnvelope(t), "\n") + "\n" + `{"type":"profile"}` + "\n{}\n"
	if w := e.do(post(fdPath, fdQuery, body, nil)); w.Code != 503 || len(sink.counts) != 0 {
		t.Fatalf("status %d, omissions %v", w.Code, sink.counts)
	}
}
