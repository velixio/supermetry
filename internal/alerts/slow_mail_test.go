package alerts

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/platform/mail"
	"supermetry/internal/sites"
)

// slowMailServer takes emails, but waits before it confirms one. With silent it
// never says anything.
type slowMailServer struct {
	delay     time.Duration
	silent    bool
	connected atomic.Int32
	taken     atomic.Int32
}

func (s *slowMailServer) start(t *testing.T) mail.Sender {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s.connected.Add(1)
			go s.serve(conn)
		}
	}()
	return mail.NewManager(config.SMTP{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, From: "supermetry@example.com"}, nil, nil)
}

func (s *slowMailServer) serve(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if s.silent {
		_, _ = reader.ReadString('\n') // until the client leaves
		return
	}
	say := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	say("220 test")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		switch strings.TrimSpace(line) {
		case "DATA":
			say("354 go")
			for line != ".\r\n" {
				if line, err = reader.ReadString('\n'); err != nil {
					return
				}
			}
			s.taken.Add(1)
			time.Sleep(s.delay)
			say("250 queued")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

type deliveryRow struct {
	status   DeliveryStatus
	attempts int
	text     string
}

func deliveryRows(t *testing.T, f *ruleFixture, alertID int64) map[ChannelKind]deliveryRow {
	t.Helper()
	rows, err := f.service.ListHistory(context.Background(), f.principal, f.siteID, HistoryFilter{AlertID: alertID})
	if err != nil {
		t.Fatal(err)
	}
	out := map[ChannelKind]deliveryRow{}
	for _, r := range rows {
		out[r.ChannelKind] = deliveryRow{r.Status, r.Attempts, r.ErrorText}
	}
	return out
}

// slowMailFixture has two rules, each with an email channel and a webhook after it.
func slowMailFixture(t *testing.T, server *slowMailServer, limits deliveryLimits) (f *ruleFixture, first, second Alert, hooks *atomic.Int32, run func() error) {
	t.Helper()
	f = newRuleFixture(t)
	hooks = &atomic.Int32{}
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hooks.Add(1) }))
	t.Cleanup(sink.Close)
	hook, err := f.service.CreateChannel(context.Background(), f.principal, ChannelInput{Kind: ChannelWebhook, Name: "Hook", URL: "https://hooks.example.test/x"})
	if err != nil {
		t.Fatal(err)
	}
	rule := func(name string) Alert {
		return f.newRule(t, name, Rule{Trigger: Trigger{Type: TriggerIssue, Issue: &IssueTrigger{On: []string{"new"}}}, Actions: chanAction(f.channelID, hook.ID)})
	}
	first, second = rule("First"), rule("Second")
	f.source.newIssues = []AppIssue{{ID: 7, Title: "Crash", Kind: "crash", Events: 3, FirstSeen: f.now.Add(-time.Minute)}}
	toSink := func(d *Dispatcher) Deliverer { return hookTo{d, sink.URL} }
	dispatcher := toSink(NewDispatcher(server.start(t), NewWebhookClient(WebhookOptions{AllowPrivate: true}), nil))
	run = func() error { // a new process each time
		e := NewRuleEvaluator(f.service, f.service, f.source, NewAppStore(f.pool), dispatcher,
			staticRegistry{site: sites.Site{ID: f.siteID, Kind: sites.KindApp, TZ: time.UTC, Slug: "voicestudio"}}, func() time.Time { return f.now })
		e.base.limits = limits
		defer func() { f.now = f.now.Add(time.Minute) }()
		return e.Run(context.Background())
	}
	return f, first, second, hooks, run
}

// hookTo sends webhooks to a local receiver.
type hookTo struct {
	*Dispatcher
	url string
}

func (h hookTo) Deliver(ctx context.Context, channel DeliveryChannel, n Notification) error {
	if channel.Kind == ChannelWebhook {
		channel.URL = h.url
	}
	return h.Dispatcher.Deliver(ctx, channel, n)
}

func TestSilentMailServerDoesNotHoldUpRules(t *testing.T) {
	server := &slowMailServer{silent: true}
	limits := defaultDeliveryLimits
	limits.email = 300 * time.Millisecond
	f, first, second, hooks, run := slowMailFixture(t, server, limits)

	if err := run(); err == nil {
		t.Fatal("the run says that all is well")
	}
	if got := deliveryRows(t, f, first.ID); got[ChannelEmail].status != DeliveryPending || got[ChannelEmail].attempts != 1 || got[ChannelEmail].text == "" || got[ChannelWebhook].status != DeliverySucceeded {
		t.Fatalf("first rule: %+v", got)
	}
	// The second rule does not wait for the same server, and that is no attempt.
	if got := deliveryRows(t, f, second.ID); got[ChannelEmail].status != DeliveryPending || got[ChannelEmail].attempts != 0 || got[ChannelWebhook].status != DeliverySucceeded {
		t.Fatalf("second rule: %+v", got)
	}
	if server.connected.Load() != 1 || hooks.Load() != 2 {
		t.Fatalf("%d connections, %d webhooks; want 1 and 2", server.connected.Load(), hooks.Load())
	}
	for range 2*maxDeliveryAttempts - 1 {
		_ = run()
	}
	for _, alert := range []Alert{first, second} {
		if got := deliveryRows(t, f, alert.ID)[ChannelEmail]; got.status != DeliveryFailed || got.attempts != maxDeliveryAttempts {
			t.Errorf("rule %s at the end: %+v", alert.Name, got)
		}
	}
	if server.connected.Load() != 2*maxDeliveryAttempts || hooks.Load() != 2 {
		t.Errorf("%d connections, %d webhooks at the end", server.connected.Load(), hooks.Load())
	}
	// New alerts go out again.
	f.source.newIssues = []AppIssue{{ID: 8, Title: "Other", Kind: "crash", Events: 1, FirstSeen: f.now}}
	_ = run()
	if hooks.Load() != 4 {
		t.Errorf("%d webhooks after a new issue, want 4", hooks.Load())
	}
}

func TestSlowMailServerGetsOneEmailPerRule(t *testing.T) {
	server := &slowMailServer{delay: 400 * time.Millisecond}
	limits := defaultDeliveryLimits
	limits.email, limits.emailRun = 20*time.Second, 200*time.Millisecond
	f, first, second, hooks, run := slowMailFixture(t, server, limits)

	// The first email uses up the time of the run, the second waits for the next one.
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if a, b := deliveryRows(t, f, first.ID)[ChannelEmail], deliveryRows(t, f, second.ID)[ChannelEmail]; a.status != DeliverySucceeded || a.attempts != 1 || b.status != DeliveryPending || b.attempts != 0 {
		t.Fatalf("after one run: %+v, %+v", a, b)
	}
	for range 3 {
		if err := run(); err != nil {
			t.Fatal(err)
		}
	}
	if got := deliveryRows(t, f, second.ID)[ChannelEmail]; got.status != DeliverySucceeded || got.attempts != 1 {
		t.Errorf("second rule: %+v", got)
	}
	if server.taken.Load() != 2 || hooks.Load() != 2 {
		t.Errorf("%d emails, %d webhooks; want 2 and 2", server.taken.Load(), hooks.Load())
	}
}

// A delivery that the stop of the server interrupts is no attempt.
func TestStopDuringAnAlertEmailIsNoAttempt(t *testing.T) {
	server := &slowMailServer{silent: true}
	repo := &fakeRepository{alerts: []Alert{{ID: 7, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1}, Enabled: true}}}
	now := time.Now()
	evaluator := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2},
		NewDispatcher(server.start(t), nil, nil), func() time.Time { return now })
	ctx, stop := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, stop)
	started := time.Now()
	if err := evaluator.Run(ctx); err == nil {
		t.Fatal("no error")
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Fatalf("stopped after %s", took)
	}
	if state := repo.alerts[0].DeliveryState; state == nil || state.AttemptCounts[1] != 0 {
		t.Fatalf("state = %+v", state)
	}
}
