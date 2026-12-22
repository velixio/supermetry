package otlpingest

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// The keys were recorded with v0.1.37's scrubber, which kept quoted values: the
// issues of these errors must keep their events.
var secretTexts = []struct{ text, spanKey, bodyKey string }{
	{`login failed: password='hunter2xyz' for 12`, "19b92d5a470b820157ad94e620c236b6d2e095442a5dd638b237c69cd9ad684d", "b7ecec16af7ccc15d58d103e8f3917fe4ea5a07425be98cea65183f58a046378"},
	{`{"api_key": "hunter2xyz", "n": 3}`, "6718b6e8b761eb770ba98d1d87672249c93194ebe57e524920a9cb0be009b9fe", "8abbfcec9837a080bca6fe3084cc9a23eb8bf6f88b7583bb33a1b2ac6b5e8b2a"},
	{`DB_PASSWORD=hunter2xyz is wrong`, "7c5f7849d84861cf3145b7ee20c462fd6247b41387e73661d26726ef492e2742", "42f3625dac2cb00429e0dad12efebe433b495e3c17196adeec67663d9d7f0e1f"},
	{`plain text 42`, "020f16a1300c15267fbd4124a01d084f1e7ce023f5eaf2d9e67e3a259b2ec999", "e81250120f17e018bbca303b26024150b37913865f236a3113ceca6da42102d4"},
	{strings.Repeat("token='hunter2xyz' ", 400), "9f8fd75665f2413e5039efc085228b7519254986fb8b1648e95c8f09962526a2", "4c052cdc25bbe5b1e1a43a801fbd5dea2e92f6c08390feb26f3e5b039bf76f54"},
}

func TestSecretValuesInSpansAndLogs(t *testing.T) {
	site := testSite()
	stack := "Traceback (most recent call last):\n  File \"a.py\", line 3\n    login(password='hunter2xyz')\nE: api_key=\"hunter2xyz\""
	for _, c := range secretTexts {
		exc := []*commonpb.KeyValue{kv("exception.type", "E"), kv("exception.message", c.text), kv("exception.stacktrace", stack)}
		span := mkSpan(1, 1, 0, "GET /x", tracepb.Span_SPAN_KIND_SERVER, 5*time.Second, 80*time.Millisecond)
		span.Events = []*tracepb.Span_Event{{Name: "exception", TimeUnixNano: span.StartTimeUnixNano + 1_000_000, Attributes: exc}}
		_, errs, _ := Convert(request([]*commonpb.KeyValue{kvStr("service.name", "api")}, span), site, testNow)
		if len(errs) != 1 {
			t.Fatalf("%d span errors", len(errs))
		}
		recs, _, _ := NormaliseLogs(logsReq([]*commonpb.KeyValue{kv("service.name", "api")},
			logRec(logspb.SeverityNumber_SEVERITY_NUMBER_ERROR, "Exception", exc...),
			logRec(logspb.SeverityNumber_SEVERITY_NUMBER_ERROR, c.text, kv("note", c.text))), SiteContext{ID: site.ID}, testNow)
		evs, _ := logIssueEvents(recs, 100)
		if len(evs) != 2 {
			t.Fatalf("%d log errors", len(evs))
		}
		if errs[0].Fingerprint != c.spanKey || evs[0].Fingerprint != c.spanKey || evs[1].Fingerprint != c.bodyKey {
			t.Errorf("%.40s: keys %q %q %q", c.text, errs[0].Fingerprint, evs[0].Fingerprint, evs[1].Fingerprint)
		}
		if !strings.Contains(errs[0].Frames, "login(password='[token]')") || errs[0].Frames != evs[0].Frames {
			t.Errorf("frames %q and %q", errs[0].Frames, evs[0].Frames)
		}
		js, err := json.Marshal([]any{errs, evs, recs})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(js), "hunter2xyz") {
			t.Errorf("stored: %.400s", js)
		}
	}
}
