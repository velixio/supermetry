package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIssueWebhookFailuresInTheHistory(t *testing.T) {
	deliverer := &fakeDeliverer{}
	service, pool, principal, siteID, _ := newServiceTestWithDeliverer(t, deliverer)
	ctx := context.Background()
	const token = "https://hooks.example.test/T000/B000/very-private"
	hook, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelSlack, Name: "Ops", URL: token})
	if err != nil {
		t.Fatal(err)
	}
	pager, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelPagerDuty, Name: "On call", RoutingKey: testRoutingKey})
	if err != nil {
		t.Fatal(err)
	}
	var otherSite int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'siteabcdefgi','Other','UTC',30) returning id`, principal.OrgID).Scan(&otherSite); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-10 * time.Hour)
	channels, err := service.DeliveryChannels(ctx, []int64{hook.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		at := start.Add(time.Duration(i) * time.Hour)
		if err := service.RecordDelivery(ctx, 44, channels[0], Notification{AlertID: 44, SiteID: siteID, Kind: AlertTrafficDrop, FiredAt: at}, 1, DeliveryFailed, DeliveryFailure{Text: "down"}, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update alert_delivery_log set created_at=fired_at`); err != nil {
		t.Fatal(err)
	}
	list := func(site int32, f HistoryFilter) []DeliveryRecord {
		t.Helper()
		rows, _, err := service.ListHistory(ctx, principal, site, f)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before, _ := json.Marshal(list(siteID, HistoryFilter{}))

	// A channel that refuses everything takes one row, not one for each event.
	last := start
	for i := range 300 {
		last = start.Add(9*time.Hour + time.Duration(i)*time.Second).Truncate(time.Microsecond)
		if err := service.RecordIssueWebhookFailure(ctx, siteID, pager.ID, 1, fmt.Errorf("PagerDuty rejected the event with status 400 for %s", testRoutingKey), last); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.RecordIssueWebhookFailure(ctx, siteID, hook.ID, 6, errors.New("send to "+token+" token=abc failed"), start.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := service.RecordIssueWebhookFailure(ctx, otherSite, pager.ID, 1, errors.New("other project"), last); err != nil {
		t.Fatal(err)
	}

	// Who does not ask sees what was there before.
	if after, _ := json.Marshal(list(siteID, HistoryFilter{})); string(after) != string(before) {
		t.Errorf("the list changed\nfrom %s\n  to %s", before, after)
	}
	if rows := list(otherSite, HistoryFilter{}); len(rows) != 0 {
		t.Errorf("other project: %+v", rows)
	}
	rows := list(siteID, HistoryFilter{IssueWebhooks: true})
	if len(rows) != 5 {
		t.Fatalf("%d rows, want 3 alerts and 2 channels", len(rows))
	}
	top := rows[0]
	if top.Source != SourceIssueWebhook || top.AlertID != 0 || top.ChannelID != pager.ID || top.ChannelName != "On call" || top.ChannelKind != ChannelPagerDuty ||
		top.Status != DeliveryFailed || top.Events != 300 || top.Attempts != 1 || !top.FiredAt.Equal(last) || top.ErrorText != "PagerDuty rejected the event with status 400 for [redacted]" {
		t.Errorf("PagerDuty row = %+v", top)
	}
	alerts, secret := 0, false
	for _, r := range rows {
		if r.Source == SourceAlert && r.AlertID == 44 && r.Events == 0 {
			alerts++
		}
		secret = secret || strings.Contains(r.ErrorText, token) || strings.Contains(r.ErrorText, "abc")
	}
	if alerts != 3 || secret {
		t.Errorf("%d alert rows, secret %t: %+v", alerts, secret, rows)
	}
	if rows := list(otherSite, HistoryFilter{IssueWebhooks: true}); len(rows) != 1 || rows[0].Events != 1 || rows[0].ErrorText != "other project" {
		t.Errorf("other project: %+v", rows)
	}
	for name, c := range map[string]struct {
		filter HistoryFilter
		want   int
	}{
		"one alert": {HistoryFilter{AlertID: 44}, 3}, "channel": {HistoryFilter{ChannelKind: ChannelPagerDuty}, 1}, "failed": {HistoryFilter{Status: DeliveryFailed}, 5},
		"succeeded": {HistoryFilter{Status: DeliverySucceeded}, 0}, "limit": {HistoryFilter{Limit: 2}, 2},
	} {
		c.filter.IssueWebhooks = true
		if rows := list(siteID, c.filter); len(rows) != c.want {
			t.Errorf("%s: %d rows, want %d", name, len(rows), c.want)
		}
	}

	// It cannot be sent again, by this version or one that does not know such rows:
	// that one reads the notification, which it cannot.
	if _, err := service.RetryDelivery(ctx, principal, siteID, top.ID); !errors.Is(err, ErrInvalid) || deliverer.calls != 0 {
		t.Errorf("retry: %v, %d sent", err, deliverer.calls)
	}
	var stored []byte
	if err := pool.QueryRow(ctx, `select notification from alert_delivery_log where id=$1`, top.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stored, &Notification{}); err == nil {
		t.Errorf("an older version could send %s as an alert", stored)
	}

	// The row outlives its channel, and leaves with the retention.
	if err := service.DeleteChannel(ctx, principal, pager.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.RecordIssueWebhookFailure(ctx, siteID, pager.ID, 1, errors.New("late"), last); err != nil {
		t.Error(err)
	}
	if rows := list(siteID, HistoryFilter{IssueWebhooks: true}); len(rows) != 5 || rows[0].Events != 300 {
		t.Errorf("after the channel is deleted: %+v", rows)
	}
	if n, err := service.PurgeHistory(ctx, time.Now().AddDate(0, 0, DefaultHistoryRetentionDays+1)); err != nil || n != 6 {
		t.Errorf("purged %d, %v; want 6", n, err)
	}
}

// The row of a channel is as old as its first failure, but the last one counts.
func TestAFreshIssueWebhookFailureStaysInTheHistory(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	hook, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelSlack, Name: "Ops", URL: "https://hooks.example.test/x"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := service.RecordIssueWebhookFailure(ctx, siteID, hook.ID, 1, errors.New("down"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update alert_delivery_log set created_at=$1`, now.AddDate(0, 0, -DefaultHistoryRetentionDays-1)); err != nil {
		t.Fatal(err)
	}
	if n, err := service.PurgeHistory(ctx, now); err != nil || n != 0 {
		t.Fatalf("purged %d, %v; the last failure is new", n, err)
	}
	if n, err := service.PurgeHistory(ctx, now.AddDate(0, 0, DefaultHistoryRetentionDays+1)); err != nil || n != 1 {
		t.Fatalf("purged %d, %v; want the old row", n, err)
	}
}

// A channel whose settings cannot be decrypted, for example after a change of the
// secret key, loses every message, so it must be in the history.
func TestUnreadableChannelIsInTheHistory(t *testing.T) {
	deliverer := &fakeDeliverer{}
	service, pool, principal, siteID, _ := newServiceTestWithDeliverer(t, deliverer)
	ctx := context.Background()
	hook, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelSlack, Name: "Ops", URL: "https://hooks.example.test/x"})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{hook.ID})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Microsecond)
	if err := service.RecordDelivery(ctx, 44, channels[0], Notification{AlertID: 44, SiteID: siteID, Kind: AlertTrafficDrop, FiredAt: now}, 1, DeliveryFailed, DeliveryFailure{Text: "down"}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update notification_channels set config=jsonb_set(config,'{url}','"!"') where id=$1`, hook.ID); err != nil {
		t.Fatal(err)
	}
	if channels, err := service.DeliveryChannels(ctx, []int64{hook.ID}); err != nil || len(channels) != 1 || !channels[0].Unreadable || channels[0].URL != "" {
		t.Fatalf("channels = %+v, %v", channels, err)
	}
	if err := service.RecordIssueWebhookFailure(ctx, siteID, hook.ID, 6, errors.New("some cause"), now); err != nil {
		t.Fatal(err)
	}
	rows, _, err := service.ListHistory(ctx, principal, siteID, HistoryFilter{IssueWebhooks: true})
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.Source == SourceIssueWebhook {
			if row.ChannelName != "Ops" || row.ChannelKind != ChannelSlack || row.ErrorText != ErrChannelUnreadable.Error() {
				t.Errorf("webhook row = %+v", row)
			}
			continue
		}
		if got, err := service.RetryDelivery(ctx, principal, siteID, row.ID); err != nil || got.Status != DeliveryFailed || got.ErrorText != ErrChannelUnreadable.Error() {
			t.Errorf("retry = %+v, %v", got, err)
		}
		if _, err := pool.Exec(ctx, `delete from notification_channels where id=$1`, hook.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := service.RetryDelivery(ctx, principal, siteID, row.ID); err != nil || got.ErrorText != "delivery channel was deleted" {
			t.Errorf("retry after the channel is deleted = %+v, %v", got, err)
		}
	}
	if deliverer.calls != 0 {
		t.Errorf("%d sent", deliverer.calls)
	}
}
