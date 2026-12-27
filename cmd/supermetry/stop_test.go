package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/appissues"
	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/obsmetrics"
	"supermetry/internal/pixels"
	"supermetry/internal/replay"
	"supermetry/internal/session"
	"supermetry/internal/spans"
	"supermetry/internal/writer"
)

// silentLine is a TCP line to target. Once it is silent it swallows everything, and new
// connections get no answer. Without a target it is silent from the start.
func silentLine(t *testing.T, target string) (addr string, silent *atomic.Bool) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	silent = &atomic.Bool{}
	silent.Store(target == "")
	pump := func(to, from net.Conn) {
		defer to.Close()
		buffer := make([]byte, 32<<10)
		for {
			n, err := from.Read(buffer)
			if n > 0 && !silent.Load() {
				_, _ = to.Write(buffer[:n])
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if silent.Load() {
				go func() { _, _ = io.Copy(io.Discard, client) }()
				continue
			}
			server, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			go pump(server, client)
			go pump(client, server)
		}
	}()
	return listener.Addr().String(), silent
}

func TestUsualStopIsOverInTime(t *testing.T) {
	l := usualStop
	steps := []time.Duration{0, l.requests, l.jobs, l.data, l.counts, l.erase, l.uploads, l.all}
	for i := 1; i < len(steps); i++ {
		if steps[i] <= steps[i-1] {
			t.Errorf("step %d ends at %s, the one before at %s", i, steps[i], steps[i-1])
		}
	}
	for _, name := range []string{"../../deploy/docker-compose.yml", "../../deploy/coolify/docker-compose.yml", "../../deploy/helm/supermetry/values.yaml"} {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(text), "stop_grace_period: 90s") && !strings.Contains(string(text), "terminationGracePeriodSeconds: 90") {
			t.Errorf("%s does not give the server 90 seconds", name)
		}
	}
	if l.all > 80*time.Second {
		t.Errorf("a stop can take %s, too close to the 90 seconds it has", l.all)
	}
}

func TestAStopDoesNotWaitForWhatHangs(t *testing.T) {
	logged := &serverLog{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	defer slog.SetDefault(before)
	synctest.Test(t, func(t *testing.T) {
		s := &stopping{stopLimits: stopLimits{jobs: 2 * time.Second, data: 5 * time.Second, all: 7 * time.Second}}
		over := make(chan struct{})
		defer close(over)
		hang := func() error { <-over; return nil }
		early := false
		s.close("not begun", func() { early = true })
		s.begin()
		s.wait(s.jobs, resume(s.start("jobs", hang))...)
		if took := time.Since(s.began); took != s.jobs || s.err != nil {
			t.Errorf("waited %s for what the next start does, want %s; error %v", took, s.jobs, s.err)
		}
		s.wait(s.data, s.start("hangs", hang), s.start("fails", func() error { time.Sleep(time.Second); return errors.New("broken") }), s.start("hangs too", hang))
		if took := time.Since(s.began); took != s.data || !early {
			t.Errorf("waited %s, want %s", took, s.data)
		}
		s.close("last", func() { <-over })
		s.close("quick", func() {})
		if took := time.Since(s.began); took != s.all {
			t.Errorf("ended after %s, want %s", took, s.all)
		}
		for _, text := range []string{"hangs: not finished", "hangs too: not finished", "broken", "last: not finished"} {
			if s.err == nil || !strings.Contains(s.err.Error(), text) {
				t.Errorf("the error does not have %q: %v", text, s.err)
			}
		}
	})
	for _, name := range []string{"part=hangs ", `part="hangs too"`, "part=last"} {
		if !strings.Contains(logged.String(), name) {
			t.Errorf("the log does not name %s:\n%s", name, logged)
		}
	}
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "part=jobs ") != strings.Contains(line, "level=INFO") || strings.Contains(line, "part=jobs ") != strings.Contains(line, "nothing is lost") {
			t.Errorf("only the line about the jobs says that nothing is lost: %s", line)
		}
	}
	if !strings.Contains(logged.String(), "part=jobs ") {
		t.Errorf("the log does not name the jobs:\n%s", logged)
	}
}

// The whole server, with something to do for every part of the stop.
func TestAStopWithWorkForEveryPart(t *testing.T) {
	for _, state := range []string{"working", "silent", "silent for a time"} {
		t.Run("the database is "+state, func(t *testing.T) { stopServerWithWork(t, state) })
	}
}

// stopServerWithWork stops a server whose database works, is silent, or is silent until 14
// seconds after the stop has begun. In the last case the table of the events is also locked
// until 20 seconds after it. The connections from before are lost for good.
func stopServerWithWork(t *testing.T, state string) {
	healthy, returns := state == "working", state == "silent for a time"
	pool, dsn := appProjectDatabase(t)
	ctx := t.Context()
	for _, sql := range []string{
		`insert into links(id,site_id,slug,name,destination) overriding system value values(9,42,'away','Away','https://example.com')`,
		`insert into pixels(id,site_id,public_id,name) overriding system value values(1,42,'pabcdefghijk','Away')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	databaseAddr, silent := silentLine(t, dsn.Host)
	dsn.Host = databaseAddr
	cfg := intakeConfig(t, "5000")
	cfg.DatabaseURL, cfg.DataDir, cfg.OpenCounters = dsn.String(), t.TempDir(), true
	limits := usualStop
	if returns { // on a small server, whose pool has fewer connections than there are parts
		limits = stopLimits{requests: time.Second, jobs: 2 * time.Second, data: 45 * time.Second, counts: 50 * time.Second,
			erase: 51 * time.Second, uploads: 52 * time.Second, all: 53 * time.Second}
		cfg.DatabaseURL += "&pool_max_conns=8"
	} else if !healthy {
		limits = stopLimits{requests: time.Second, jobs: 2 * time.Second, data: 5 * time.Second, counts: 6 * time.Second,
			erase: 7 * time.Second, uploads: 8 * time.Second, all: 9 * time.Second}
		storage, _ := silentLine(t, "")
		cfg.Replay = config.ReplayEnv{Enabled: true, S3: &config.S3Env{Endpoint: "http://" + storage, Bucket: "recordings", Region: "us-east-1", AccessKey: "a", SecretKey: "s"}}
		// A recording that waits for its upload.
		folder := replaySpillDir(cfg.DataDir)
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		name := base64.RawURLEncoding.EncodeToString([]byte("42/2026-10-10/1.ndjson.gz")) + ".spill"
		if err := os.WriteFile(filepath.Join(folder, name), []byte("recording"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logged := &serverLog{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	defer slog.SetDefault(before)

	address, running, served := make(chan string, 1), make(chan backgroundInput, 1), make(chan error, 1)
	serveCtx, stopServer := context.WithCancel(ctx)
	defer stopServer()
	go func() {
		served <- serve(serveCtx, cfg, withListen(func(string, string) (net.Listener, error) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err == nil {
				address <- listener.Addr().String()
			}
			return listener, err
		}), func(o *serveOptions) {
			o.stop = limits
			o.running = func(_ *background, in backgroundInput) { running <- in }
		})
	}()
	var in backgroundInput
	select {
	case in = <-running:
	case err := <-served:
		t.Fatalf("the server ended early: %v\n%s", err, logged)
	case <-time.After(90 * time.Second):
		t.Fatalf("the server did not start\n%s", logged)
	}
	base := "http://" + <-address

	now := time.Now().UTC()
	today, day := now.Format(time.DateOnly), now.Truncate(24*time.Hour)
	// Each request has a connection of its own. Otherwise the client can open one that it then
	// does not use, because another one is free again, and a server that stops waits five
	// seconds for the first request of such a connection.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	envelope := func(body string) {
		request, _ := http.NewRequest(http.MethodPost, base+"/api/42/envelope/?sentry_key="+intakeTestKey, strings.NewReader(body))
		request.Header.Set("User-Agent", "sentry.go/0.30.0")
		if response, err := client.Do(request); err == nil {
			_ = response.Body.Close()
		} else if healthy {
			t.Error(err)
		}
	}
	const rounds = 5
	var unlock func()
	feed := func(i int) {
		envelope(fmt.Sprintf("{}\n{\"type\":\"event\"}\n{\"event_id\":\"%032d\",\"platform\":\"native\",\"exception\":{\"values\":[{\"type\":\"E\",\"value\":\"m\",\"stacktrace\":{\"frames\":[{\"instruction_addr\":\"0x1010\",\"package\":\"libx.so\"}]}}]},\"debug_meta\":{\"images\":[{\"type\":\"elf\",\"debug_id\":\"%08x-1111-2222-3333-444444444444\",\"code_file\":\"libx.so\",\"image_addr\":\"0x1000\",\"image_size\":4096}]}}\n", i, i))
		envelope(fmt.Sprintf("{}\n{\"type\":\"log\",\"item_count\":1,\"content_type\":\"application/vnd.sentry.items.log+json\"}\n{\"items\":[{\"timestamp\":%d,\"trace_id\":\"%032d\",\"level\":\"info\",\"body\":\"x\"}]}\n", now.Unix(), i))
		in.writer.Enqueue(writer.Event{SiteID: 42, Retention: db.Ret30, TS: now, LocalDay: day, VisitorID: int64(i), SessionID: int64(i)})
		in.sessions.Touch(session.Hit{SiteID: 42, Retention: db.Ret30, TS: now, LocalDay: day, VisitorID: int64(i)})
		in.writer.EnqueueHeatmap(writer.HeatmapEvent{SiteID: 42, LocalDay: day, PathID: 1, Device: writer.DeviceDesktop, Clicks: [][2]int{{i, i}}})
		in.spans.Enqueue([]spans.Span{{SiteID: 42, TraceID: [16]byte{1, byte(i)}, SpanID: [8]byte{1, byte(i)}, Start: now}})
		value, series := 1.0, obsmetrics.SeriesKey{Name: "m", Kind: "gauge"}
		in.metrics.Enqueue([]obsmetrics.Point{{SiteID: 42, TS: now, SeriesKey: series, Hash: series.Hash(), Value: &value}})
		in.bodies.Enqueue(appingest.Body{SiteID: 42, TS: now, EventID: fmt.Sprintf("a%031d", i)})
		in.reports.Add(42, day, "network_error", "error", 1)
		in.feedback.Add(appissues.FeedbackItem{SiteID: 42, At: now, Message: "m"})
		in.drops.Record(42, day, dropstats.AppInvalid, "")
		in.links.Click(9, today, "NL", "", "desktop")
		in.pixels.View(pixels.ViewKey{PixelID: 1, Day: today, Country: "NL", Via: "direct"})
		in.replays.Add(replay.IndexUpdate{SiteID: 42, SessionID: int64(i), Day: day, At: now, Bytes: 10, Page: true})
		in.counters.View("some/key", today)
	}
	if !healthy {
		if returns {
			lock, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := lock.Exec(ctx, `lock table events in exclusive mode`); err != nil {
				t.Fatal(err)
			}
			unlock = sync.OnceFunc(func() { _ = lock.Rollback(context.WithoutCancel(ctx)) })
			defer unlock()
		} else {
			feed(0)
		}
		silent.Store(true)
		for range 3 { // requests that hang
			go func() {
				request, _ := http.NewRequest(http.MethodPost, base+"/api/private/auth/login", strings.NewReader(`{"email":"a@example.com","password":"abcdefghijkl"}`))
				request.Header.Set("Origin", cfg.BaseURL)
				request.Header.Set("Content-Type", "application/json")
				if response, err := http.DefaultClient.Do(request); err == nil {
					_ = response.Body.Close()
				}
			}()
		}
	}
	for i := range rounds {
		feed(i + 1)
	}
	if !healthy {
		time.Sleep(1500 * time.Millisecond) // the writers have begun, and hang
	}

	began := time.Now()
	stopServer()
	if returns {
		time.AfterFunc(14*time.Second, func() { silent.Store(false) })
		time.AfterFunc(20*time.Second, unlock)
	}
	var err error
	select {
	case err = <-served:
	case <-time.After(3 * time.Minute):
		t.Fatalf("the server did not stop\n%s", logged)
	}
	took := time.Since(began)
	t.Logf("stopped after %s", took.Round(10*time.Millisecond))
	if state == "silent" {
		if took > limits.all+time.Second {
			t.Errorf("the stop took %s, want at most %s\n%s", took, limits.all, logged)
		}
		if err == nil {
			t.Error("the server ended without an error although it lost data")
		}
		// The parts end by themselves, and say what they could not store.
		for _, line := range []string{"writer abandoned queued rows", "writer abandoned session rows", "app event writer stopped before everything was stored", "spans are lost", "uploads of recordings"} {
			if !strings.Contains(logged.String(), line) {
				t.Errorf("the log does not have %q\n%s", line, logged)
			}
		}
		return
	}
	if returns {
		if took < 20*time.Second || took > 30*time.Second {
			t.Errorf("the stop took %s, want little more than the 20 seconds of the lock\n%s", took, logged)
		}
	} else if err != nil || took > 5*time.Second || strings.Contains(logged.String(), "does not wait longer") {
		t.Errorf("a stop with a working database took %s and ended with %v\n%s", took, err, logged)
	}
	misses := `select coalesce(sum(events),0) from app_missing_debug_files`
	if returns {
		// A lookup without an answer does not know whether the file is missing. Its event counts
		// as one without full details instead.
		misses = `select (` + misses + `) + (select coalesce(sum(count),0) from site_drop_daily where reason='app_details_skipped')`
	}
	if returns {
		var unfinished int
		if err := pool.QueryRow(ctx, `select coalesce(sum(count),0) from site_drop_daily where reason='app_details_skipped'`).Scan(&unfinished); err != nil || unfinished == 0 {
			t.Errorf("errors without full details: %d, %v, want some", unfinished, err)
		}
	}
	for _, query := range []string{
		misses,
		`select count(*) from events`, `select count(*) from sessions`, `select coalesce(sum(clicks),0) from heatmap_cells`,
		`select count(*) from app_events`, `select count(*) from spans`, `select count(*) from metric_points`, `select count(*) from app_feedback`,
		`select coalesce(sum(quantity),0) from app_client_reports`, `select coalesce(sum(count),0) from site_drop_daily where reason='app_invalid'`,
		`select coalesce(sum(clicks),0) from link_clicks_daily`, `select coalesce(sum(views),0) from pixel_views_daily`,
		`select count(*) from replay_sessions`, `select coalesce(sum(views),0) from open_counter_views_daily`,
	} {
		var stored int
		if err := pool.QueryRow(ctx, query).Scan(&stored); err != nil || stored != rounds {
			t.Errorf("%s: %d, %v, want %d", query, stored, err, rounds)
		}
	}
}
