package alerts

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/platform/mail"
	"supermetry/internal/sites"
)

// slowMailServer takes emails, but waits before it confirms one. With silent it
// never says anything, and it hangs when it hears an address that starts with "bad".
type slowMailServer struct {
	delay     time.Duration
	silent    bool
	stalls    atomic.Int32 // that many connections get no answer
	mu        sync.Mutex
	got       map[string]int // emails for each recipient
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
	if s.silent || s.stalls.Add(-1) >= 0 {
		_, _ = reader.ReadString('\n') // until the client leaves
		return
	}
	say := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	say("220 test")
	to := ""
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if address, ok := strings.CutPrefix(strings.TrimSpace(line), "RCPT TO:"); ok {
			to = strings.Trim(address, "<>")
			if strings.HasPrefix(to, "bad") {
				_, _ = reader.ReadString('\n')
				return
			}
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
			s.mu.Lock()
			if s.got == nil {
				s.got = map[string]int{}
			}
			s.got[to]++
			s.mu.Unlock()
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
	rows, _, err := f.service.ListHistory(context.Background(), f.principal, f.siteID, HistoryFilter{AlertID: alertID})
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
	limits.email.Each = 300 * time.Millisecond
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
	limits.email = mail.Allowance{Start: 200 * time.Millisecond, Each: 20 * time.Second}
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

func (s *slowMailServer) received(address string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got[address]
}

// An address on which the server hangs uses up the time of each run. The rule after it
// still gets every email and webhook of a steady flow of issues.
func TestBadAddressDoesNotStopTheNextRule(t *testing.T) {
	server := &slowMailServer{}
	limits := defaultDeliveryLimits
	limits.email = mail.Allowance{Start: 300 * time.Millisecond, Each: 300 * time.Millisecond}
	f, first, second, hooks, run := slowMailFixture(t, server, limits)
	ctx := context.Background()
	bad, err := f.service.CreateChannel(ctx, f.principal, ChannelInput{Kind: ChannelEmail, Name: "Bad", Recipients: []string{"bad@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update alerts set channel_ids=array[$2::bigint] where id=$1`, first.ID, bad.ID); err != nil {
		t.Fatal(err)
	}
	const issues = 12
	f.source.newIssues = nil
	for i := range issues {
		f.source.newIssues = append(f.source.newIssues, AppIssue{ID: int64(100 + i), Title: "Crash", Kind: "crash", Events: 1, FirstSeen: f.now})
		_ = run()
		// One run late at most: the first run cannot know the bad address yet.
		if got := server.received("owner@example.test"); got < i {
			t.Fatalf("run %d: %d emails", i+1, got)
		}
		if got := int(hooks.Load()); got < i {
			t.Fatalf("run %d: %d webhooks", i+1, got)
		}
	}
	// On a busy machine good emails can use up the time of a run too.
	for range 3 {
		_ = run()
	}
	if got := server.received("owner@example.test"); got != issues || hooks.Load() != issues {
		t.Errorf("%d emails and %d webhooks of the second rule, want %d", got, hooks.Load(), issues)
	}
	var failed int
	var rows int
	if err := f.pool.QueryRow(ctx, `select count(*) from alert_delivery_log where alert_id=$1 and status='succeeded'`, second.ID).Scan(&rows); err != nil || rows != 2*issues {
		t.Errorf("%d rows in the history of the second rule, want %d (%v)", rows, 2*issues, err)
	}
	if err := f.pool.QueryRow(ctx, `select count(*) from alert_delivery_log where alert_id=$1 and status='failed' and attempts=3`, first.ID).Scan(&failed); err != nil || failed < 2 {
		t.Errorf("%d given up for the bad address, %v", failed, err)
	}
}

func trafficFixture(t *testing.T, server *slowMailServer, limits deliveryLimits, lists ...[]string) (alerts []Alert, row func(Alert) DeliveryRecord, run func(time.Duration)) {
	t.Helper()
	dispatcher := NewDispatcher(server.start(t), nil, nil)
	service, _, principal, siteID, _ := newServiceTestWithDeliverer(t, dispatcher)
	ctx := context.Background()
	for i, recipients := range lists {
		channel, err := service.CreateChannel(ctx, principal, ChannelInput{Kind: ChannelEmail, Name: fmt.Sprintf("Team %d", i), Recipients: recipients})
		if err != nil {
			t.Fatal(err)
		}
		alert, err := service.CreateAlert(ctx, principal, siteID, AlertInput{Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{channel.ID}})
		if err != nil {
			t.Fatal(err)
		}
		alerts = append(alerts, alert)
	}
	now := time.Now()
	e := NewEvaluator(service, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: siteID, TZ: time.UTC}}, &fakeActiveVisitors{visitors: 2}, dispatcher, func() time.Time { return now })
	e.limits = limits
	run = func(after time.Duration) {
		now = now.Add(after)
		_ = e.Run(ctx)
	}
	row = func(alert Alert) DeliveryRecord {
		t.Helper()
		rows, _, err := service.ListHistory(ctx, principal, siteID, HistoryFilter{AlertID: alert.ID})
		if err != nil || len(rows) != 1 {
			t.Fatalf("history = %+v, %v", rows, err)
		}
		return rows[0]
	}
	return alerts, row, run
}

// The emails of one channel take longer than a run has, and each arrives once.
func TestManyRecipientsOnASlowServer(t *testing.T) {
	server := &slowMailServer{delay: 100 * time.Millisecond}
	limits := defaultDeliveryLimits
	limits.email.Start = 250 * time.Millisecond
	var recipients []string
	for i := range 8 {
		recipients = append(recipients, fmt.Sprintf("r%d@example.test", i))
	}
	alerts, row, run := trafficFixture(t, server, limits, recipients)
	run(0)
	if got := row(alerts[0]); got.Status != DeliveryPending || got.Attempts != 0 || server.taken.Load() == 0 || server.taken.Load() == 8 {
		t.Fatalf("after one run: %+v, %d emails", got, server.taken.Load())
	}
	for range 8 {
		run(time.Minute)
	}
	if got := row(alerts[0]); got.Status != DeliverySucceeded || got.Attempts != 1 {
		t.Errorf("at the end: %+v", got)
	}
	for _, r := range recipients {
		if server.received(r) != 1 {
			t.Errorf("%s has %d emails", r, server.received(r))
		}
	}
}

func TestTrafficAlertsTakeTurns(t *testing.T) {
	server := &slowMailServer{}
	limits := defaultDeliveryLimits
	limits.email = mail.Allowance{Start: 100 * time.Millisecond, Each: 100 * time.Millisecond}
	alerts, row, run := trafficFixture(t, server, limits, []string{"bad@example.test"}, []string{"good@example.test"})
	run(0)
	if a, b := row(alerts[0]), row(alerts[1]); a.Attempts != 1 || b.Attempts != 0 || b.Status != DeliveryPending {
		t.Fatalf("after one run: %+v, %+v", a, b)
	}
	run(5 * time.Minute)
	if a, b := row(alerts[0]), row(alerts[1]); a.Attempts != 2 || b.Status != DeliverySucceeded {
		t.Fatalf("after two runs: %+v, %+v", a, b)
	}
}

// Only a mail server that is silent for the whole hour has a waiting email given up.
func TestWaitingAlertEmailIsGivenUp(t *testing.T) {
	server := &slowMailServer{silent: true}
	limits := defaultDeliveryLimits
	limits.email.Each = 30 * time.Millisecond
	lists := [][]string{}
	for i := range 6 {
		lists = append(lists, []string{fmt.Sprintf("a%d@example.test", i), "b@example.test"})
	}
	alerts, row, run := trafficFixture(t, server, limits, lists...)
	run(0)
	for range 6 {
		run(9 * time.Minute)
	}
	run(5 * time.Minute)
	count := func(status DeliveryStatus) (n int) {
		for _, alert := range alerts {
			if row(alert).Status == status {
				n++
			}
		}
		return n
	}
	if n := count(DeliveryFailed); n != 0 {
		t.Fatalf("%d given up before the hour is over", n)
	}
	run(time.Minute)
	gaveUp := 0
	for _, alert := range alerts {
		if got := row(alert); got.Status == DeliveryFailed {
			gaveUp++
			if got.ErrorText != "given up after 1 hour, because the mail server does not answer" {
				t.Errorf("%+v", got)
			}
		}
	}
	if gaveUp != 5 { // the sixth was the one that was tried
		t.Fatalf("%d given up after an hour, want 5", gaveUp)
	}
}

// After a downtime the old emails wait for their turn, although the server stalls once
// and was silent before: nobody tried in between.
func TestOldAlertEmailsSurviveAStall(t *testing.T) {
	server := &slowMailServer{}
	server.stalls.Store(1)
	limits := defaultDeliveryLimits
	limits.email.Each = 2 * time.Second
	lists := [][]string{}
	for i := range 6 {
		lists = append(lists, []string{fmt.Sprintf("a%d@example.test", i), fmt.Sprintf("b%d@example.test", i)})
	}
	alerts, row, run := trafficFixture(t, server, limits, lists...)
	run(0) // all wait behind the one that stalls
	if n := server.taken.Load(); n != 0 {
		t.Fatalf("%d emails before the downtime", n)
	}
	server.stalls.Store(1)
	run(3 * time.Hour)
	for range 3 {
		run(15 * time.Second)
	}
	for i, alert := range alerts {
		if got := row(alert); got.Status != DeliverySucceeded {
			t.Errorf("alert %d: %+v", i, got)
		}
		for _, r := range lists[i] {
			if server.received(r) != 1 {
				t.Errorf("%s has %d emails", r, server.received(r))
			}
		}
	}
}

// Without the alerts there is no run that could wait for something: the error gets the
// growing pauses of the scheduler.
func TestAlertsThatCannotBeLoadedAreAPlainError(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	repo := &fakeRepository{}
	e := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{}, &fakeActiveVisitors{}, &fakeDeliverer{}, func() time.Time { return now })
	e.evaluateAt = now.Add(-time.Minute) // emails wait
	repo.loadErr = errors.New("database is down")
	if err := e.Job().Run(context.Background()); err == nil || err.Error() != "load alerts: database is down" || e.pause != 0 {
		t.Fatalf("%v, pause %s", err, e.pause)
	}
}

// An alert that fails each time is tried soon again, but never keeps the others waiting
// longer than usual.
func TestSteadyErrorsDoNotSlowTheJob(t *testing.T) {
	e := NewEvaluator(&fakeRepository{}, &fakeMetricSource{}, staticRegistry{}, &fakeActiveVisitors{}, &fakeDeliverer{}, nil)
	var pauses []time.Duration
	for range 8 {
		if err := e.nextRun(time.Now(), time.Minute, errors.New("alert 1 fails")); err == nil {
			t.Fatal("no error")
		}
		pauses = append(pauses, e.pause/time.Second)
	}
	if !slices.Equal(pauses, []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}) {
		t.Fatalf("pauses %v", pauses)
	}
	if err := e.nextRun(time.Now(), time.Minute, nil); err != nil || e.retry != 0 {
		t.Fatalf("%v, retry %s", err, e.retry)
	}
}

// The history row remembers who has the email. It is written again when the server
// stopped before it was there.
func TestDeliveryWithoutAHistoryRowSendsOnce(t *testing.T) {
	server := &slowMailServer{}
	server.stalls.Store(1)
	limits := defaultDeliveryLimits
	limits.email.Each = time.Second
	f, first, second, _, run := slowMailFixture(t, server, limits)
	ctx := context.Background()
	channel, err := f.service.CreateChannel(ctx, f.principal, ChannelInput{Kind: ChannelEmail, Name: "Two", Recipients: []string{"good@example.test", "bad@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update alerts set enabled=false where id=$1`, second.ID)
	exec(`update alerts set channel_ids=array[$2::bigint] where id=$1`, first.ID, channel.ID)
	_ = run() // nobody gets it
	exec(`delete from alert_delivery_log where alert_id=$1`, first.ID)
	exec(`update alerts set delivery_state=delivery_state-'attempt_counts' where id=$1`, first.ID)
	for range 3 {
		_ = run()
	}
	if got := server.received("good@example.test"); got != 1 {
		t.Fatalf("%d emails, want 1", got)
	}
}

// More emails than a dozen runs have time for. The server is slow but works, so each
// arrives, however long it takes.
func TestLongQueueOnASlowServerLosesNothing(t *testing.T) {
	server := &slowMailServer{delay: 20 * time.Millisecond}
	limits := defaultDeliveryLimits
	limits.email.Start = 30 * time.Millisecond // two emails, or one on a busy machine
	lists := [][]string{}
	for i := range 40 {
		lists = append(lists, []string{fmt.Sprintf("a%d@example.test", i)})
	}
	many := []string{}
	for i := range 12 {
		many = append(many, fmt.Sprintf("m%d@example.test", i))
	}
	alerts, row, run := trafficFixture(t, server, limits, append(lists, many)...)
	runs := 0
	for ; server.taken.Load() < 52 && runs < 80; runs++ {
		run(5 * time.Minute)
	}
	run(5 * time.Minute)
	if runs <= 12 {
		t.Fatalf("only %d runs: the test needs a longer queue", runs)
	}
	for _, alert := range alerts {
		if got := row(alert); got.Status != DeliverySucceeded || got.Attempts != 1 {
			t.Errorf("alert %d: %+v", alert.ID, got)
		}
	}
	for _, list := range append(lists, many) {
		for _, r := range list {
			if server.received(r) != 1 {
				t.Errorf("%s has %d emails", r, server.received(r))
			}
		}
	}
}

func TestGoodAddressBehindManyBadOnes(t *testing.T) {
	server := &slowMailServer{}
	limits := defaultDeliveryLimits
	limits.email = mail.Allowance{Start: 30 * time.Millisecond, Each: 20 * time.Millisecond}
	lists := [][]string{}
	for i := range 60 {
		lists = append(lists, []string{fmt.Sprintf("bad%d@example.test", i)})
	}
	alerts, row, run := trafficFixture(t, server, limits, append(lists, []string{"good@example.test"})...)
	for i := 0; i < 65 && server.received("good@example.test") == 0; i++ {
		run(5 * time.Minute)
	}
	// 20 ms can be too short for a good email on a busy machine: that is an attempt.
	if got := row(alerts[60]); got.Status == DeliveryFailed || server.received("good@example.test") != 1 {
		t.Fatalf("%+v, %d emails", got, server.received("good@example.test"))
	}
}

type countedVisitors struct{ asked int }

func (c *countedVisitors) ActiveSince(int32, time.Time) (int, []int32) { c.asked++; return 2, nil }

// While emails wait the job comes back after 15 seconds, but looks at the traffic only
// every 5 minutes, and on time.
func TestPostponedEmailsDoNotChangeTheEvaluation(t *testing.T) {
	repo := &fakeRepository{alerts: []Alert{
		{ID: 1, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1, ChannelIDs: []int64{1}, Enabled: true},
		{ID: 2, SiteID: 10, Kind: AlertTrafficSpike, Threshold: 1000, ChannelIDs: []int64{1}, Enabled: true},
	}}
	visitors := &countedVisitors{}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	started := now
	e := NewEvaluator(repo, &fakeMetricSource{}, staticRegistry{site: sites.Site{ID: 10, TZ: time.UTC}}, visitors, NewDispatcher(&mail.Fake{}, nil, nil), func() time.Time { return now })
	e.limits.email.Start = 0 // no email starts
	pause := func() time.Duration {
		t.Helper()
		err := e.Job().Run(context.Background())
		if err == nil {
			return jobInterval
		}
		if err.Error() != "run again" {
			t.Fatal(err)
		}
		return e.pause
	}
	var evaluated []time.Duration
	for now.Sub(started) < 11*time.Minute {
		before := visitors.asked
		wait := pause()
		if visitors.asked > before {
			evaluated = append(evaluated, now.Sub(started))
		}
		if wait > postponedPause {
			t.Fatalf("next run after %s", wait)
		}
		now = now.Add(wait)
	}
	if !slices.Equal(evaluated, []time.Duration{0, 5 * time.Minute, 10 * time.Minute}) {
		t.Fatalf("evaluated at %v", evaluated)
	}
	// The queue is empty again: one more run at the time of the evaluation.
	e.limits.email.Start = time.Minute
	pause()
	if repo.alerts[0].DeliveryState != nil {
		t.Fatal("the email still waits")
	}
}

// The email to the owner is tried once, so it does not wait with the other emails.
func TestOwnerEmailDoesNotWait(t *testing.T) {
	for _, channels := range []string{"webhook", "email"} {
		t.Run(channels, func(t *testing.T) {
			server := &slowMailServer{delay: 200 * time.Millisecond}
			limits := defaultDeliveryLimits
			limits.email.Start = 100 * time.Millisecond // the first email uses it up
			f, _, second, hooks, _ := slowMailFixture(t, server, limits)
			ctx := context.Background()
			owner := f.principal.UserID
			f.source.newIssues[0].AssigneeUserID = owner
			actions := []Action{{Type: ActionNotifyOwner}}
			if channels == "email" {
				actions = append(chanAction(f.channelID), actions...)
			} else {
				actions = append(chanAction(second.ChannelIDs[1]), actions...)
			}
			rule := f.newRule(t, "Owner", Rule{Trigger: Trigger{Type: TriggerIssue, Issue: &IssueTrigger{On: []string{"new"}}}, Actions: actions})
			if _, err := f.pool.Exec(ctx, `update alerts set enabled=false where id=$1`, second.ID); err != nil {
				t.Fatal(err)
			}
			sender := server.start(t)
			sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hooks.Add(1) }))
			defer sink.Close()
			owners := &fakeOwnerMailer{}
			e := NewRuleEvaluator(f.service, f.service, f.source, NewAppStore(f.pool), hookTo{NewDispatcher(sender, NewWebhookClient(WebhookOptions{AllowPrivate: true}), nil), sink.URL},
				staticRegistry{site: sites.Site{ID: f.siteID, Kind: sites.KindApp, TZ: time.UTC, Slug: "voicestudio"}}, func() time.Time { return f.now }).WithActions(nil, owners)
			e.base.limits = limits
			if err := e.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if channels == "email" {
				if got := deliveryRows(t, f, rule.ID)[ChannelEmail]; got.status != DeliveryPending || got.attempts != 0 {
					t.Fatalf("the email of the channel did not wait: %+v", got)
				}
			}
			if len(owners.sent) != 1 || owners.sent[0].userID != owner {
				t.Fatalf("emails to the owner: %+v", owners.sent)
			}
			if err := e.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if len(owners.sent) != 1 {
				t.Errorf("%d emails to the owner after another run", len(owners.sent))
			}
		})
	}
}
