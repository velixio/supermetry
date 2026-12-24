package alerts

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Messages that do not come from an alert, such as star alerts, reach a PagerDuty
// channel too.
func TestDeliverMessageToPagerDuty(t *testing.T) {
	var got []pagerDutyEvent
	status := http.StatusAccepted
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e pagerDutyEvent
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		got = append(got, e)
		w.WriteHeader(status)
	}))
	defer sink.Close()
	d := NewDispatcher(nil, NewWebhookClient(WebhookOptions{AllowPrivate: true}), nil)
	d.SetPagerDuty(sink.URL, "https://stats.example.test")
	channel := DeliveryChannel{Kind: ChannelPagerDuty, RoutingKey: testRoutingKey}
	send := func(subject, text string) {
		t.Helper()
		if err := d.DeliverMessage(context.Background(), channel, "github_star_milestone", subject, text); err != nil {
			t.Fatal(err)
		}
	}
	send("acme/shop reached 100 stars", "acme/shop reached 100 stars\n\nhttps://github.com/acme/shop")
	send("acme/shop has a spike", "acme/shop has a spike")
	if len(got) != 2 {
		t.Fatalf("%d events, want 2", len(got))
	}
	e := got[0]
	if e.RoutingKey != testRoutingKey || e.EventAction != "trigger" || e.Payload == nil || e.Payload.Severity != "info" ||
		e.Payload.Summary != "acme/shop reached 100 stars" || e.Payload.Source != "Supermetry" || e.Payload.Timestamp == "" {
		t.Errorf("event %+v, payload %+v", e, e.Payload)
	}
	if e.Payload != nil && e.Payload.Details["message"] != "acme/shop reached 100 stars\n\nhttps://github.com/acme/shop" {
		t.Errorf("details %q", e.Payload.Details)
	}
	if e.DedupKey == "" || e.DedupKey == got[1].DedupKey {
		t.Errorf("two messages have the keys %q and %q", e.DedupKey, got[1].DedupKey)
	}
	got = nil
	if err := d.DeliverPagerDuty(context.Background(), channel, PagerDutyMessage{Key: "k", Summary: "a\u202eb", Severity: "error", Text: "c\u2066d"}); err != nil {
		t.Fatal(err)
	}
	if p := got[0].Payload; p.Summary != "ab" || p.Details["message"] != "cd" {
		t.Errorf("direction marks are sent: %+v", p)
	}
	status = http.StatusBadRequest
	if err := d.DeliverMessage(context.Background(), channel, "x", "s", "t"); err == nil {
		t.Error("a refused event counts as sent")
	}
}
