package otlpingest

import (
	"bytes"
	"strconv"
	"testing"
	"time"

	"supermetry/internal/memtest"
	"supermetry/internal/obsmetrics"
)

// What waits in a queue must not hold the request it was read from.
func TestResultsDoNotKeepTheRequest(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	const (
		long   = 128 << 10
		margin = 40 << 10 // a log body and a stack trace may be long, and are kept twice for grouping
	)
	now := time.Now().UTC().Truncate(time.Second)
	at := []byte(strconv.FormatInt(now.UnixNano(), 10))
	attr := func(k, v string) string { return `{"key":"` + k + `","value":{"stringValue":"` + v + `"}}` }
	resource := `"resource":{"attributes":[` + attr("service.name", "billing") + `,` + attr("service.version", "1.0") + `,` + attr("deployment.environment.name", "prod") + `,` +
		attr("deployment.environment", "prod") + `,` + attr("telemetry.sdk.language", "python") + `,` + attr("telemetry.sdk.name", "opentelemetry") + `,` + attr("host.name", "h") + `]}`
	const ids = `"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"b7ad6b7169203331"`
	exception := `"attributes":[` + attr("exception.type", "ValueError") + `,` + attr("exception.message", "bad value") + `,` + attr("exception.stacktrace", "Traceback") + `,` + attr("user.id", "u-1") + `,` + attr("path", "/a") + `]`

	cases := []struct {
		name, doc string
		parse     func(raw []byte) any
	}{
		{"traces", `{"resourceSpans":[{` + resource + `,"scopeSpans":[{"spans":[
		  {` + ids + `,"name":"GET /checkout","kind":2,"startTimeUnixNano":"@NOW@","endTimeUnixNano":"@NOW@","status":{"code":2,"message":"m"},
		   "attributes":[` + attr("http.request.method", "GET") + `,` + attr("http.route", "/checkout") + `,` + attr("url.path", "/checkout") + `],
		   "events":[{"name":"exception","timeUnixNano":"@NOW@",` + exception + `}]},
		  {"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"c7ad6b7169203331","parentSpanId":"b7ad6b7169203331","name":"GET","kind":3,"startTimeUnixNano":"@NOW@","endTimeUnixNano":"@NOW@",
		   "attributes":[` + attr("http.request.method", "GET") + `,` + attr("url.full", "https://example.com/a") + `]},
		  {"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"d7ad6b7169203331","name":"GET","kind":3,"startTimeUnixNano":"@NOW@","endTimeUnixNano":"@NOW@",
		   "attributes":[` + attr("http.request.method", "GET") + `,` + attr("server.address", "example.com") + `,` + attr("url.path", "/a") + `]},
		  {"traceId":"0af7651916cd43dd8448eb211c80319c","spanId":"e7ad6b7169203331","name":"SELECT","kind":3,"startTimeUnixNano":"@NOW@","endTimeUnixNano":"@NOW@",
		   "attributes":[` + attr("db.system.name", "postgresql") + `,` + attr("db.query.text", "SELECT 1") + `,` + attr("db.operation.name", "SELECT") + `,` + attr("messaging.system", "kafka") + `,` + attr("rpc.method", "m") + `]}
		]}]}]}`, func(raw []byte) any {
			req, err := DecodeJSON(raw)
			if err != nil {
				return nil
			}
			batch, events, _ := Convert(req, testSite(), now)
			return []any{batch, events}
		}},
		{"logs", `{"resourceLogs":[{` + resource + `,"scopeLogs":[{"logRecords":[
		  {"timeUnixNano":"@NOW@","severityNumber":17,"severityText":"ERROR","body":{"stringValue":"it broke"},` + ids + `,` + exception + `},
		  {"timeUnixNano":"@NOW@","severityNumber":17,"body":{"stringValue":"it broke"}}
		]}]}]}`, func(raw []byte) any {
			req, err := DecodeLogs(raw, "application/json")
			if err != nil {
				return nil
			}
			records, _, _ := NormaliseLogs(req, SiteContext{ID: 7, HashSecret: []byte("secret")}, now)
			events, _ := logIssueEvents(records, 10)
			return []any{records, events}
		}},
		{"metrics", string(mustRead(t, "metrics/python_sdk.json")), func(raw []byte) any {
			req, err := DecodeMetricsJSON(raw)
			if err != nil {
				return nil
			}
			points, _ := obsmetrics.Normalise(req.ResourceMetrics, 7, now, nil)
			return points
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc := bytes.ReplaceAll([]byte(c.doc), []byte("@NOW@"), at)
			parse := func(raw []byte) func() any { return func() any { return c.parse(bytes.Clone(raw)) } }
			if c.parse(doc) == nil {
				t.Fatal("the ordinary request is refused")
			}
			ordinary := memtest.Kept(parse(doc))
			t.Logf("an ordinary one keeps %d bytes", ordinary)
			if err := memtest.JSON(doc, long, func(name string, variant []byte) {
				if kept := memtest.Kept(parse(variant)); kept > ordinary+margin {
					t.Errorf("%s: %d KB kept, an ordinary one keeps %d KB", name, kept>>10, ordinary>>10)
				}
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
