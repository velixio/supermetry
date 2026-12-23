package alerts

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

type hostRecorder struct{ hosts []string }

func (r *hostRecorder) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.hosts = append(r.hosts, host)
	return nil, errors.New("no network in tests")
}

// Both ways to send, an alert and a single message, use the region of the channel.
func TestPagerDutyRegionChoosesTheEndpoint(t *testing.T) {
	for region, want := range map[string]string{
		"": "events.pagerduty.com", PagerDutyUS: "events.pagerduty.com", PagerDutyEU: "events.eu.pagerduty.com",
	} {
		hosts := &hostRecorder{}
		d := NewDispatcher(nil, NewWebhookClient(WebhookOptions{Resolver: hosts}), nil)
		channel := DeliveryChannel{Kind: ChannelPagerDuty, RoutingKey: testRoutingKey, Region: region}
		err := d.DeliverPagerDuty(context.Background(), channel, PagerDutyMessage{Key: "k", Summary: "s", Severity: "error"})
		if err == nil || IsPermanentDelivery(err) {
			t.Errorf("%q: a network error must be tried again, got %v", region, err)
		}
		if err := d.Deliver(context.Background(), channel, Notification{Kind: AlertTrafficSpike}); err == nil {
			t.Errorf("%q: no error", region)
		}
		if len(hosts.hosts) != 2 || hosts.hosts[0] != want || hosts.hosts[1] != want {
			t.Errorf("%q: sent to %q, want %s", region, hosts.hosts, want)
		}
	}
}

func TestPagerDutyRegionOfAChannel(t *testing.T) {
	service, pool, principal, _, _ := newServiceTest(t)
	ctx := context.Background()
	check := func(step string, id int64, api, sent string) {
		t.Helper()
		channels, err := service.DeliveryChannels(ctx, []int64{id})
		if err != nil || len(channels) != 1 || channels[0].Region != sent || channels[0].RoutingKey != testRoutingKey {
			t.Fatalf("%s: %+v %v, want region %q", step, channels, err, sent)
		}
		listed, err := service.ListChannels(ctx, principal)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range listed {
			if c.ID == id && c.Config.Region != api || c.Kind != ChannelPagerDuty && c.Config.Region != "" {
				t.Fatalf("%s: listed %+v, want region %q", step, c, api)
			}
		}
	}
	old, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelPagerDuty, Name: "Old", RoutingKey: testRoutingKey})
	if err != nil {
		t.Fatal(err)
	}
	var stored bool
	if err := pool.QueryRow(ctx, `select config ? 'region' from notification_channels where id=$1`, old.ID).Scan(&stored); err != nil || stored {
		t.Fatalf("a channel without a choice stores a region: %t %v", stored, err)
	}
	check("without a region, as before", old.ID, PagerDutyUS, "")
	edit := func(region string) error {
		_, err := service.UpdateChannel(ctx, principal, old.ID, ChannelInput{Kind: ChannelPagerDuty, Name: "Old", Region: region})
		return err
	}
	if err := edit(PagerDutyEU); err != nil {
		t.Fatal(err)
	}
	check("changed to EU, the key stays", old.ID, PagerDutyEU, PagerDutyEU)
	if err := edit(""); err != nil {
		t.Fatal(err)
	}
	check("edited by a client that knows no region", old.ID, PagerDutyEU, PagerDutyEU)
	if err := edit(PagerDutyUS); err != nil {
		t.Fatal(err)
	}
	check("back to US", old.ID, PagerDutyUS, PagerDutyUS)
	for _, region := range []string{"EU", "ap", "events.example.test", "https://events.example.test"} {
		if err := edit(region); !errors.Is(err, ErrInvalid) {
			t.Errorf("region %q: %v", region, err)
		}
	}
	if _, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Mail", Recipients: []string{"a@example.test"}, Region: PagerDutyEU}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an email channel with a region: %v", err)
	}
}
