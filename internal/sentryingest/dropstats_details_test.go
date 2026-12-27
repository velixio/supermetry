package sentryingest

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/obsquota"
	"supermetry/internal/spans"
)

// An error that is stored without its stack, crash dump, event or details
// counts once, and so do reports, session updates, logs and spans that are lost.
func TestIncompleteErrorsAndLostItemsReachDropStats(t *testing.T) {
	pool, vite := dropPool(t), loadVite(t)
	id := strings.Repeat("1", 32)
	one := func(reason string) map[string]int { return map[string]int{"42/" + reason: 1} }
	symbolicate := func(mut ...func(*SymbolicatorConfig)) func(*testing.T, *env) {
		return func(t *testing.T, e *env) {
			s, _, _ := dumpSymbolicator(t, true, mut...)
			s.cfg.Deliver = nil
			e.h.WithSymbolicator(s)
		}
	}
	noRoom := func(c *SymbolicatorConfig) { c.MinidumpInflightBytes = 1 }
	fullBodies := func(_ *testing.T, e *env) { e.bodies.full = true }
	both := func(fs ...func(*testing.T, *env)) func(*testing.T, *env) {
		return func(t *testing.T, e *env) {
			for _, f := range fs {
				f(t, e)
			}
		}
	}
	send := func(body string) func(*testing.T) *http.Request {
		return func(*testing.T) *http.Request { return post(fdPath, fdQuery, body, nil) }
	}
	upload := func(dump []byte, parts ...formPart) func(*testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			body, ct := multipartBody(t, append([]formPart{{minidumpFileField, "x.dmp", dump}}, parts...)...)
			return dumpRequest(t, dumpURL, body, ct, true)
		}
	}
	item := func(kind, payload string) string { return itemEnv(id, [2]string{`{"type":"` + kind + `"}`, payload}) }
	large := append(appDump(), make([]byte, MaxMinidump)...)
	badPart := formPart{"sentry__1", "", []byte("x")}
	report := `{"contexts":{"feedback":{"message":"broken"}}}`
	session := sessionEnvelope(`{"sid":"s1","init":false,"started":"2026-11-17T13:50:00Z","status":"crashed","errors":1}`)
	logs := func(_ *testing.T, e *env) { e.h.WithLogs(&logSink{}, nil) }
	cases := []struct {
		name    string
		prepare func(*testing.T, *env)
		request func(*testing.T) *http.Request
		code    int
		stored  bool // the event reaches the intake
		want    map[string]int
	}{
		{"good dump", symbolicate(), send(envelopeWithDump(id, appDump())), 200, true, map[string]int{}},
		{"damaged dump", symbolicate(), send(envelopeWithDump(id, []byte("MDMP damaged"))), 200, true, one("app_minidump_unreadable")},
		{"dump too large", symbolicate(), send(envelopeWithDump(id, large)), 200, true, one("app_minidump_unreadable")},
		{"filtered event with a large dump", symbolicate(), func(*testing.T) *http.Request {
			return post(fdPath, fdQuery, envelopeWithDump(id, large), map[string]string{"User-Agent": "Googlebot/2.1"})
		}, 200, false, one("app_filtered")},
		{"filtered upload without its event", symbolicate(), func(t *testing.T) *http.Request {
			r := upload(appDump(), badPart)(t)
			r.Header.Set("User-Agent", "Googlebot/2.1")
			return r
		}, 200, false, one("app_filtered")},
		{"dump in an envelope without an event", symbolicate(), send(itemEnv(id, [2]string{`{"type":"attachment","attachment_type":"event.minidump","filename":"x.dmp"}`, string(appDump())})),
			200, false, one("app_invalid")},
		{"symbolication fails", symbolicate(func(c *SymbolicatorConfig) { c.Resolvers = []Resolver{panicResolver{}} }),
			send(envelopeWithDump(id, appDump())), 200, true, one("app_details_skipped")},
		{"no room for the dump", symbolicate(noRoom), send(envelopeWithDump(id, appDump())), 200, true, one("app_details_skipped")},
		{"no room for the dump and the details", both(symbolicate(noRoom), fullBodies), send(envelopeWithDump(id, appDump())), 200, true, one("app_details_skipped")},
		{"no room for the details after the dump", both(symbolicate(), fullBodies), send(envelopeWithDump(id, appDump())), 200, true, one("app_details_skipped")},
		{"source maps skipped", func(t *testing.T, e *env) {
			symbolicate()(t, e)
			e.h.symb.Close()
		}, send(jsEnvelope(vite, id, "1.0.0")), 200, true, one("app_details_skipped")},
		{"no room for the details", fullBodies, send(eventEnvelope(id)), 200, true, one("app_details_skipped")},
		{"upload without its event", symbolicate(), upload(appDump(), badPart), 200, true, one("app_minidump_event_lost")},
		{"upload with a damaged whole event", symbolicate(), upload(appDump(), formPart{"sentry", "", []byte(`{"release":`)}), 200, true, one("app_minidump_event_lost")},
		{"upload with a whole event that is too large", symbolicate(), upload(appDump(), formPart{"sentry", "", make([]byte, MaxEventBytes+1)}), 200, true, one("app_minidump_event_lost")},
		{"upload with an empty event", symbolicate(), upload(appDump(), formPart{"sentry", "", []byte("null")}), 200, true, map[string]int{}},
		{"upload with a damaged and a good event", symbolicate(), upload(appDump(), formPart{"sentry", "", []byte("x")}, formPart{"sentry", "", []byte("{}")}), 200, true, map[string]int{}},
		{"upload of another file", symbolicate(), upload([]byte("x")), 400, false, one("app_minidump_unreadable")},
		{"upload over the project's limit", both(symbolicate(), func(_ *testing.T, e *env) {
			e.h.WithSpikeLimit(1)
			for e.h.spike.take(fdSite, 1, *e.now) {
			}
		}), upload(appDump(), badPart), 429, false, one("app_rate_limited")},
		{"spans over the limit", func(_ *testing.T, e *env) { e.h.WithSpans(&spanSink{}, spans.NewBudget(1)) },
			send(itemEnv(txEventID, txItem(txPayload("", txSpan("1111111111111111", txRoot, "x", "d", 0, 0.01))),
				v2ItemEnv(v2Container(v2Item("2222222222222222", "", true, "GET /x", 0, 0.1, "{}"))))), 200, false, one("app_spans_rate_limited")},
		{"log item too large", logs, send(item("log", strings.Repeat("x", MaxLogItemBytes+1))), 200, false, one("app_invalid")},
		{"log item invalid", logs, send(item("log", "x")), 200, false, one("app_invalid")},
		{"client report invalid", nil, send(item("client_report", "x")), 200, false, one("app_invalid")},
		{"feedback invalid", nil, send(item("feedback", "x")), 200, false, one("app_invalid")},
		{"feedback queue", func(_ *testing.T, e *env) { e.h.WithFeedback(&feedbackSink{full: true}) }, send(item("feedback", report)), 503, false, one("app_request_busy")},
		{"feedback stored", func(_ *testing.T, e *env) { e.h.WithFeedback(&feedbackSink{}) }, send(item("feedback", report)), 200, false, map[string]int{}},
		{"session queue", func(_ *testing.T, e *env) { e.h.WithSessions(&sessionSink{full: true}) }, send(session), 200, false, one("app_not_stored")},
		{"session stored", func(_ *testing.T, e *env) { e.h.WithSessions(&sessionSink{}) }, send(session), 200, false, map[string]int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := pool.Exec(t.Context(), `delete from site_drop_daily`); err != nil {
				t.Fatal(err)
			}
			e := withDropStats(newEnv(t), pool)
			e.reg.sites[fdSite].App.HashSecret = testSecret
			if c.prepare != nil {
				c.prepare(t, e.env)
			}
			if w := e.do(c.request(t)); w.Code != c.code {
				t.Fatalf("status %d, want %d: %s", w.Code, c.code, w.Body)
			}
			if c.stored {
				recvQueued(t, e.intake)
			}
			if e.h.symb != nil {
				e.h.symb.Close() // waits until the worker has counted
			}
			if got := e.rows(t); !maps.Equal(got, c.want) {
				t.Errorf("drops = %v, want %v", got, c.want)
			}
		})
	}
}

type panicResolver struct{}

func (panicResolver) Wants(b appingest.Body) bool { return len(b.Minidump) > 0 }
func (panicResolver) Resolve(context.Context, appingest.Event, *appingest.Body, *Symbolicator) (int, int) {
	panic("broken resolver")
}

// Records that a nearly full queue leaves out are rejected, as for OTLP logs.
func TestLogRecordsLeftOutCountAsRejected(t *testing.T) {
	pool := dropPool(t)
	e, sink, _ := newLogEnv(t, 0)
	sink.room = 1
	quota := obsquota.New(pool, func() time.Time { return *e.now })
	e.h.WithLogs(sink, quota)
	if w := e.do(post(fdPath, fdQuery, jsLogEnvelope(t), nil)); w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if err := quota.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(t.Context(), `select accepted||'/'||rejected from obs_ingest_daily`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprint(1, "/", 2); got != want {
		t.Errorf("accepted/rejected = %s, want %s", got, want)
	}
}
