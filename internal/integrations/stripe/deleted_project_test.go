package stripe

import (
	"context"
	"net/http"
	"testing"
)

// A delivery for a deleted project is refused like one for an unknown address, and
// nothing about it is stored. Stripe repeats refused deliveries for some days.
func TestWebhookOfADeletedProject(t *testing.T) {
	f := newServiceFixture(t)
	ctx := context.Background()
	endpoint := f.connect(t)
	event := stripeEvent("evt_1", "checkout.session.completed", f.now, map[string]any{
		"id": "cs_1", "object": "checkout.session", "mode": "payment", "payment_status": "paid", "amount_total": 1999, "currency": "eur",
	})
	state := func() (s string) {
		if err := f.pool.QueryRow(ctx, `select c::text||(select count(*) from stripe_webhook_events) from stripe_connections c`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := state()
	for _, column := range []string{"deleted_at", "deleted_at=now(),erased_at"} {
		if _, err := f.pool.Exec(ctx, `update sites set `+column+`=now()`); err != nil {
			t.Fatal(err)
		}
		if code := f.deliver(t, endpoint, event); code != http.StatusBadRequest || len(f.sink.events) != 0 || state() != before {
			t.Fatalf("%s: status %d, %d events, connection %s, before %s", column, code, len(f.sink.events), state(), before)
		}
		if code := f.svc.HandleWebhook(ctx, endpoint, "t=1,v1=00", []byte("{}")); code != http.StatusBadRequest || state() != before {
			t.Fatalf("%s: a bad signature gives %d and connection %s", column, code, state())
		}
	}
	if _, err := f.pool.Exec(ctx, `update sites set deleted_at=null,erased_at=null`); err != nil {
		t.Fatal(err)
	}
	if code := f.deliver(t, endpoint, event); code != http.StatusOK || len(f.sink.events) != 1 {
		t.Fatalf("restored: status %d, %d events", code, len(f.sink.events))
	}
}
