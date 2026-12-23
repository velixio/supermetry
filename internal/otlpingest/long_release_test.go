package otlpingest

import (
	"strings"
	"testing"
)

// The release of traces and logs must match the names of uploaded releases,
// which have up to 200 characters.
func TestLongReleaseNamesStayWhole(t *testing.T) {
	long := strings.Repeat("a", 200)
	req := goHTTP()
	for _, a := range req.ResourceSpans[0].Resource.Attributes {
		if a.Key == "service.version" {
			a.Value = kvStr("", long).Value
		}
	}
	batch, _, _ := Convert(req, testSite(), testNow)
	if len(batch) == 0 || batch[0].Release != long {
		t.Fatalf("%d spans, release has %d bytes", len(batch), len(batch[0].Release))
	}

	logs, err := DecodeLogs([]byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.version","value":{"stringValue":"`+long+`"}}]},
	  "scopeLogs":[{"logRecords":[{"severityNumber":9,"body":{"stringValue":"m"}}]}]}]}`), "application/json")
	if err != nil {
		t.Fatal(err)
	}
	records, _, _ := NormaliseLogs(logs, SiteContext{ID: 7, HashSecret: []byte("secret")}, testNow)
	if len(records) != 1 || records[0].Release != long {
		t.Fatalf("%d records, %+v", len(records), records)
	}
}
