package otlpingest

import (
	"net/http"
	"testing"

	"supermetry/internal/appingest"
)

func fullIntake(t *testing.T) *appingest.Intake {
	t.Helper()
	in := appingest.NewIntake(appingest.Config{QueueSize: 1})
	if got := in.Accept(testSite(), "other", testNow, appingest.Event{ID: "fill", Kind: "error", TS: testNow, Occurrences: 1}); got.Reason != "" {
		t.Fatal(got)
	}
	return in
}

// With no room for the errors in a request, nothing of it is queued: an exporter
// sends the whole request again, and its spans or logs must not be stored twice.
func TestAFullEventQueueRefusesTheWholeRequest(t *testing.T) {
	r := newRig(t, 0)
	free := r.h.intake
	r.h.intake = fullIntake(t)
	body := marshalRequest(nodeExpress())
	if w := r.post(path42, body, nil); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || r.sink.count() != 0 {
		t.Fatalf("traces = %d %q, %d spans queued", w.Code, w.Header().Get("Retry-After"), r.sink.count())
	}
	if w := r.post(path42, marshalRequest(goHTTP()), nil); w.Code != http.StatusOK || r.sink.count() != 3 {
		t.Fatalf("spans without an error = %d, %d queued", w.Code, r.sink.count())
	}
	r.h.intake = free
	if w := r.post(path42, body, nil); w.Code != http.StatusOK || r.sink.count() != 5 || len(free.Queue()) != 1 {
		t.Fatalf("retry = %d, %d spans, %d errors", w.Code, r.sink.count(), len(free.Queue()))
	}

	l := newLogRig(t, 0)
	free = l.h.intake
	l.h.intake = fullIntake(t)
	logs := marshalLogs(t, errRecords(2))
	if w := l.post(logs, ctProto, nil); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || len(l.sink.got) != 0 {
		t.Fatalf("logs = %d, %d queued", w.Code, len(l.sink.got))
	}
	l.h.intake = free
	if w := l.post(logs, ctProto, nil); w.Code != http.StatusOK || len(l.sink.got) != 2 || len(free.Queue()) != 2 {
		t.Fatalf("retry = %d, %d logs, %d errors", w.Code, len(l.sink.got), len(free.Queue()))
	}
}
