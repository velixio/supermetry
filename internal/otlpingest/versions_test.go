package otlpingest

import (
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"supermetry/internal/appingest"
	"supermetry/internal/sentryingest"
	"supermetry/internal/spans"
)

// See sentryingest/versions.go.
func TestVersionsAreNoAddresses(t *testing.T) {
	const text = "my-app@1.0.0 on OpenJDK 21.0.5.1 for john@1.0.0.example.com at 21.0.5.2"
	const want = "my-app@1.0.0 on OpenJDK 21.0.5.1 for [email] at [ip]"
	rec := logRec(logspb.SeverityNumber_SEVERITY_NUMBER_ERROR, text, kv("java.version", "21.0.5.1"), kv("peer", "21.0.5.2"), kv("note", text))
	recs, _, _ := NormaliseLogs(logsReq(nil, rec), SiteContext{ID: 42, HashSecret: logSecret}, testNow)
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	if a := recs[0].Attributes; recs[0].Body != want || a["java.version"] != "21.0.5.1" || a["peer"] != "[ip]" || a["note"] != want {
		t.Errorf("log %q %v", recs[0].Body, a)
	}
	if recs[0].GroupText != sentryingest.GroupingText(text) {
		t.Errorf("the log groups by %q", recs[0].GroupText)
	}

	sp := &tracepb.Span{Events: []*tracepb.Span_Event{{Name: "exception", Attributes: []*commonpb.KeyValue{kv("exception.type", "E"), kv("exception.message", text)}}}}
	evs := exceptionEvents(sp, resourceInfo{}, spans.Span{Start: testNow}, 1)
	if len(evs) != 1 || evs[0].Title != "E: "+want {
		t.Fatalf("events %+v", evs)
	}
	old, _ := appingest.GroupingKey(evs[0], appingest.Body{Exceptions: []appingest.Exception{{Type: "E", Value: sentryingest.GroupingText(text)}}, Message: want}, nil)
	if evs[0].Fingerprint != old {
		t.Error("the exception groups in another way")
	}
}
