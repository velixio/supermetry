package appissues_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appissues"
	"supermetry/internal/config"
	"supermetry/internal/platform/mail"
)

type fakeSender struct {
	fail  int // fail this many sends first
	sends []appissues.WebhookMessage
	chans []int64
}

func (s *fakeSender) Send(_ context.Context, channelID int64, m appissues.WebhookMessage) error {
	if s.fail > 0 {
		s.fail--
		return errors.New("down")
	}
	s.sends = append(s.sends, m)
	s.chans = append(s.chans, channelID)
	return nil
}

func (f fixture) channel(t *testing.T, org int) int64 {
	t.Helper()
	var id int64
	if err := f.pool.QueryRow(context.Background(), `insert into notification_channels(org_id,kind,name,enabled,config) values ($1,'webhook','hook',true,'{}') returning id`, org).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestWebhookSettingsValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	own, foreign := f.channel(t, 1), f.channel(t, 2)
	for name, in := range map[string]appissues.WebhookSettings{
		"foreign channel": {ChannelIDs: []int64{foreign}, Kinds: []string{"created"}},
		"unknown kind":    {ChannelIDs: []int64{own}, Kinds: []string{"deleted"}},
		"no such channel": {ChannelIDs: []int64{9999}, Kinds: []string{"created"}},
	} {
		if err := f.svc.SetWebhookSettings(ctx, 1, 7, in); !errors.Is(err, appissues.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := f.svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{own}, Kinds: []string{"resolved", "created", "resolved"}}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.WebhookSettings(ctx, 7)
	if err != nil || len(got.ChannelIDs) != 1 || strings.Join(got.Kinds, ",") != "created,resolved" {
		t.Fatalf("settings = %+v %v", got, err)
	}
	empty, err := f.svc.WebhookSettings(ctx, 8)
	if err != nil || empty.ChannelIDs == nil || empty.Kinds == nil || len(empty.Kinds) != 0 {
		t.Fatalf("unset settings = %+v %v", empty, err)
	}
}

func TestWebhookFiresOncePerSubscribedKindWithCleanPayload(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ch := f.channel(t, 1)
	if err := f.svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{ch}, Kinds: []string{"resolved", "assigned", "regressed", "created", "github_linked"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update app_issues set culprit='main.go', level='error' where id=$1`, f.issue); err != nil {
		t.Fatal(err)
	}
	// Subscribed: resolved, assigned, github_linked. Not subscribed: priority.
	for _, c := range []appissues.Change{
		{Status: s("resolved")}, {Assignee: i64(f.alice)}, {Priority: s("high")},
		{GitHubURL: s("https://github.com/acme/app/issues/12")},
	} {
		if _, err := f.svc.Update(ctx, 7, []int64{f.issue}, f.actor, c); err != nil {
			t.Fatal(err)
		}
	}
	// System events: first sight and regression, from the ingest writer.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := appissues.RecordSystem(ctx, tx, 7, f.other, appissues.KindFirstSeen, map[string]any{"release": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := appissues.RecordSystem(ctx, tx, 7, f.other, appissues.KindRegressed, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// RecordSystem stamps wall-clock time while the service clock is fixed at
	// testNow, so rows written after that date would never be due.
	if _, err := f.pool.Exec(ctx, `update app_issue_webhook_outbox set next_at = least(next_at, $1)`, testNow); err != nil {
		t.Fatal(err)
	}
	snd := &fakeSender{}
	// RecordSystem stamps rows with the wall clock, while f.svc runs on the fixed
	// testNow. Deliver with a clock past both so the test does not depend on the
	// date it runs.
	deliverAt := testNow
	if wall := time.Now(); wall.After(deliverAt) {
		deliverAt = wall
	}
	deliverer := appissues.New(f.pool, func() time.Time { return deliverAt.Add(time.Minute) })
	if err := deliverer.DeliverWebhooks(ctx, snd, "https://app.example.test"); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, m := range snd.sends {
		types = append(types, m.Type)
	}
	if got := strings.Join(types, ","); got != "resolved,assigned,github_linked,created,regressed" {
		t.Fatalf("types = %s", got)
	}
	m := snd.sends[0]
	raw, _ := json.Marshal(m.Payload)
	for _, bad := range []string{"user_hash", "@", "install", "email"} {
		if strings.Contains(strings.ToLower(string(raw)), bad) {
			t.Errorf("payload contains %q: %s", bad, raw)
		}
	}
	var p struct {
		Type  string `json:"type"`
		Issue struct {
			ID      int64  `json:"id"`
			Title   string `json:"title"`
			Culprit string `json:"culprit"`
			Level   string `json:"level"`
			Status  string `json:"status"`
			URL     string `json:"url"`
			Events  int64  `json:"events"`
		} `json:"issue"`
		Actor struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"actor"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.Type != "resolved" || p.Issue.ID != f.issue || p.Issue.Title != "Title" || p.Issue.Culprit != "main.go" || p.Issue.Level != "error" || p.Issue.Events != 5 ||
		!strings.HasPrefix(p.Issue.URL, "https://app.example.test/app/org/") || !strings.HasSuffix(p.Issue.URL, "/issues/"+itoa(f.issue)) {
		t.Fatalf("payload = %s", raw)
	}
	if p.Actor.Kind != "user" || p.Actor.Name != "" { // the test users are named by their emails: the name is withheld
		t.Fatalf("actor = %+v", p.Actor)
	}
	if last := snd.sends[len(snd.sends)-1]; last.Payload.Actor.Kind != "system" {
		t.Fatalf("system actor = %+v", last.Payload.Actor)
	}
	// A second run sends nothing.
	snd2 := &fakeSender{}
	if err := f.svc.DeliverWebhooks(ctx, snd2, ""); err != nil || len(snd2.sends) != 0 {
		t.Fatalf("redelivered %d: %v", len(snd2.sends), err)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestWebhookRetriesWithBackoffThenGivesUp(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	now := testNow
	svc := appissues.New(f.pool, func() time.Time { return now })
	ch := f.channel(t, 1)
	if err := svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{ch}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, 7, []int64{f.issue}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	snd := &fakeSender{fail: 1}
	if err := svc.DeliverWebhooks(ctx, snd, ""); err != nil || len(snd.sends) != 0 {
		t.Fatalf("first run: %v %d", err, len(snd.sends))
	}
	// Not due yet: nothing is sent.
	if err := svc.DeliverWebhooks(ctx, snd, ""); err != nil || len(snd.sends) != 0 {
		t.Fatalf("early retry: %v %d", err, len(snd.sends))
	}
	now = now.Add(time.Minute)
	if err := svc.DeliverWebhooks(ctx, snd, ""); err != nil || len(snd.sends) != 1 {
		t.Fatalf("retry: %v %d", err, len(snd.sends))
	}
	// A permanently failing receiver is dropped after the attempt limit.
	if _, err := svc.Update(ctx, 7, []int64{f.other}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	bad := &fakeSender{fail: 1000}
	for i := 0; i < 12; i++ {
		now = now.Add(24 * time.Hour)
		if err := svc.DeliverWebhooks(ctx, bad, ""); err != nil {
			t.Fatal(err)
		}
	}
	var open int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_issue_webhook_outbox where done_at is null`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("undelivered rows = %d %v", open, err)
	}
}

type channelSender func(ctx context.Context, channelID int64, m appissues.WebhookMessage) error

func (f channelSender) Send(ctx context.Context, channelID int64, m appissues.WebhookMessage) error {
	return f(ctx, channelID, m)
}

// Every channel gets a message once, whatever happens to the others.
func TestWebhookChannelsAreIndependent(t *testing.T) {
	f := newFixture(t)
	now := testNow
	service := func() *appissues.Service { return appissues.New(f.pool, func() time.Time { return now }) } // as after a restart
	good, flaky, refusing, down := f.channel(t, 1), f.channel(t, 1), f.channel(t, 1), f.channel(t, 1)
	if err := service().SetWebhookSettings(context.Background(), 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{down, good, refusing, flaky}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service().Update(context.Background(), 7, []int64{f.issue}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	tries := map[int64]int{}
	send := channelSender(func(_ context.Context, ch int64, _ appissues.WebhookMessage) error {
		tries[ch]++
		switch {
		case ch == down, ch == flaky && tries[ch] < 3:
			return errors.New("down")
		case ch == refusing:
			return fmt.Errorf("%w: status 400", appissues.ErrRefused)
		}
		return nil
	})
	for range 10 {
		if err := service().DeliverWebhooks(context.Background(), send, ""); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	if tries[good] != 1 || tries[refusing] != 1 || tries[flaky] != 3 || tries[down] != 6 {
		t.Fatalf("tries: good %d, refusing %d, flaky %d, down %d; want 1, 1, 3, 6", tries[good], tries[refusing], tries[flaky], tries[down])
	}
	var open int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from app_issue_webhook_outbox where done_at is null`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d open rows, %v", open, err)
	}
}

// What was sent is stored at once, also while the server stops. The next start
// sends only the rest, and the interrupted try does not count.
func TestWebhookStopBetweenChannels(t *testing.T) {
	f := newFixture(t)
	now := testNow
	svc := appissues.New(f.pool, func() time.Time { return now })
	first, second := f.channel(t, 1), f.channel(t, 1)
	if err := svc.SetWebhookSettings(context.Background(), 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{first, second}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(context.Background(), 7, []int64{f.issue}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	var got []int64
	if err := svc.DeliverWebhooks(ctx, channelSender(func(ctx context.Context, ch int64, _ appissues.WebhookMessage) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		got = append(got, ch)
		stop()
		return nil
	}), ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	var attempts int
	if err := f.pool.QueryRow(context.Background(), `select attempts from app_issue_webhook_outbox where done_at is null`).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("attempts = %d, %v", attempts, err)
	}
	now = now.Add(6 * time.Minute)
	after := &fakeSender{}
	if err := svc.DeliverWebhooks(context.Background(), after, ""); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != first || len(after.chans) != 1 || after.chans[0] != second {
		t.Fatalf("before the stop %v, after it %v; want %d, %d", got, after.chans, first, second)
	}
}

// A second server that delivers at the same time does not send a message again,
// also when the receivers of the messages before it are slow.
func TestWebhookSlowReceiversKeepTheirLease(t *testing.T) {
	f := newFixture(t)
	now := testNow
	svc := appissues.New(f.pool, func() time.Time { return now })
	ch := f.channel(t, 1)
	other := f.channel(t, 1)
	if err := svc.SetWebhookSettings(context.Background(), 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{ch, other}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(context.Background(), 7, []int64{f.issue, f.other}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	sent := map[string]int{}
	busy := false
	var send channelSender
	send = func(ctx context.Context, ch int64, m appissues.WebhookMessage) error {
		sent[fmt.Sprint(m.Payload.Issue.ID, "/", ch)]++
		if busy {
			return nil
		}
		busy = true // the second server runs while this message is on its way
		defer func() { busy = false }()
		now = now.Add(90 * time.Second)
		return svc.DeliverWebhooks(ctx, send, "")
	}
	if err := svc.DeliverWebhooks(context.Background(), send, ""); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 4 {
		t.Fatalf("sent = %v, want two issues to two channels", sent)
	}
	for k, n := range sent {
		if n != 1 {
			t.Errorf("%s was sent %d times", k, n)
		}
	}
}

func TestWebhookTitleIsCutBetweenCharacters(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ch := f.channel(t, 1)
	if err := f.svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{ch}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update app_issues set title = 'a' || repeat('é', 150) where id = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(ctx, 7, []int64{f.issue}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	snd := &fakeSender{}
	if err := f.svc.DeliverWebhooks(ctx, snd, ""); err != nil || len(snd.sends) != 1 {
		t.Fatalf("%d sent, %v", len(snd.sends), err)
	}
	if want := "Issue resolved: a" + strings.Repeat("é", 99); snd.sends[0].Subject != want {
		t.Fatalf("subject = %q", snd.sends[0].Subject)
	}
}

type failureSender struct {
	channelSender
	lost []string
}

func (f *failureSender) WebhookFailed(_ context.Context, siteID int32, channelID int64, attempts int, cause error, _ time.Time) error {
	f.lost = append(f.lost, fmt.Sprintf("site %d channel %d after %d: %v", siteID, channelID, attempts, cause))
	return errors.New("the history is not there") // the delivery goes on
}

// A lost message is reported once, when it is lost.
func TestWebhookFailuresAreReported(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	now := testNow
	svc := appissues.New(f.pool, func() time.Time { return now })
	good, refusing, down := f.channel(t, 1), f.channel(t, 1), f.channel(t, 1)
	if err := svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{good, refusing, down}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, 7, []int64{f.issue}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	snd := &failureSender{channelSender: func(_ context.Context, ch int64, _ appissues.WebhookMessage) error {
		switch ch {
		case refusing:
			return fmt.Errorf("%w: status 400", appissues.ErrRefused)
		case down:
			return errors.New("status 503")
		}
		return nil
	}}
	refused := fmt.Sprintf("site 7 channel %d after 1: message refused: status 400", refusing)
	for i := range 8 {
		if err := svc.DeliverWebhooks(ctx, snd, ""); err != nil {
			t.Fatal(err)
		}
		if i < 5 && (len(snd.lost) != 1 || snd.lost[0] != refused) {
			t.Fatalf("run %d: %q", i, snd.lost)
		}
		now = now.Add(time.Hour)
	}
	if want := fmt.Sprintf("site 7 channel %d after 6: status 503", down); len(snd.lost) != 2 || snd.lost[1] != want {
		t.Fatalf("lost = %q", snd.lost)
	}
}

// After a time-out of the mail server the emails wait, and the other channels go on.
func TestWebhooksGoOnWithoutAStuckMailServer(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts and says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	mailer := mail.NewManager(config.SMTP{Host: "127.0.0.1", Port: silent.Addr().(*net.TCPAddr).Port, From: "supermetry@example.com"}, nil, nil)
	now := testNow
	svc := appissues.New(f.pool, func() time.Time { return now })
	hook, inbox, second := f.channel(t, 1), f.channel(t, 1), f.channel(t, 1)
	if err := svc.SetWebhookSettings(ctx, 1, 7, appissues.WebhookSettings{ChannelIDs: []int64{inbox, second, hook}, Kinds: []string{"resolved"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Update(ctx, 7, []int64{f.issue, f.other}, f.actor, appissues.Change{Status: s("resolved")}); err != nil {
		t.Fatal(err)
	}
	stuck := true
	tried, sent := map[int64]int{}, map[string]int{}
	send := channelSender(func(ctx context.Context, ch int64, m appissues.WebhookMessage) error {
		if ch != hook {
			if m.Emails.Waits() {
				return appissues.ErrPostponed
			}
			tried[ch]++
			if stuck {
				m.Emails.Each = 100 * time.Millisecond
				return m.Emails.Do(ctx, func(ctx context.Context) error {
					return mailer.Send(ctx, mail.Message{To: "a@example.test", Text: "x"})
				})
			}
		}
		sent[fmt.Sprint(m.Payload.Issue.ID, "/", ch)]++
		return nil
	})
	run := func() {
		t.Helper()
		if err := svc.DeliverWebhooks(ctx, send, ""); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	run()
	if tried[inbox] != 1 || tried[second] != 0 || len(sent) != 2 {
		t.Fatalf("first run: tried %v, sent %v; want one email tried and both webhooks sent", tried, sent)
	}
	var attempts []int
	if err := f.pool.QueryRow(ctx, `select array_agg(attempts order by attempts) from app_issue_webhook_outbox where done_at is null`).Scan(&attempts); err != nil || !slices.Equal(attempts, []int{0, 1}) {
		t.Fatalf("attempts = %v, %v", attempts, err)
	}
	// A channel that was never tried is not dropped with the one that failed.
	for range 11 {
		run()
	}
	if n := tried[inbox] + tried[second]; n != 12 || tried[inbox] < 6 {
		t.Fatalf("tried %v; want one in each run", tried)
	}
	stuck = false
	run()
	for _, issue := range []int64{f.issue, f.other} {
		if key := fmt.Sprint(issue, "/", second); sent[key] != 1 {
			t.Errorf("%s was not sent: %v", key, sent)
		}
	}
	for key, n := range sent {
		if n != 1 {
			t.Errorf("%s was sent %d times", key, n)
		}
	}
	var open int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_issue_webhook_outbox where done_at is null`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d open, %v", open, err)
	}
}

// Emails that wait must not take the places of the other messages, and end some day.
func TestWaitingEmailsOfWebhooks(t *testing.T) {
	t.Run("silent server", func(t *testing.T) { testWaitingEmailsOfWebhooks(t, false) })
	t.Run("slow server", func(t *testing.T) { testWaitingEmailsOfWebhooks(t, true) })
}

func testWaitingEmailsOfWebhooks(t *testing.T, heard bool) {
	f := newFixture(t)
	ctx := context.Background()
	hook, inbox := f.channel(t, 1), f.channel(t, 1)
	if _, err := f.pool.Exec(ctx, `update notification_channels set kind='email' where id=$1`, inbox); err != nil {
		t.Fatal(err)
	}
	now := testNow
	svc := appissues.New(f.pool, func() time.Time { return now })
	if _, err := f.pool.Exec(ctx, `insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at) select 7,$1,'created',array[$2::bigint],$3,$3 from generate_series(1,300)`, f.issue, inbox, now); err != nil {
		t.Fatal(err)
	}
	hooks := 0
	snd := &failureSender{channelSender: func(_ context.Context, ch int64, m appissues.WebhookMessage) error {
		if ch == inbox {
			m.Emails.Start = 0 // the first one used up the time
			return appissues.ErrPostponed
		}
		hooks++
		return nil
	}}
	now = now.Add(time.Minute)
	if _, err := f.pool.Exec(ctx, `insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at) values(7,$1,'created',array[$2::bigint],$3,$3)`, f.issue, hook, now); err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		if err := svc.DeliverWebhooks(ctx, snd, ""); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if hooks != 1 {
		t.Fatalf("%d webhooks in the first run, want 1", hooks)
	}
	now = testNow.Add(24*time.Hour - time.Second)
	run()
	if len(snd.lost) != 0 {
		t.Fatalf("%d lost before the end of the day", len(snd.lost))
	}
	now = now.Add(time.Hour)
	if heard { // somebody got an email in the last day: nobody loses the turn
		if _, err := f.pool.Exec(ctx, `insert into app_issue_webhook_outbox(site_id,issue_id,kind,channel_ids,created_at,next_at,done_at,email_heard_at) values(7,$1,'created','{}',$2,$2,$2,$2)`, f.issue, now.Add(-23*time.Hour)); err != nil {
			t.Fatal(err)
		}
		run()
		if len(snd.lost) != 0 {
			t.Fatalf("%d lost while the queue moves", len(snd.lost))
		}
		return
	}
	run()
	if want := fmt.Sprintf("site 7 channel %d after 0: given up after 24 hours, because the mail server does not answer", inbox); len(snd.lost) != 300 || snd.lost[0] != want {
		t.Fatalf("%d lost, %q", len(snd.lost), snd.lost[:min(1, len(snd.lost))])
	}
	var open int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_issue_webhook_outbox where done_at is null`).Scan(&open); err != nil || open != 0 {
		t.Errorf("%d open, %v", open, err)
	}
}
