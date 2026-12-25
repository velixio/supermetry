package otlpingest

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"supermetry/internal/appingest"
	"supermetry/internal/db"
	"supermetry/internal/obslogs"
	"supermetry/internal/obsmetrics"
	"supermetry/internal/sites"
	"supermetry/internal/spans"
	"supermetry/internal/testpg"
)

// proto.Marshal refuses invalid UTF-8, so a test puts these marks into the texts and
// replaces them in the encoded message. They are as long as what they stand for.
const (
	badMark = "@@@" // for a broken byte between two NULs
	nulMark = "^^^" // for NULs only
)

func breakTexts(b []byte) []byte {
	b = bytes.ReplaceAll(b, []byte(badMark), []byte("\x00\xff\x00"))
	return bytes.ReplaceAll(b, []byte(nulMark), []byte("\x00\x00\x00"))
}

func encoded(t *testing.T, messages ...proto.Message) []byte {
	t.Helper()
	var out []byte
	for _, m := range messages {
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, msg(1, b)...)
	}
	return breakTexts(out)
}

func TestDecodedTextIsRepaired(t *testing.T) {
	for in, want := range map[string]string{
		"plain": "plain", "é \ufffd": "é \ufffd", "a\x00b": "ab", "\x00": "",
		"a\xffb": "a~b", "é\xe2\x82x": "é~~x", "\xed\xa0\x80": "~~~", "\x00\xc3": "~",
	} {
		id := bytes.Repeat([]byte("\x00\xff"), 8)
		raw := []byte("\x00\xff")
		span := msg(2, msg(1, id), msg(5, []byte(in)), msg(9, msg(1, []byte("k")), msg(2, msg(7, raw))))
		req, err := DecodeProto(msg(1, msg(2, span)))
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		got := req.ResourceSpans[0].ScopeSpans[0].Spans[0]
		if got.Name != want {
			t.Errorf("%q is decoded as %q, want %q", in, got.Name, want)
		}
		if !bytes.Equal(got.TraceId, id) || !bytes.Equal(got.Attributes[0].Value.GetBytesValue(), raw) {
			t.Errorf("%q: bytes were changed: %x, %x", in, got.TraceId, got.Attributes[0].Value.GetBytesValue())
		}
	}
}

// A broken byte does not hide from the rules for URLs what is personal around it.
func TestBrokenByteInAURL(t *testing.T) {
	for _, raw := range []string{
		"http://TOKEN@@@@h.example/a", "http://user:123@@@@h.example/a", "http://TOKEN@@@:pw@h.example/a",
		"http://h.example/u/TOKEN@@@@example.com", "http://h.example/u/TOKEN@example@@@.com", "http://h.example/t/TOKEN12345678@@@TOKEN12345678/x",
	} {
		for _, kind := range []tracepb.Span_SpanKind{tracepb.Span_SPAN_KIND_CLIENT, tracepb.Span_SPAN_KIND_SERVER} {
			path := raw[strings.Index(raw, "h.example")+len("h.example"):]
			span := mkSpan(1, 1, 0, "GET "+path, kind, 10*time.Second, time.Second, kvStr("http.request.method", "GET"), kvStr("url.full", raw), kvStr("url.path", path))
			req, err := DecodeProto(encoded(t, request(nil, span).ResourceSpans[0]))
			if err != nil {
				t.Fatal(err)
			}
			got, _, rejected := Convert(req, testSite(), testNow)
			if len(got) != 1 || rejected != 0 {
				t.Fatalf("%q: %d spans, %d rejected", raw, len(got), rejected)
			}
			if shown := fmt.Sprintf("%+v", got[0]); strings.Contains(shown, "TOKEN") || strings.Contains(shown, "123@") || strings.Contains(shown, "user:") {
				t.Errorf("%q, %v: %s", raw, kind, shown)
			}
		}
	}
}

func TestAttributeWithABrokenKeyIsDropped(t *testing.T) {
	kvs := func(attrs []*commonpb.KeyValue) (out string) {
		for _, a := range attrs {
			out += a.Key + "=" + a.Value.GetStringValue() + " "
		}
		return out
	}
	const want = "user.id=2 =4 \ufffd=5 last=6 "
	span := mkSpan(1, 1, 0, "n", tracepb.Span_SPAN_KIND_SERVER, time.Second, time.Second,
		kvStr("user.id"+badMark, "1"), kvStr("user.id"+nulMark, "2"), kvStr(badMark, "3"), kvStr("", "4"), kvStr("\ufffd", "5"), kvStr("last", "6"))
	list := &commonpb.KeyValueList{Values: []*commonpb.KeyValue{kvStr(badMark+"a", "1"), kvStr("b", "2")}}
	span.Events = []*tracepb.Span_Event{{Attributes: []*commonpb.KeyValue{{Key: "map", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_KvlistValue{KvlistValue: list}}}}}}
	req, err := DecodeProto(encoded(t, request(nil, span).ResourceSpans[0]))
	if err != nil {
		t.Fatal(err)
	}
	got := req.ResourceSpans[0].ScopeSpans[0].Spans[0]
	if text := kvs(got.Attributes); text != want {
		t.Errorf("attributes = %q, want %q", text, want)
	}
	if text := kvs(got.Events[0].Attributes[0].Value.GetKvlistValue().Values); text != "b=2 " {
		t.Errorf("map = %q, want b only", text)
	}
	attr := func(key, value string) string { return `{"key":"` + key + `","value":{"stringValue":"` + value + `"}}` }
	body := `{"resourceSpans":[{"resource":{"attributes":[` + strings.Join([]string{attr("user.id\xff", "1"), attr(`user.id\u0000`, "2"), attr("last", "3\xff")}, ",") + `]}}]}`
	fromJSON, err := DecodeJSON([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if text := kvs(fromJSON.ResourceSpans[0].Resource.Attributes); text != "user.id=2 last=3\ufffd " {
		t.Errorf("JSON attributes = %q", text)
	}
	// Also in a body that is valid UTF-8. A whole surrogate pair is a character.
	for key, want := range map[string]string{
		`user.id\ud800`: "", `user.id\uDC00`: "", `user.id\uFFFD`: "", `user.id\ufffd`: "", "user.id\ufffd": "",
		`\ud83d\ude00`: "\U0001f600=1 ", `\u00e9`: "é=1 ", `user.id\u0000`: "user.id=1 ",
	} {
		body := `{"resourceSpans":[{"resource":{"attributes":[` + attr(key, "1") + `,` + attr("last", "2") + `]}}]}`
		req, err := DecodeJSON([]byte(body))
		if err != nil {
			t.Errorf("%q: %v", key, err)
			continue
		}
		if text := kvs(req.ResourceSpans[0].Resource.Attributes); text != want+"last=2 " {
			t.Errorf("%q: JSON attributes = %q", key, text)
		}
	}
}

// fill sets every text field below m to a text with marks. Of a choice of fields it takes
// the one with the number pick, or the first one when it is deep in values that hold values.
func fill(m protoreflect.Message, pick, depth int) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if one := fd.ContainingOneof(); one != nil && !one.IsSynthetic() {
			choice := 0
			if depth < 10 {
				choice = pick % one.Fields().Len()
			}
			if one.Fields().Get(choice) != fd {
				continue
			}
		}
		text := "a" + badMark + "b"
		if fd.Name() == "key" {
			text = "a" + nulMark + "b"
		}
		switch {
		case fd.Kind() == protoreflect.StringKind && fd.IsList():
			m.Mutable(fd).List().Append(protoreflect.ValueOfString(text))
		case fd.Kind() == protoreflect.StringKind:
			m.Set(fd, protoreflect.ValueOfString(text))
		case fd.Kind() != protoreflect.MessageKind:
		case fd.IsList():
			fill(m.Mutable(fd).List().AppendMutable().Message(), pick, depth+1)
		default:
			fill(m.Mutable(fd).Message(), pick, depth+1)
		}
	}
}

func texts(m protoreflect.Message) (out []string) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() == protoreflect.StringKind && fd.IsList():
			for i := range v.List().Len() {
				out = append(out, v.List().Get(i).String())
			}
		case fd.Kind() == protoreflect.StringKind:
			out = append(out, v.String())
		case fd.Kind() != protoreflect.MessageKind:
		case fd.IsList():
			for i := range v.List().Len() {
				out = append(out, texts(v.List().Get(i).Message())...)
			}
		default:
			out = append(out, texts(v.Message())...)
		}
		return true
	})
	return out
}

func TestEveryTextFieldIsRepaired(t *testing.T) {
	for name, c := range map[string]struct {
		empty  func() proto.Message
		decode func([]byte) (proto.Message, error)
	}{
		"traces": {func() proto.Message { return &tracepb.ResourceSpans{} }, func(b []byte) (proto.Message, error) {
			req, err := DecodeProto(b)
			if err != nil {
				return nil, err
			}
			return req.ResourceSpans[0], nil
		}},
		"logs": {func() proto.Message { return &logspb.ResourceLogs{} }, func(b []byte) (proto.Message, error) {
			req, err := DecodeLogs(b, ctProto)
			if err != nil {
				return nil, err
			}
			return req.ResourceLogs[0], nil
		}},
		"metrics": {func() proto.Message { return &metricspb.ResourceMetrics{} }, func(b []byte) (proto.Message, error) {
			req, err := DecodeMetricsProto(b)
			if err != nil {
				return nil, err
			}
			return req.ResourceMetrics[0], nil
		}},
	} {
		for pick := range 12 {
			sent := c.empty()
			fill(sent.ProtoReflect(), pick, 0)
			got, err := c.decode(encoded(t, sent))
			if err != nil {
				t.Errorf("%s %d: %v", name, pick, err)
				continue
			}
			list, want := texts(got.ProtoReflect()), len(texts(sent.ProtoReflect()))
			if len(list) != want || want == 0 {
				t.Errorf("%s %d: %d texts, want %d", name, pick, len(list), want)
			}
			for _, s := range list {
				if s != "a~b" && s != "ab" { // a key
					t.Errorf("%s %d: a text is %q", name, pick, s)
				}
			}
		}
	}
}

// markTexts puts a mark at the end of every text. Keys and names, such as the one of an
// exception event, keep their meaning when only NULs are taken out of them.
func markTexts(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() == protoreflect.StringKind && !fd.IsList():
			mark := badMark
			if fd.Name() == "key" || fd.Name() == "name" {
				mark = nulMark
			}
			m.Set(fd, protoreflect.ValueOfString(v.String()+mark))
		case fd.Kind() != protoreflect.MessageKind:
		case fd.IsList():
			for i := range v.List().Len() {
				markTexts(v.List().Get(i).Message())
			}
		default:
			markTexts(v.Message())
		}
		return true
	})
}

var (
	jsonValue = regexp.MustCompile(`("stringValue"\s*:\s*"(?:[^"\\]|\\.)*)"`)
	jsonKey   = regexp.MustCompile(`("key"\s*:\s*"(?:[^"\\]|\\.)*)"`)
)

type brokenRequest struct {
	name, path, ct string
	body           []byte
}

// brokenRequests are valid exports whose texts have NULs and broken bytes. They have 9 spans,
// 4 log records, 3 errors and 5 data points.
func brokenRequests(t *testing.T) []brokenRequest {
	t.Helper()
	pb := func(messages ...proto.Message) []byte {
		for _, m := range messages {
			markTexts(m.ProtoReflect())
		}
		return encoded(t, messages...)
	}
	js := func(file string) []byte {
		raw, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		body := strings.ReplaceAll(string(raw), "@NOW@", `"`+itoa(testNow.Add(-time.Minute).UnixNano())+`"`)
		body = jsonKey.ReplaceAllString(body, `$1\u0000"`)
		body = jsonValue.ReplaceAllString(body, `$1\u0000`+"\xff"+`\u0000"`)
		if !strings.Contains(body, `\u0000`+"\xff") {
			t.Fatalf("%s has no text", file)
		}
		return []byte(body)
	}
	gauge := &metricspb.ResourceMetrics{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kvStr("service.name", "orders")}},
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{Name: "queue.length", Unit: "1", Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{
			DataPoints: []*metricspb.NumberDataPoint{{
				TimeUnixNano: uint64(testNow.Add(-time.Minute).UnixNano()), Attributes: []*commonpb.KeyValue{kvStr("queue", "mail")},
				Value: &metricspb.NumberDataPoint_AsInt{AsInt: 3},
			}},
		}}}}}},
	}
	return []brokenRequest{
		{"traces", path42, ctProto, pb(goHTTP().ResourceSpans[0], nodeExpress().ResourceSpans[0])},
		{"traces as JSON", path42, ctJSON, js("python-flask.json")},
		{"logs", pathLogs42, ctProto, pb(javaAgentLogs().ResourceLogs[0])},
		{"logs as JSON", pathLogs42, ctJSON, js("logs/python_sdk.json")},
		{"metrics", pathMetrics42, ctProto, pb(gauge)},
		{"metrics as JSON", pathMetrics42, ctJSON, js("metrics/python_sdk.json")},
	}
}

// unstorable returns the texts in v that PostgreSQL refuses, in a text or a JSON column.
func unstorable(v reflect.Value) (out []string) {
	switch v.Kind() {
	case reflect.String:
		if s := v.String(); !utf8.ValidString(s) || strings.Contains(s, "\x00") || strings.Contains(s, `\u0000`) {
			out = append(out, s)
		}
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			out = unstorable(v.Elem())
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return nil
		}
		for i := range v.NumField() {
			out = append(out, unstorable(v.Field(i))...)
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return nil
		}
		for i := range v.Len() {
			out = append(out, unstorable(v.Index(i))...)
		}
	case reflect.Map:
		for _, key := range v.MapKeys() {
			out = append(out, unstorable(key)...)
			out = append(out, unstorable(v.MapIndex(key))...)
		}
	}
	return out
}

func TestBrokenTextsAreNotPassedOn(t *testing.T) {
	r := newRig(t, 0)
	logs, metrics := &logSink{}, &metricSink{}
	r.h.WithLogs(logs, nil, nil).WithMetrics(metrics, nil, nil)
	for _, req := range brokenRequests(t) {
		if w := r.post(req.path, req.body, map[string]string{"Content-Type": req.ct}); w.Code != http.StatusOK {
			t.Errorf("%s: status %d %s", req.name, w.Code, w.Body)
		}
	}
	var events []appingest.Event
	for _, q := range drainIntake(r.intake) {
		events = append(events, q.Event)
	}
	if len(r.sink.got) != 9 || len(logs.got) != 4 || len(events) != 3 || len(metrics.got) != 5 {
		t.Fatalf("%d spans, %d log records, %d errors and %d points; want 9, 4, 3 and 5", len(r.sink.got), len(logs.got), len(events), len(metrics.got))
	}
	for name, list := range map[string]any{"spans": r.sink.got, "logs": logs.got, "errors": events, "metrics": metrics.got} {
		if bad := unstorable(reflect.ValueOf(list)); len(bad) != 0 {
			t.Errorf("%s have %q", name, bad)
		}
	}
	// The keys are still recognised.
	for _, s := range r.sink.got[:5] {
		if s.Release != "1.4.0~" && s.Release != "2.0.1~" {
			t.Errorf("release of a span = %q", s.Release)
		}
	}
	if got := logs.got[0]; got.Service != "orders~" || got.Release != "3.1.0~" || got.Environment != "production~" {
		t.Errorf("log record = %+v", got)
	}
	if got := metrics.got[0].SeriesKey; got.Name != "queue.length" || got.Unit != "1~" || got.Attrs["queue"] != "mail~" {
		t.Errorf("series = %+v", got)
	}
}

func TestBrokenTextsAreStored(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(42,1,'appsite00042','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	from, to := testNow.AddDate(0, 0, -2), testNow.AddDate(0, 0, 2)
	if err := db.EnsurePartitions(ctx, pool, from, to); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDailyPartitions(ctx, pool, "metric_points", from, to); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return testNow }
	registered, err := obsmetrics.LoadRegistry(ctx, pool, 0)
	if err != nil {
		t.Fatal(err)
	}
	intake := appingest.NewIntake(appingest.Config{})
	eventWriter := appingest.NewWriter(pool, intake, appingest.WriterConfig{FlushEvery: 10 * time.Millisecond})
	spanWriter := spans.NewWriter(pool, spans.WriterConfig{Flush: 10 * time.Millisecond, Now: now}, &stats{}, nil)
	logWriter := obslogs.NewWriter(pool, obslogs.WriterConfig{Flush: time.Hour, Now: now}, &countStats{})
	metricWriter := obsmetrics.NewWriter(pool, registered, obsmetrics.WriterConfig{Now: now}, nil)
	h := NewHandler(registry{[]sites.Site{testSite()}}, intake, spanWriter, nil, nil, now).WithLogs(logWriter, nil, nil).WithMetrics(metricWriter, nil, nil)
	r := &rig{h: h}
	// All of them are queued before the first is written, so they share their batches.
	for _, req := range brokenRequests(t) {
		if w := r.post(req.path, req.body, map[string]string{"Content-Type": req.ct}); w.Code != http.StatusOK {
			t.Errorf("%s: status %d %s", req.name, w.Code, w.Body)
		}
	}
	logWriter.Close()
	metricWriter.Flush(ctx)
	running, cancel := context.WithCancel(ctx)
	done := make(chan struct{}, 2)
	go func() { _ = eventWriter.Run(running); done <- struct{}{} }()
	go func() { _ = spanWriter.Run(running); done <- struct{}{} }()
	t.Cleanup(func() { cancel(); <-done; <-done })
	var nSpans, nLogs, nEvents, nPoints int
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `select (select count(*) from spans), (select count(*) from logs), (select count(*) from app_events), (select count(*) from metric_points)`).
			Scan(&nSpans, &nLogs, &nEvents, &nPoints); err != nil {
			t.Fatal(err)
		}
		// The first value of a running total is only what later ones are compared with.
		if nSpans == 9 && nLogs == 4 && nEvents == 3 && nPoints >= 3 {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("%d spans, %d log records, %d errors and %d points are stored; want 9, 4, 3 and at least 3", nSpans, nLogs, nEvents, nPoints)
		}
	}
}
