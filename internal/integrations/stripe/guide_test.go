package stripe

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func stripeGuide(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../../docs/guide/stripe.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestGuideWebhookEvents(t *testing.T) {
	guide := stripeGuide(t)
	want := slices.Concat(HandledEvents, OptionalEvents)
	for _, name := range want {
		e := envelope(t, name, true, map[string]any{
			"id": "obj_1", "payment_status": "paid", "subscription": "sub_1", "currency": "eur",
			"amount_total": 100, "amount_paid": 100, "amount_received": 100, "amount_refunded": 100,
		})
		for _, enabled := range []bool{false, true} {
			action, err := MapEvent(e, MapOptions{RecordPaymentIntents: enabled})
			if err != nil || (action.Kind != ActionIgnore) != (enabled || slices.Contains(HandledEvents, name)) {
				t.Errorf("event %s, opted in %t: action %v, error %v", name, enabled, action.Kind, err)
			}
		}
	}
	for _, prefix := range []string{"   - ", "| "} {
		var got []string
		for line := range strings.Lines(guide) {
			if event, ok := strings.CutPrefix(line, prefix+"`"); ok {
				name, _, _ := strings.Cut(event, "`")
				got = append(got, name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("guide %q events %v, want %v", prefix, got, want)
		}
	}
}

func TestGuideSubscriptionProfile(t *testing.T) {
	_, example, _ := strings.Cut(stripeGuide(t), "stripe.checkout.sessions.create({")
	session, subscription, _ := strings.Cut(example, "subscription_data:")
	subscription, _, _ = strings.Cut(subscription, "});")
	profile := regexp.MustCompile(`metadata:\s*\{[^}]*\b` + MetadataProfile + `:\s*user\.id\b`)
	if !profile.MatchString(session) || !profile.MatchString(subscription) {
		t.Error("set the profile on both Checkout Session and subscription metadata")
	}
}
