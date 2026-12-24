package sentryingest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// electronParts cuts an event as @sentry/electron 8.6.0 does: after the last quote within
// 20300 bytes, or else after the next one. Without a quote the SDK also cuts at spaces;
// this does not, because where a part ends makes no difference to the server.
func electronParts(event []byte) (out []formPart) {
	for len(event) > 0 {
		end := len(event)
		if end > 20300 {
			if end = bytes.LastIndexByte(event[:20302], '"') + 1; end == 0 {
				end = 20300 + bytes.IndexByte(event[20300:], '"') + 1
			}
		}
		out = append(out, formPart{fmt.Sprintf("sentry__%d", len(out)+1), "", event[:end]})
		event = event[end:]
	}
	return out
}

// electronEvent is what the SDK's ElectronMinidump integration sends for a crash of the
// main process, with enough breadcrumbs for several parts.
func electronEvent(crumbs int) []byte {
	list := []any{}
	for i := range crumbs {
		list = append(list, map[string]any{"timestamp": 1.8e9 + float64(i), "category": "electron", "type": "ui", "message": fmt.Sprintf("step %d für jane@example.com, password=hunter2", i)})
	}
	raw, _ := json.Marshal(map[string]any{
		"event_id": "0123456789abcdef0123456789abcdef", "level": "fatal", "platform": "native", "release": "my-app@1.0.0", "environment": "prod",
		"sdk":  map[string]any{"name": "sentry.javascript.electron", "version": "8.6.0"},
		"tags": map[string]any{"event.environment": "native", "event.origin": "electron", "event.process": "browser", "plan": "pro"},
		"user": map[string]any{"id": "u-1", "email": "jane@example.com", "ip_address": "203.0.113.9"}, "breadcrumbs": list,
		"contexts": map[string]any{"runtime": map[string]any{"name": "Electron", "version": "40.10.6"}},
	})
	return raw
}

var electronFields = []formPart{
	{"upload_file_minidump", "x.dmp", nil}, // filled in by uploadParts
	{"ptype", "", []byte("browser")}, {"process_type", "", []byte("browser")}, {"platform", "", []byte("linux")}, {"prod", "", []byte("Electron")}, {"ver", "", []byte("40.10.6")}, {"_productName", "", []byte("fixture")},
	{"sentry___initialScope", "", []byte(`{"release":"scope@1.0.0","environment":"scope","user":{"id":"u-2"},"tags":{"plan":"free","team":"a"},"extra":{"note":"zqextra"}}`)},
}

func uploadParts(t *testing.T, e *env, parts ...formPart) {
	t.Helper()
	fields := slices.Clone(electronFields)
	fields[0].data = appDump()
	body, ct := multipartBody(t, append(fields, parts...)...)
	if w := e.do(dumpRequest(t, dumpURL, body, ct, true)); w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	e.assertReleased(t)
}

func TestElectronCrashEventInParts(t *testing.T) {
	parts := electronParts(electronEvent(700))
	if len(parts) < 5 {
		t.Fatalf("%d parts", len(parts))
	}
	backwards := slices.Clone(parts)
	slices.Reverse(backwards)
	later := formPart{"sentry__2", "", []byte("zqdoubled")}
	for name, sent := range map[string][]formPart{
		"in order": parts, "out of order": backwards, "doubled": append(slices.Clone(parts), later, later), "one part": electronParts(electronEvent(3)),
	} {
		t.Run(name, func(t *testing.T) {
			e := dumpEnv(t)
			uploadParts(t, e, sent...)
			q, b := recvQueued(t, e.intake), e.waitBody(t)
			if q.Event.Release != "my-app@1.0.0" || q.Event.Environment != "prod" || q.Event.Kind != "crash" || q.Event.InstallID != "u-1" || b.SDK.Name != "sentry.javascript.electron" {
				t.Errorf("event %+v, SDK %+v", q.Event, b.SDK)
			}
			if b.Tags["plan"] != "pro" || b.Tags["team"] != "" || b.Tags["process"] != "main" || b.Contexts["runtime"]["name"] != "Electron" {
				t.Errorf("tags %v, contexts %v", b.Tags, b.Contexts)
			}
			if len(b.Breadcrumbs) == 0 || b.Breadcrumbs[len(b.Breadcrumbs)-1].Message[len("step "):] == "" || !strings.HasSuffix(b.Breadcrumbs[0].Message, "für [email], password=[token]") {
				t.Errorf("breadcrumbs %+v", b.Breadcrumbs)
			}
			if q.Event.Symbolication != "ok" || b.Exceptions[0].Frames[1].Function != "crash_here" {
				t.Errorf("the dump was not used: %+v", b.Exceptions)
			}
			if all := fmt.Sprintf("%+v %+v", b, q.Event); strings.Contains(all, "jane") || strings.Contains(all, "hunter2") || strings.Contains(all, "203.0.113.9") || strings.Contains(all, "zq") {
				t.Errorf("not scrubbed: %s", all)
			}
			if n := e.h.Stats().Snapshot()["minidump_event_dropped"]; n != 0 {
				t.Errorf("%d events dropped", n)
			}
		})
	}
}

// Parts that make no event cost the event, not the crash.
func TestElectronCrashWithBadParts(t *testing.T) {
	parts := electronParts(electronEvent(700))
	n := len(parts)
	// Without its second part this is JSON too, with a wrong list.
	gap := []formPart{{"sentry__1", "", []byte(`{"release":"wrong@1.0.0","tags":{"a":"1",`)}, {"sentry__3", "", []byte(`"c":"3"}}`)}}
	large := append([]formPart{}, parts[0])
	for i := 2; i <= 80; i++ {
		large = append(large, formPart{fmt.Sprintf("sentry__%d", i), "", bytes.Repeat([]byte("a"), 20300)})
	}
	// The quote in the long text is the first place for a cut, and Electron cuts before it.
	long := electronParts([]byte(`{"release":"wrong@1.0.0","message":"` + strings.Repeat("a", 30_000) + `\" jane","environment":"x"}`))
	long[1].data = long[1].data[:20320]
	if joined := slices.Concat(long[0].data, long[1].data, long[2].data); !json.Valid(joined) {
		t.Fatalf("a part that was cut shows: %d parts", len(long))
	}
	grows := []byte(`{"release":"wrong@1.0.0","message":"` + strings.Repeat("<", 400<<10) + `"}`) // written as \u003c
	for name, sent := range map[string][]formPart{
		"the first is missing": parts[1:], "one is missing": append(slices.Clone(parts[:2]), parts[3:]...), "the last is missing": parts[:n-1], "a gap that is JSON": gap,
		"one was cut": long, "too large together": large,
		"one is too large":     append([]formPart{{"sentry__1", "", bytes.Repeat([]byte("a"), MaxEventBytes+1)}}, parts[1:]...),
		"too large once built": electronParts(grows), "no JSON": {{"sentry__1", "", []byte("x")}}, "empty": {{"sentry__1", "", nil}},
		"a list": {{"sentry__1", "", []byte(`[]`)}}, "null": {{"sentry__1", "", []byte(`null`)}}, "the whole is null too": {{"sentry", "", []byte("null")}, {"sentry__1", "", []byte("x")}},
	} {
		t.Run(name, func(t *testing.T) {
			e := dumpEnv(t)
			uploadParts(t, e, sent...)
			q, b := recvQueued(t, e.intake), e.waitBody(t)
			if q.Event.Release != "scope@1.0.0" || q.Event.Kind != "crash" || b.Exceptions[0].Frames[1].Function != "crash_here" {
				t.Errorf("event %+v", q.Event)
			}
			if n := e.h.Stats().Snapshot()["minidump_event_dropped"]; n != 1 {
				t.Errorf("%d events counted as dropped", n)
			}
		})
	}
}

// A renderer's crash has only what the SDK knew at the start of the app.
func TestElectronCrashWithInitialScopeOnly(t *testing.T) {
	e := dumpEnv(t)
	uploadParts(t, e)
	q, b := recvQueued(t, e.intake), e.waitBody(t)
	if q.Event.Release != "scope@1.0.0" || q.Event.Environment != "scope" || q.Event.InstallID != "u-2" || b.Tags["team"] != "a" || strings.Contains(fmt.Sprintf("%+v", b), "zqextra") {
		t.Errorf("event %+v, tags %v", q.Event, b.Tags)
	}
	for _, scope := range []string{"x", "[]", "null", `{"release":1,"user":"x","tags":7}`, `{"tags":{"a":"` + strings.Repeat("x", maxInitialScope) + `"}}`} {
		payload, err := minidumpEvent(parseParts(t, formPart{initialScopeField, "", []byte(scope)}), "00000000000000000000000000000001")
		if err != nil || len(payload) > 200 {
			t.Errorf("scope %.40s: %v %s", scope, err, payload)
		}
	}
}

// An event has the whole scope of the moment. What it lacks the app has removed since it
// started, so the values of the start must not come back.
func TestElectronEventWinsOverInitialScope(t *testing.T) {
	scope := formPart{initialScopeField, "", []byte(`{"release":"start@1","environment":"start","user":{"id":"start-user"},"tags":{"role":"admin"}}`)}
	for name, event := range map[string]formPart{
		"no user and tags": {"sentry__1", "", []byte(`{"message":"m"}`)}, "empty ones": {"sentry__1", "", []byte(`{"user":{},"tags":{}}`)}, "a whole event": {"sentry", "", []byte(`{"user":null}`)},
	} {
		payload, err := minidumpEvent(parseParts(t, scope, event), "00000000000000000000000000000001")
		if err != nil || strings.Contains(string(payload), "start") || strings.Contains(string(payload), "admin") {
			t.Errorf("%s: %v %s", name, err, payload)
		}
	}
	e := dumpEnv(t)
	uploadParts(t, e, formPart{"sentry", "", []byte("null")}, formPart{"sentry__1", "", []byte(`{"release":"now@1.0.0","user":{}}`)})
	q, b := recvQueued(t, e.intake), e.waitBody(t)
	if q.Event.Release != "now@1.0.0" || q.Event.InstallID != "" || q.Event.Environment == "scope" || b.Tags["plan"] != "" {
		t.Errorf("event %+v, tags %v", q.Event, b.Tags)
	}
}

// The scope has a limit of its own and leaves the other fields their room.
func TestInitialScopeLeavesRoomForFields(t *testing.T) {
	head := `{"release":"start@1","extra":"`
	for size, release := range map[int]string{maxInitialScope: "start@1", maxInitialScope + 1: ""} {
		scope := head + strings.Repeat("x", size-len(head)-2) + `"}`
		form := parseParts(t, formPart{initialScopeField, "", []byte(scope)}, formPart{"ptype", "", []byte("gpu")}, formPart{"ver", "", []byte("40")}, formPart{"prod", "", []byte("App")})
		if form.fields["ptype"] != "gpu" || form.fields["ver"] != "40" || form.fields["prod"] != "App" {
			t.Errorf("%d bytes: fields %v", size, form.fields)
		}
		if m, _ := decodeObject(form.scope); fmt.Sprint(m["release"]) != release && (release != "" || m != nil) {
			t.Errorf("%d bytes: scope %.60s", size, form.scope)
		}
	}
	form := parseParts(t, formPart{initialScopeField, "", []byte(`{"release":"start@1"}`)}, formPart{"sentry[release]", "", []byte("set@2")})
	payload, err := minidumpEvent(form, "00000000000000000000000000000001")
	if err != nil || !strings.Contains(string(payload), "set@2") {
		t.Errorf("%v %s", err, payload)
	}
}

func parseParts(t *testing.T, parts ...formPart) minidumpForm {
	t.Helper()
	body, ct := multipartBody(t, parts...)
	form, err := parseMinidumpForm(body.Bytes(), strings.TrimPrefix(ct, "multipart/form-data; boundary="))
	if err != nil {
		t.Fatal(err)
	}
	return form
}

func TestEventPartNumber(t *testing.T) {
	for name, want := range map[string]int{"sentry__1": 1, "sentry__10": 10, "sentry__100": 100, "sentry__101": 0, "sentry__0": 0, "sentry__01": 0, "sentry__-1": 0, "sentry__+1": 0, "sentry__": 0,
		"sentry__1x": 0, "sentry___1": 0, "sentry_1": 0, "sentry": 0, "1": 0, "xsentry__1": 0, "sentry__99999999999999999999": 0} {
		if got := eventPartNumber(name); got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
}

func TestEventPartsStayInTheBudget(t *testing.T) {
	event := electronEvent(6000)
	parts := electronParts(event)
	backwards := slices.Clone(parts)
	slices.Reverse(backwards)
	whole := formPart{"sentry", "", []byte(`{"release":"whole"}`)}
	noise := make([]formPart, 98)
	for i := range noise {
		noise[i] = formPart{fmt.Sprintf("sentry__%d", i+1), "", bytes.Repeat([]byte("a"), 150<<10)}
	}
	for name, c := range map[string]struct {
		parts []formPart
		want  []byte
	}{
		"in order": {parts, event}, "out of order": {backwards, event}, "a whole event after them": {append(slices.Clone(parts), whole), whole.data},
		"a whole event before them": {append([]formPart{whole}, parts...), whole.data}, "far too much": {noise, nil}, "with a scope": {append([]formPart{{initialScopeField, "", []byte(`{"release":"start"}`)}}, parts...), event},
	} {
		body, ct := multipartBody(t, c.parts...)
		_, boundary, _ := strings.Cut(ct, "boundary=")
		b := newBodyBudget(DefaultBodyBudget)
		lease := b.lease()
		form, err := readMinidumpForm(body.Bytes(), boundary, lease)
		if err != nil || !bytes.Equal(form.sentry, c.want) {
			t.Errorf("%s: err %v, %d bytes, want %d", name, err, len(form.sentry), len(c.want))
		}
		if want := int64(cap(form.sentry) + cap(form.scope)); lease.held != want {
			t.Errorf("%s: holds %d, want %d", name, lease.held, want)
		}
		if peak := b.peak.Load(); peak > 5*MaxEventBytes/2 {
			t.Errorf("%s: reserved %d KiB", name, peak>>10)
		}
		lease.close()
		// Every step gives the budget back when it runs out.
		for limit := int64(1); limit < b.peak.Load(); limit += 200 << 10 {
			small := newBodyBudget(limit)
			lease := small.lease()
			if _, err := readMinidumpForm(body.Bytes(), boundary, lease); err != errBodyBudget {
				t.Errorf("%s: %v with a budget of %d", name, err, limit)
			}
			lease.close()
			if small.used.Load() != 0 {
				t.Errorf("%s: %d bytes left", name, small.used.Load())
			}
		}
	}

	var many []formPart
	for range maxMinidumpParts + 1 {
		many = append(many, formPart{"sentry__1", "", []byte("{}")})
	}
	body, ct := multipartBody(t, many...)
	if _, err := parseMinidumpForm(body.Bytes(), strings.TrimPrefix(ct, "multipart/form-data; boundary=")); err != errMinidumpForm {
		t.Errorf("%d parts: %v", len(many), err)
	}
}
