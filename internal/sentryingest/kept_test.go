package sentryingest

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"supermetry/internal/memtest"
)

// keptMargin is what a stored text may take next to an ordinary one: the
// message and the exception value are kept twice, for the page and for grouping.
const keptMargin = 28 << 10

// checkKept fails when a result keeps the long text it was read from.
func checkKept(t *testing.T, name string, ordinary int, parse func() any) {
	t.Helper()
	if kept := memtest.Kept(parse); kept > ordinary+keptMargin {
		t.Errorf("%s: %d KB kept, an ordinary one keeps %d KB", name, kept>>10, ordinary>>10)
	}
}

const keptEvent = `{
 "event_id":"fc6d8c0c43fc4630ad850ee518f1b9d0","timestamp":%NOW%,"level":"error","platform":"python","release":"app@1.0","environment":"prod","dist":"7",
 "transaction":"/checkout","server_name":"web-1","logger":"app","message":"hello","logentry":{"formatted":"hello world","message":"hello %s","params":["world"]},
 "fingerprint":["{{ default }}","part"],"sdk":{"name":"sentry.python","version":"2.1.0","settings":{"infer_ip":"auto"}},
 "user":{"id":"u-1","email":"a@example.com"},
 "tags":{"plan":"pro","process":"worker"},
 "extra":{"cart":"x"},
 "request":{"url":"https://example.com/checkout","method":"GET","headers":{"Accept":"text/html","User-Agent":"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"}},
 "contexts":{"os":{"name":"Linux","version":"6.1"},"device":{"family":"Desktop","arch":"x86_64","model":"m"},"runtime":{"name":"CPython","version":"3.12"},"app":{"app_build":"12"},
  "trace":{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"b7ad6b7169203331","op":"http.server"},"electron":{"process_type":"renderer"},"custom":{"a":"b","n":4}},
 "breadcrumbs":{"values":[{"timestamp":1700000000,"type":"http","category":"httplib","level":"info","message":"GET /a","data":{"url":"https://example.com/a","method":"GET","status_code":200,"from":"/a","to":"/b"}}]},
 "exception":{"values":[{"type":"ValueError","value":"bad value","module":"app.views","mechanism":{"type":"generic","handled":false,"meta":{"signal":{"name":"SIGABRT","number":6}}},
  "stacktrace":{"frames":[
   {"function":"handle","module":"app.views","filename":"app/views.py","abs_path":"/srv/app/views.py","lineno":10,"colno":4,"in_app":true,"context_line":"raise ValueError()","pre_context":["def handle():"],"post_context":["return"],"package":"app","instruction_addr":"0x1000","image_addr":"0x10","symbol_addr":"0x20"},
   {"function":"inner","filename":"app/inner.py","lineno":12,"in_app":false}]}}]},
 "debug_meta":{"images":[{"type":"macho","code_file":"/srv/app","debug_id":"d2554b8c-9f1a-3c55-a0d4-c0be7e93ce5a","code_id":"c","debug_file":"app.pdb","arch":"arm64","uuid":"u","image_addr":"0x10","image_size":100,"image_vmaddr":"0x0"}]}
}`

func keptDoc(doc string, now time.Time) []byte {
	return []byte(strings.ReplaceAll(doc, "%NOW%", string(must(json.Marshal(now.Unix())))))
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// A result waits in a queue, sometimes for long during an outage. It must not
// hold the request it came from.
func TestResultsDoNotKeepTheRequest(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	now := time.Now().UTC().Truncate(time.Second)
	site := testSite()
	ctx := EventContext{EventID: "", SentAt: now, SDKName: "sentry.python", SDKVersion: "2.1.0"}
	keep := func(v ...any) any { return v }
	cases := []struct {
		name  string
		doc   string
		long  int
		parse func(raw []byte) any
	}{
		{"event", keptEvent, 64 << 10, func(raw []byte) any { ev, body, _ := Normalise(raw, ctx, site, now); return keep(ev, body) }},
		{"event with rules", keptEvent, 64 << 10, func(raw []byte) any {
			ev, body, _ := Normalise(raw, ctx, rulesSite(t), now)
			return keep(ev, body)
		}},
		{"transaction", `{"type":"transaction","transaction":"/checkout","transaction_info":{"source":"url"},"start_timestamp":%NOW%,"timestamp":%NOW%,"release":"1.0","environment":"prod","platform":"node",
		  "tags":{"http.status_code":"200"},"measurements":{"app_start_cold":{"value":100,"unit":"millisecond"}},
		  "contexts":{"trace":{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"b7ad6b7169203331","op":"http.server","status":"ok","data":{"http.method":"GET","url.full":"https://example.com/a","db.system":"x"}}},
		  "spans":[{"span_id":"c7ad6b7169203331","parent_span_id":"b7ad6b7169203331","op":"db","description":"SELECT 1","start_timestamp":%NOW%,"timestamp":%NOW%,"status":"ok","data":{"db.system":"postgresql","server.address":"db.internal"}},
		   {"span_id":"d7ad6b7169203331","op":"http.client","description":"GET https://example.com/a","start_timestamp":%NOW%,"timestamp":%NOW%,"data":{"url":"https://example.com/a"}},
		   {"span_id":"e7ad6b7169203331","op":"ui","description":"render","start_timestamp":%NOW%,"timestamp":%NOW%}]}`, 64 << 10,
			func(raw []byte) any { s, _ := ParseTransaction(raw, ctx, site, now); return keep(s) }},
		{"spans", `{"items":[{"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"b7ad6b7169203331","name":"/checkout","status":"ok","is_segment":true,"start_timestamp":%NOW%,"end_timestamp":%NOW%,
		  "attributes":{"sentry.op":{"value":"http.server"},"sentry.release":{"value":"1.0"},"sentry.environment":{"value":"prod"},"sentry.platform":{"value":"node"},"sentry.segment.name":{"value":"/checkout"},"sentry.source":{"value":"url"},"sentry.segment.name.source":{"value":"url"},"url.path":{"value":"/checkout"},"http.method":{"value":"GET"},"url.full":{"value":"https://example.com/a"}}},
		  {"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"c7ad6b7169203331","parent_span_id":"b7ad6b7169203331","name":"SELECT 1","status":"ok","start_timestamp":%NOW%,"end_timestamp":%NOW%,
		  "attributes":{"sentry.op":{"value":"db"},"db.system":{"value":"postgresql"},"db.query.text":{"value":"SELECT 1"},"sentry.segment.id":{"value":"b7ad6b7169203331"}}}]}`, 64 << 10,
			func(raw []byte) any { s, _ := parseSpanV2(raw, ctx, site, now, &SpanStats{}); return keep(s) }},
		{"logs", `{"items":[{"timestamp":%NOW%,"trace_id":"0af7651916cd43dd8448eb211c80319c","span_id":"b7ad6b7169203331","level":"info","severity_number":9,"body":"hello",
		  "attributes":{"sentry.environment":{"value":"prod","type":"string"},"sentry.release":{"value":"1.0","type":"string"},"user.id":{"value":"u"},"path":{"value":"/a"},"n":{"value":3},"o":{"value":{"a":"b"}}}},
		  {"timestamp":%NOW%,"level":"info","body":{"a":"b"}}]}`, 64 << 10,
			func(raw []byte) any { r, _ := ParseLogItem(raw, site, now, nil); return keep(r) }},
		{"feedback", `{"event_id":"fc6d8c0c43fc4630ad850ee518f1b9d0","contexts":{"feedback":{"message":"it broke","contact_email":"a@example.com","associated_event_id":"fc6d8c0c43fc4630ad850ee518f1b9d0","url":"https://example.com/a"}}}`, 48 << 10,
			func(raw []byte) any { f, _ := ParseFeedback("feedback", raw, site, now); return keep(f) }},
		{"user report", `{"event_id":"fc6d8c0c43fc4630ad850ee518f1b9d0","comments":"it broke","email":"a@example.com"}`, 48 << 10,
			func(raw []byte) any { f, _ := ParseFeedback("user_report", raw, site, now); return keep(f) }},
		{"session", `{"sid":"e2d8c5b0a1f04d0c8a5c2f1b3a4d5e6f","did":"u-1","init":true,"started":%NOW%,"timestamp":%NOW%,"status":"ok","errors":0,"duration":1.5,"attrs":{"release":"1.0","environment":"prod","user_agent":"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/126.0.0.0"}}`, 64 << 10,
			func(raw []byte) any { e, u, s, _ := parseSession(raw, ctx, site, now); return keep(e, u, s) }},
		{"client report", `{"timestamp":%NOW%,"discarded_events":[{"reason":"queue_overflow","category":"error","quantity":3}]}`, 64 << 10,
			func(raw []byte) any { c, _ := ParseClientReport(raw); return keep(c) }},
		{"csp report", `{"csp-report":{"effective-directive":"img-src","blocked-uri":"https://example.com/a","document-uri":"https://example.com/"}}`, 64 << 10,
			func(raw []byte) any { return keep(cspReportEvents(raw, now)) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := keptDoc(c.doc, now)
			ordinary := memtest.Kept(func() any { return c.parse(bytes.Clone(doc)) })
			t.Logf("an ordinary one keeps %d bytes", ordinary)
			if err := memtest.JSON(doc, c.long, func(name string, variant []byte) {
				checkKept(t, name, ordinary, func() any { return c.parse(bytes.Clone(variant)) })
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	// The check-in limit is too small for the margin above.
	t.Run("check-in", func(t *testing.T) {
		doc := []byte(`{"check_in_id":"fc6d8c0c43fc4630ad850ee518f1b9d0","monitor_slug":"nightly","status":"ok","duration":3,"release":"1.0","environment":"prod",
		  "monitor_config":{"schedule":{"type":"crontab","value":"0 * * * *"},"timezone":"Europe/Berlin","checkin_margin":5,"max_runtime":30}}`)
		parse := func(raw []byte) func() any {
			return func() any { c, _ := ParseCheckIn(bytes.Clone(raw)); return keep(c) }
		}
		ordinary := memtest.Kept(parse(doc))
		if err := memtest.JSON(doc, 14<<10, func(name string, variant []byte) {
			if strings.HasPrefix(name, ".monitor_config.schedule.value, ") && !strings.HasSuffix(name, "padded") && !strings.HasSuffix(name, "blank lines") {
				return // kept whole: the writer says what is wrong with it
			}
			if kept := memtest.Kept(parse(variant)); kept > ordinary+4<<10 {
				t.Errorf("%s: %d KB kept, an ordinary one keeps %d KB", name, kept>>10, ordinary>>10)
			}
		}); err != nil {
			t.Fatal(err)
		}
	})

	// Values that come from headers, not from the document.
	t.Run("envelope header", func(t *testing.T) {
		doc := keptDoc(keptEvent, now)
		const ua = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Mobile Safari/537.36"
		parse := func(edit func(*EventContext, func(string) string), long func(string) string) func() any {
			return func() any {
				c := ctx
				c.UserAgent = ua
				edit(&c, long)
				raw := bytes.Replace(doc, []byte(`"sdk":`), []byte(`"no":`), 1)
				raw = bytes.Replace(raw, []byte(`"event_id"`), []byte(`"no2"`), 1)
				ev, body, _ := Normalise(raw, c, site, now)
				evs, up, start, _ := parseSession([]byte(`{"sid":"e2d8c5b0","did":"u","init":true,"started":`+string(must(json.Marshal(now.Unix())))+`,"attrs":{}}`), c, site, now)
				return keep(ev, body, evs, up, start)
			}
		}
		same := func(s string) string { return strings.Clone(s) }
		for name, edit := range map[string]func(*EventContext, func(string) string){
			"event id":    func(c *EventContext, f func(string) string) { c.EventID = f("fc6d8c0c43fc4630ad850ee518f1b9d0") },
			"sdk name":    func(c *EventContext, f func(string) string) { c.SDKName = f("sentry.python") },
			"sdk version": func(c *EventContext, f func(string) string) { c.SDKVersion = f("2.1.0") },
			"user agent":  func(c *EventContext, f func(string) string) { c.UserAgent = f(ua) },
			"os version": func(c *EventContext, f func(string) string) {
				c.UserAgent = "Mozilla/5.0 (Linux; Android " + f("14") + "; Pixel 8) Chrome/126.0"
			},
		} {
			ordinary := memtest.Kept(parse(edit, same))
			for _, s := range memtest.Shapes {
				checkKept(t, name+", "+s.Name, ordinary, parse(edit, func(v string) string { return s.Make(v, 64<<10) }))
			}
		}
	})
}
