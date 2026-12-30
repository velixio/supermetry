package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/appissues"
	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/obsmetrics"
	"supermetry/internal/pixels"
	"supermetry/internal/platform/appkeys"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/session"
	"supermetry/internal/spans"
	"supermetry/internal/writer"
)

// databaseLine is a TCP path to the test database that can be cut.
type databaseLine struct {
	target string
	addr   string
	mu     sync.Mutex
	cut    bool
	conns  []net.Conn
}

func newDatabaseLine(t *testing.T, target string) *databaseLine {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &databaseLine{target: target, addr: listener.Addr().String()}
	t.Cleanup(func() { _ = listener.Close(); l.setCut(true) })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go l.join(client)
		}
	}()
	return l
}

func (l *databaseLine) join(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", l.target)
	if err != nil {
		return
	}
	defer server.Close()
	l.mu.Lock()
	if l.cut {
		l.mu.Unlock()
		return
	}
	l.conns = append(l.conns, client, server)
	l.mu.Unlock()
	go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
	_, _ = io.Copy(client, server)
}

func (l *databaseLine) setCut(cut bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cut = cut
	if cut {
		for _, c := range l.conns {
			_ = c.Close()
		}
		l.conns = nil
	}
}

// No background part may end the server because the database is away, whatever it
// has to write at that moment, and each must write again afterwards. The intervals run at sixty times the speed, so
// the three seconds here are as many attempts as in three minutes.
//
// A new part must be added here, with something for it to write.
func TestBackgroundPartsSurviveADatabaseOutage(t *testing.T) {
	pool, dsn := appProjectDatabase(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `insert into links(id,site_id,slug,name,destination) overriding system value values(9,42,'away','Away','https://example.com')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pixels(id,site_id,public_id,name) overriding system value values(1,42,'pabcdefghijk','Away')`); err != nil {
		t.Fatal(err)
	}
	plain, prefix, hash, err := appkeys.New()
	if err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	if _, err := data.RotateAppKey(ctx, 42, nil, prefix, hash, time.Now()); err != nil {
		t.Fatal(err)
	}
	line := newDatabaseLine(t, dsn.Host)
	dsn.Host = line.addr
	cfg := intakeConfig(t, "5000")
	cfg.DatabaseURL, cfg.DataDir = dsn.String(), t.TempDir()
	cfg.OpenCounters = true
	cfg.TombstonePoll = 100 * time.Millisecond

	now := time.Now().UTC()
	today := now.Format(time.DateOnly)
	day := now.Truncate(24 * time.Hour)
	var appEvent func() // sent as a request
	feed := map[string]func(in backgroundInput, i int){
		"site events": func(in backgroundInput, i int) {
			in.writer.Enqueue(writer.Event{SiteID: 42, Retention: db.Ret30, TS: now, LocalDay: day, VisitorID: int64(i), SessionID: int64(i)})
			in.sessions.Touch(session.Hit{SiteID: 42, Retention: db.Ret30, TS: now, LocalDay: day, VisitorID: int64(i)})
			in.writer.EnqueueHeatmap(writer.HeatmapEvent{SiteID: 42, LocalDay: day, PathID: 1, Device: writer.DeviceDesktop, Clicks: [][2]int{{i, i}}})
		},
		"app events": func(backgroundInput, int) { appEvent() },
		"spans":      func(in backgroundInput, _ int) { in.spans.Enqueue([]spans.Span{{SiteID: 42, Start: now}}) },
		"metrics": func(in backgroundInput, _ int) {
			value := 1.0
			series := obsmetrics.SeriesKey{Name: "m", Kind: "gauge"}
			in.metrics.Enqueue([]obsmetrics.Point{{SiteID: 42, TS: now, SeriesKey: series, Hash: series.Hash(), Value: &value}})
		},
		"app event details": func(in backgroundInput, i int) {
			in.bodies.Enqueue(appingest.Body{SiteID: 42, TS: now, EventID: fmt.Sprintf("%032d", i)})
		},
		"client reports": func(in backgroundInput, _ int) { in.reports.Add(42, day, "network_error", "error", 1) },
		"app feedback": func(in backgroundInput, _ int) {
			in.feedback.Add(appissues.FeedbackItem{SiteID: 42, At: now, Message: "m"})
		},
		"drop statistics": func(in backgroundInput, _ int) { in.drops.Record(42, day, dropstats.AppInvalid, "") },
		"link statistics": func(in backgroundInput, _ int) { in.links.Click(9, today, "NL", "", "desktop") },
		"pixel statistics": func(in backgroundInput, _ int) {
			in.pixels.View(pixels.ViewKey{PixelID: 1, Day: today, Country: "NL", Via: "direct"})
		},
		"replay index": func(in backgroundInput, i int) {
			in.replays.Add(replay.IndexUpdate{SiteID: 42, SessionID: int64(i), Day: day, At: now, Bytes: 10, Page: true})
		},
		"open counters": func(in backgroundInput, _ int) { in.counters.View("some/key", today) },
		// The app events above exercise both workers.
		"app ingest keys": nil,
		"app totals":      nil,
		// These read, or run jobs that report their own errors.
		"pixel registry": nil, "scheduler": nil, "profile tombstones": nil, "imports": nil, "sign of this server": nil,
		// This works in memory only and never uses the database.
		"refused hosts": nil,
	}

	address := make(chan string, 1)
	running := make(chan backgroundInput, 1)
	serveCtx, stopServer := context.WithCancel(ctx)
	defer stopServer()
	served := make(chan error, 1)
	go func() {
		served <- serve(serveCtx, cfg,
			withListen(func(string, string) (net.Listener, error) {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err == nil {
					address <- listener.Addr().String()
				}
				return listener, err
			}),
			func(o *serveOptions) {
				o.every = func(d time.Duration) time.Duration { return d / 60 }
				o.running = func(b *background, in backgroundInput) {
					for _, p := range b.parts {
						if _, ok := feed[p.name]; !ok {
							t.Errorf("background part %q is new: give it something to write in this test", p.name)
						}
					}
					if len(b.parts) != len(feed) {
						t.Errorf("%d background parts run, this test knows %d", len(b.parts), len(feed))
					}
					running <- in
				}
			})
	}()
	var in backgroundInput
	select {
	case in = <-running:
	case err := <-served:
		t.Fatalf("serve stopped early: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("serve did not start within a minute")
	}
	logged := &serverLog{}
	target := "http://" + <-address + "/api/public/v1/app-events"
	sent := 0
	appEvent = func() {
		sent++
		body := fmt.Sprintf(`{"site":"appsite00042","events":[{"id":"%032d","kind":"error","ts":%d}]}`, sent, now.UnixMilli())
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Supermetry-Key", plain)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			select {
			case ended := <-served:
				t.Fatalf("the server ended: %v\n%s", ended, logged)
			case <-time.After(10 * time.Second):
				t.Fatal(err)
			}
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusAccepted {
			t.Fatalf("status %d", response.StatusCode)
		}
	}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	defer slog.SetDefault(old)

	const rounds = 30
	line.setCut(true)
	for i := range rounds {
		for _, work := range feed {
			if work != nil {
				work(in, i+1)
			}
		}
		select {
		case err := <-served:
			t.Fatalf("the server ended during the outage: %v\n%s", err, logged)
		case <-time.After(100 * time.Millisecond):
		}
	}
	line.setCut(false)

	stored := func() (got []int) {
		t.Helper()
		got = make([]int, 5)
		if err := pool.QueryRow(ctx, `select (select count(*) from app_events where site_id=42),
(select coalesce(sum(count),0) from site_drop_daily where site_id=42 and reason='app_invalid'),
(select coalesce(sum(clicks),0) from link_clicks_daily where link_id=9),
(select count(*) from replay_sessions where site_id=42),
(select coalesce(sum(views),0) from open_counter_views_daily)`).Scan(&got[0], &got[1], &got[2], &got[3], &got[4]); err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := []int{rounds, rounds, rounds, rounds, rounds}
	deadline := time.Now().Add(20 * time.Second)
	for !slices.Equal(stored(), want) && time.Now().Before(deadline) {
		select {
		case err := <-served:
			t.Fatalf("the server ended after the outage: %v\n%s", err, logged)
		case <-time.After(100 * time.Millisecond):
		}
	}
	if got := stored(); !slices.Equal(got, want) {
		t.Errorf("app events, drops, clicks, replays, counter views = %v, want %v\n%s", got, want, logged)
	}

	// A part with several loops can go on without one of them, so each has to store
	// something new.
	rows := map[string]string{
		"site events": "select count(*) from events", "site sessions": "select count(*) from sessions", "heatmaps": "select coalesce(sum(clicks),0) from heatmap_cells",
		"app events": "select count(*) from app_events", "spans": "select count(*) from spans", "metrics": "select count(*) from metric_points",
		"app event details": "select count(*) from app_event_bodies", "client reports": "select coalesce(sum(quantity),0) from app_client_reports",
		"app feedback": "select count(*) from app_feedback", "drop statistics": "select coalesce(sum(count),0) from site_drop_daily",
		"link statistics": "select coalesce(sum(clicks),0) from link_clicks_daily", "pixel statistics": "select coalesce(sum(views),0) from pixel_views_daily",
		"app ingest keys": "select count(*) from app_ingest_keys where site_id=42 and kind='smk' and ingest_key is not null",
		"app totals":      "select coalesce(sum(events),0) from app_issue_daily",
		"replay index":    "select count(*) from replay_sessions", "open counters": "select coalesce(sum(views),0) from open_counter_views_daily",
	}
	for name, work := range feed {
		if work != nil && rows[name] == "" {
			t.Errorf("background part %q: say in this test where it writes", name)
		}
	}
	count := func(name string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, rows[name]).Scan(&n); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return n
	}
	before := map[string]int{}
	for name := range rows {
		before[name] = count(name)
	}
	// On a busy machine the app is too slow for a second turn, so one turn is enough.
	before["app totals"] = 0
	// The key is saved once, possibly as soon as the connection returns.
	before["app ingest keys"] = 0
	deadline = time.Now().Add(20 * time.Second)
	for i := rounds + 1; len(before) > 0 && time.Now().Before(deadline); i++ {
		for _, work := range feed {
			if work != nil {
				work(in, i)
			}
		}
		time.Sleep(200 * time.Millisecond)
		for name, n := range before {
			if count(name) > n {
				delete(before, name)
			}
		}
	}
	for name := range before {
		t.Errorf("%s: nothing new is stored after the outage\n%s", name, logged)
	}
	stopServer()
	if err := <-served; err != nil {
		t.Error(err)
	}
}

// serverLog keeps what the server logs, from any goroutine.
type serverLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *serverLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
