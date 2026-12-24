package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// databaseSwitch passes connections on to the test database. While it is down, it
// closes them all.
type databaseSwitch struct {
	target string

	mu    sync.Mutex
	down  bool
	open  map[net.Conn]bool
	tries int // connections refused since it is down
}

func newDatabaseSwitch(t *testing.T, target string) (*databaseSwitch, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &databaseSwitch{target: target, open: map[net.Conn]bool{}}
	t.Cleanup(func() {
		_ = listener.Close()
		s.set(true)
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s, listener.Addr().String()
}

func (s *databaseSwitch) serve(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", s.target)
	if err != nil {
		return
	}
	defer server.Close()
	s.mu.Lock()
	if s.down {
		s.tries++
		s.mu.Unlock()
		return
	}
	s.open[client], s.open[server] = true, true
	s.mu.Unlock()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	_, _ = io.Copy(client, server)
	s.mu.Lock()
	delete(s.open, client)
	delete(s.open, server)
	s.mu.Unlock()
}

func (s *databaseSwitch) set(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.tries = down, 0
	if down {
		for conn := range s.open {
			_ = conn.Close()
		}
	}
}

func (s *databaseSwitch) refused() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tries
}

// The database is away for longer than several attempts to store something. The
// server goes on, and stores what came meanwhile once the database is back.
func TestServeSurvivesADatabaseOutage(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class,allowed_hosts,settings)
select id,'outagesite01','Site','UTC',30,array['example.com'],'{"replay":{"enabled":true,"sample_rate":100}}' from orgs where slug='org'`); err != nil {
		t.Fatal(err)
	}
	var database, schema string
	if err := pool.QueryRow(ctx, `select current_database(), current_schema()`).Scan(&database, &schema); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(os.Getenv("SUPERMETRY_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	port := dsn.Port()
	if port == "" {
		port = "5432"
	}
	link, address := newDatabaseSwitch(t, net.JoinHostPort(dsn.Hostname(), port))
	dsn.Host, dsn.Path = address, "/"+database
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()

	cfg := intakeConfig(t, "")
	cfg.DatabaseURL, cfg.DataDir, cfg.Replay.Enabled = dsn.String(), t.TempDir(), true
	listening := make(chan string, 1)
	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- serve(serveCtx, cfg, withFlushEvery(200*time.Millisecond), withFreeDisk(), withListen(func(string, string) (net.Listener, error) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err == nil {
				listening <- listener.Addr().String()
			}
			return listener, err
		}))
	}()
	var base string
	select {
	case host := <-listening:
		base = "http://" + host
	case err := <-served:
		t.Fatalf("serve stopped early: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("serve did not listen within a minute")
	}

	const browser = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	do := func(method, path, agent string, body []byte, want int) []byte {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("User-Agent", agent)
		request.Header.Set("Accept-Language", "en-US,en;q=0.9")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		answer, _ := io.ReadAll(response.Body)
		if response.StatusCode != want {
			t.Fatalf("%s: status %d, want %d: %s", path, response.StatusCode, want, answer)
		}
		return answer
	}
	pageview := func(agent string) {
		t.Helper()
		do(http.MethodPost, "/api/public/v1/events", agent, []byte(`{"site":"outagesite01","name":"pageview","url":"https://example.com/page"}`), http.StatusAccepted)
	}
	stored := func(what, sql string, want int) {
		t.Helper()
		var got int
		for wait := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
			if err := pool.QueryRow(ctx, sql).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == want {
				return
			}
			if time.Now().After(wait) {
				t.Fatalf("%d %s stored, want %d", got, what, want)
			}
		}
	}

	pageview(browser)
	stored("events", `select count(*) from events`, 1)
	var recording struct {
		Mode    string `json:"m"`
		Version string `json:"v"`
	}
	if answer := do(http.MethodPost, "/api/replay/start", browser, []byte(`{"s":"outagesite01","u":"https://example.com/page"}`), http.StatusOK); json.Unmarshal(answer, &recording) != nil || recording.Mode != "full" {
		t.Fatalf("no recording: %s", answer)
	}
	var chunk bytes.Buffer
	packer := gzip.NewWriter(&chunk)
	_, _ = io.Copy(packer, strings.NewReader("{\"type\":4}\n"))
	if err := packer.Close(); err != nil {
		t.Fatal(err)
	}

	link.set(true)
	pageview(browser)
	pageview("Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)")
	do(http.MethodPost, "/api/replay/chunk?s=outagesite01&q=0&p=1&v="+url.QueryEscape(recording.Version), browser, chunk.Bytes(), http.StatusAccepted)
	// Long enough for several attempts of each job.
	for wait := time.Now().Add(time.Minute); link.refused() < 20; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(wait) {
			t.Fatal("the server does not try to reach the database")
		}
	}
	select {
	case err := <-served:
		t.Fatalf("the server stopped: %v", err)
	case <-time.After(3 * time.Second):
	}
	do(http.MethodGet, "/healthz", browser, nil, http.StatusOK)
	pageview(browser)

	link.set(false)
	stored("events", `select count(*) from events`, 3)
	stored("recordings", `select count(*) from replay_sessions`, 1)
	var size, pages int64
	if err := pool.QueryRow(ctx, `select bytes, pages from replay_sessions`).Scan(&size, &pages); err != nil || size != int64(chunk.Len()) || pages != 1 {
		t.Errorf("the recording has %d bytes and %d pages, %v; want %d and 1", size, pages, err, chunk.Len())
	}
	stored("filtered events", `select coalesce(sum(count),0) from site_drop_daily where reason like 'bot%'`, 1)
	stop()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}
