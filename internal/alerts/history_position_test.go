package alerts

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHistoryPages(t *testing.T) {
	service, pool, principal, siteID, _ := newServiceTest(t)
	ctx := context.Background()
	hook, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelSlack, Name: "Ops", URL: "https://hooks.example.test/x"})
	if err != nil {
		t.Fatal(err)
	}
	pager, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelPagerDuty, Name: "On call", RoutingKey: testRoutingKey})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := service.DeliveryChannels(ctx, []int64{hook.ID})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().Add(-10 * time.Hour).Truncate(time.Microsecond)
	record := func(i int, alertID int64, created time.Time) {
		t.Helper()
		fired := start.Add(time.Duration(i) * time.Minute)
		status := DeliverySucceeded
		if i%3 == 0 {
			status = DeliveryFailed
		}
		if err := service.RecordDelivery(ctx, alertID, channels[0], Notification{AlertID: alertID, SiteID: siteID, Kind: AlertTrafficDrop, FiredAt: fired}, 1, status, DeliveryFailure{}, fired); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `update alert_delivery_log set created_at=$3 where alert_id=$1 and fired_at=$2`, alertID, fired, created); err != nil {
			t.Fatal(err)
		}
	}
	// Four rows each have the same time, so a page also ends between equal times.
	for i := range 30 {
		record(i, int64(44+i%2), start.Add(time.Duration(i/4)*time.Hour))
	}
	// One webhook row has the time of four alerts, one is between them.
	for id, at := range map[int64]time.Time{hook.ID: start.Add(3 * time.Hour), pager.ID: start.Add(5*time.Hour + time.Minute)} {
		if err := service.RecordIssueWebhookFailure(ctx, siteID, id, 1, errors.New("down"), at); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(rows []DeliveryRecord) (out []int64) {
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	for name, c := range map[string]struct {
		filter HistoryFilter
		want   int
	}{
		"alerts": {HistoryFilter{}, 30}, "all": {HistoryFilter{IssueWebhooks: true}, 32}, "one alert": {HistoryFilter{IssueWebhooks: true, AlertID: 44}, 15},
		"failed": {HistoryFilter{IssueWebhooks: true, Status: DeliveryFailed}, 12}, "channel": {HistoryFilter{IssueWebhooks: true, ChannelKind: ChannelPagerDuty}, 1},
	} {
		c.filter.Limit = 100
		whole, next, err := service.ListHistory(ctx, principal, siteID, c.filter)
		if err != nil || len(whole) != c.want || next != nil {
			t.Fatalf("%s: %d rows, next %v, %v; want %d rows on one page", name, len(whole), next, err, c.want)
		}
		for _, limit := range []int{1, 3, 5, c.want} {
			var paged []DeliveryRecord
			f := c.filter
			f.Limit = limit
			for pages := 1; ; pages++ {
				rows, next, err := service.ListHistory(ctx, principal, siteID, f)
				if err != nil || len(rows) == 0 || len(rows) > limit || pages > c.want {
					t.Fatalf("%s by %d: page %d has %d rows, %v", name, limit, pages, len(rows), err)
				}
				paged = append(paged, rows...)
				if next == nil {
					break
				}
				after, err := ParseHistoryPosition(next.String())
				if err != nil {
					t.Fatal(err)
				}
				f.After = &after
			}
			if !slices.Equal(ids(paged), ids(whole)) {
				t.Errorf("%s by %d: %v, want %v", name, limit, ids(paged), ids(whole))
			}
		}
	}

	// A delivery that arrives while someone reads does not move the next page.
	f := HistoryFilter{Limit: 5}
	_, next, err := service.ListHistory(ctx, principal, siteID, f)
	if err != nil {
		t.Fatal(err)
	}
	f.After = next
	want, _, err := service.ListHistory(ctx, principal, siteID, f)
	if err != nil {
		t.Fatal(err)
	}
	record(31, 44, time.Now())
	if got, _, err := service.ListHistory(ctx, principal, siteID, f); err != nil || !slices.Equal(ids(got), ids(want)) {
		t.Errorf("second page = %v, %v; want %v", ids(got), err, ids(want))
	}
}

func TestParseHistoryPosition(t *testing.T) {
	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	want := HistoryPosition{time.UnixMicro(1766570400123456).UTC(), 7}
	if got, err := ParseHistoryPosition(want.String()); err != nil || got != want {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
	for _, s := range []string{"", "%", encode(""), encode("1"), encode("1."), encode(".1"), encode("1.2.3"), encode("-1.2"), encode("1.-2"),
		encode("9223372036854775807.1"), encode("1.9223372036854775808"), encode("a.b"), encode("1.\x00"), strings.Repeat("a", 100)} {
		if got, err := ParseHistoryPosition(s); err == nil {
			t.Errorf("%q gives %v", s, got)
		}
	}
}
