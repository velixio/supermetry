package alerts

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/platform/mail"
	"supermetry/internal/sites"
)

// inboxes is a mail server with a fixed answer for some addresses.
type inboxes struct {
	answer map[string]error
	got    map[string]int
}

func (*inboxes) Enabled() bool { return true }

func (m *inboxes) Send(_ context.Context, message mail.Message) error {
	if err := m.answer[message.To]; err != nil {
		return err
	}
	m.got[message.To]++
	return nil
}

func unknownUser(address string) error {
	return fmt.Errorf("set SMTP recipient: %w", &textproto.Error{Code: 550, Msg: "<" + address + "> unknown"})
}

// One wrong address must neither keep the others from an alert nor send it to them
// again with each attempt or with the retry in the history.
func TestAlertEmailGoesToEachRecipientOnce(t *testing.T) {
	mailer := &inboxes{answer: map[string]error{"b@example.test": unknownUser("b@example.test"), "d@example.test": unknownUser("d@example.test")}, got: map[string]int{}}
	dispatcher := NewDispatcher(mailer, nil, nil)
	service, pool, principal, siteID, _ := newServiceTestWithDeliverer(t, dispatcher)
	ctx := context.Background()
	recipients := []string{"a@example.test", "b@example.test", "c@example.test", "d@example.test", "e@example.test"}
	channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Team", Recipients: recipients})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{channel.ID}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	run := func() error {
		// A new evaluator each time, as after a restart.
		return NewEvaluator(service, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: siteID, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, dispatcher, func() time.Time { return now }).Run(ctx)
	}
	for range maxDeliveryAttempts {
		if err := run(); err == nil {
			t.Fatal("the run says that all is well")
		}
		now = now.Add(time.Minute)
	}
	row := func() DeliveryRecord {
		t.Helper()
		rows, _, err := service.ListHistory(ctx, principal, siteID, HistoryFilter{IssueWebhooks: true})
		if err != nil || len(rows) != 1 {
			t.Fatalf("history = %+v, %v", rows, err)
		}
		return rows[0]
	}
	got := row()
	if got.Status != DeliveryFailed || got.Attempts != maxDeliveryAttempts || got.RecipientsFailed != 2 || got.RecipientsTotal != 5 ||
		got.ErrorText != `set SMTP recipient: 550 "<[address]> unknown"` {
		t.Errorf("history = %+v", got)
	}
	if plain, _, err := service.ListHistory(ctx, principal, siteID, HistoryFilter{}); err != nil || plain[0].RecipientsTotal != 0 || plain[0].RecipientsFailed != 0 {
		t.Errorf("without the new parameter: %+v, %v", plain, err)
	}

	// The retry reaches only the one whose address works now.
	delete(mailer.answer, "d@example.test")
	retried, err := service.RetryDelivery(ctx, principal, siteID, got.ID)
	if err != nil || retried.Status != DeliveryFailed {
		t.Fatalf("retry = %+v, %v", retried, err)
	}
	if got := row(); got.RecipientsFailed != 1 || got.RecipientsTotal != 5 {
		t.Errorf("after the retry: %+v", got)
	}
	var keys [][]byte
	if err := pool.QueryRow(ctx, `select sent_to from alert_delivery_log`).Scan(&keys); err != nil || len(keys) == 0 || slices.ContainsFunc(keys, func(k []byte) bool { return len(k) != 32 }) {
		t.Errorf("saved %x, %v", keys, err)
	}
	delete(mailer.answer, "b@example.test")
	if retried, err := service.RetryDelivery(ctx, principal, siteID, got.ID); err != nil || retried.Status != DeliverySucceeded {
		t.Fatalf("second retry = %+v, %v", retried, err)
	}
	if got := row(); got.RecipientsFailed != 0 || got.RecipientsTotal != 0 || got.ErrorText != "" {
		t.Errorf("after the second retry: %+v", got)
	}
	for _, r := range recipients {
		if mailer.got[r] != 1 {
			t.Errorf("%s has %d emails", r, mailer.got[r])
		}
	}
	if n := rememberedRecipients(t, pool); n != 0 {
		t.Errorf("%d deliveries still remember who has the email", n)
	}

	// The test goes to all, each time.
	if err := service.TestChannel(ctx, principal, channel.ID); err != nil {
		t.Fatal(err)
	}
	if mailer.got["a@example.test"] != 2 || mailer.got["e@example.test"] != 2 {
		t.Errorf("after the test: %v", mailer.got)
	}
}

// If it cannot be read who has the email, nobody gets it a second time.
func TestAlertEmailWaitsWhenItsMemoryCannotBeRead(t *testing.T) {
	mailer := &inboxes{got: map[string]int{}}
	repo := &unreadableMemory{fakeRepository{alerts: []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1}, Enabled: true}}}}
	now := time.Now()
	err := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2},
		NewDispatcher(mailer, nil, nil), func() time.Time { return now }).Run(context.Background())
	if err == nil || len(mailer.got) != 0 || len(repo.marked) != 0 {
		t.Fatalf("err = %v, sent %v, marked %v", err, mailer.got, repo.marked)
	}
	if state := repo.alerts[0].DeliveryState; state == nil || state.AttemptCounts[1] != 0 {
		t.Fatalf("state = %+v", state)
	}
}

type unreadableMemory struct{ fakeRepository }

func (*unreadableMemory) SentTo(context.Context, int64, int64, time.Time) (*mail.SentTo, error) {
	return nil, errors.New("no database")
}

// A channel whose settings cannot be decrypted must not keep an alert from the others.
func TestUnreadableChannelDoesNotStopTheOthers(t *testing.T) {
	mailer := &inboxes{got: map[string]int{}}
	dispatcher := NewDispatcher(mailer, NewWebhookClient(WebhookOptions{}), nil)
	service, pool, principal, siteID, _ := newServiceTestWithDeliverer(t, dispatcher)
	ctx := context.Background()
	broken, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelSlack, Name: "Broken", URL: "https://hooks.example.test/x"})
	if err != nil {
		t.Fatal(err)
	}
	team, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: "Team", Recipients: []string{"a@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{broken.ID, team.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update notification_channels set config=jsonb_set(config,'{url}','"!"') where id=$1`, broken.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for range maxDeliveryAttempts {
		_ = NewEvaluator(service, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: siteID, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, dispatcher, func() time.Time { return now }).Run(ctx)
		now = now.Add(time.Minute)
	}
	rows, _, err := service.ListHistory(ctx, principal, siteID, HistoryFilter{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("history = %+v, %v", rows, err)
	}
	for _, row := range rows {
		switch row.ChannelID {
		case team.ID:
			if row.Status != DeliverySucceeded {
				t.Errorf("the good channel: %+v", row)
			}
		case broken.ID:
			if row.Status != DeliveryFailed || row.ChannelName != "Broken" || row.Attempts != maxDeliveryAttempts || row.ErrorText != ErrChannelUnreadable.Error() {
				t.Errorf("the broken channel: %+v", row)
			}
		}
	}
	if mailer.got["a@example.test"] != 1 {
		t.Errorf("sent %v", mailer.got)
	}
}

func rememberedRecipients(t *testing.T, pool *pgxpool.Pool) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select count(*) from alert_delivery_log where sent_to is not null`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
