package replay

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"supermetry/internal/health"
)

// uploadServer serves the chunk and stylesheet routes with the given read
// timeout and grace. Senders name their address in X-Forwarded-For; 192.0.2.1 has a live
// session.
func uploadServer(t *testing.T, timeout, grace time.Duration) (srv *httptest.Server, chunkTarget string) {
	t.Helper()
	proxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	h, sessions, _, _, visitorID := newReplayTestHandler(t, replayInput(100))
	h.deps.TrustedProxies, h.grace = proxies, grace
	touchReplaySession(t, sessions, visitorID)
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	css := NewCSSHandler(store, func(id string) (int32, bool) { return 7, id == "site-public" },
		DefaultCSSUploads, func() { health.ReplayDropped.Add(1) }, WithCSSLimiter(nil, proxies))
	css.(*cssHandler).grace = grace
	mux := http.NewServeMux()
	mux.Handle(cssPathPrefix, css)
	mux.Handle("/", h)
	srv = httptest.NewUnstartedServer(mux)
	srv.Config.ReadTimeout, srv.Config.ReadHeaderTimeout = timeout, 5*time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, newChunkRequest(t, h, nil).URL.String()
}

// stallUpload opens a request that sends the first sent bytes of a larger body
// and then nothing.
func stallUpload(t *testing.T, srv *httptest.Server, method, target, ip string, sent, size int) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: test\r\nUser-Agent: test-agent\r\nX-Forwarded-For: %s\r\nContent-Length: %d\r\n\r\n", method, target, ip, size)
	if _, err := conn.Write(make([]byte, sent)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func upload(t *testing.T, srv *httptest.Server, method, target, ip string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("User-Agent", "test-agent")
	req.Header.Set("X-Forwarded-For", ip)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res
}

// A sender whose uploads do not arrive leaves room for every other sender.
func TestStalledUploadsLeaveRoomForOthers(t *testing.T) {
	srv, chunkTarget := uploadServer(t, 30*time.Second, uploadGrace)
	css := []byte("body{}")
	cssTarget := cssPathPrefix + cssHash(css) + "?s=site-public"
	for _, tc := range []struct {
		name, method, target string
		body                 []byte
		want                 int
	}{
		{"chunk", http.MethodPost, chunkTarget, gzipBody(t, []byte("{}")), http.StatusAccepted},
		{"css", http.MethodPut, cssTarget, gzipCSS(t, css), http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 150 {
				stallUpload(t, srv, tc.method, tc.target, "192.0.2.9", 100, maxChunkBytes)
			}
			time.Sleep(200 * time.Millisecond)
			// One more is refused, also without waiting for its body.
			start := time.Now()
			res, err := http.ReadResponse(bufio.NewReader(stallUpload(t, srv, tc.method, tc.target, "192.0.2.9", 100, 2000)), nil)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if d := time.Since(start); res.StatusCode != http.StatusServiceUnavailable || d > 3*time.Second {
				t.Errorf("one more upload: %d after %v", res.StatusCode, d)
			}
			if res := upload(t, srv, tc.method, tc.target, "192.0.2.1", tc.body); res.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", res.StatusCode, tc.want)
			}
		})
	}
}

// An upload that arrives too slowly is refused with a status that asks for a
// retry, and counted.
func TestSlowUploadIsDropped(t *testing.T) {
	srv, chunkTarget := uploadServer(t, 30*time.Second, 300*time.Millisecond)
	css := cssPathPrefix + cssHash([]byte("body{}")) + "?s=site-public"
	for _, tc := range []struct{ method, target string }{{http.MethodPost, chunkTarget}, {http.MethodPut, css}} {
		for _, size := range []int{2000, 200 << 10} {
			before, start := health.ReplayDropped.Load(), time.Now()
			res, err := http.ReadResponse(bufio.NewReader(stallUpload(t, srv, tc.method, tc.target, "192.0.2.1", 100, size)), nil)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if d := time.Since(start); d < 300*time.Millisecond || d > 3*time.Second {
				t.Errorf("%s, %d bytes: answered after %v", tc.method, size, d)
			}
			if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" || health.ReplayDropped.Load() != before+1 {
				t.Errorf("%s: %d %v", tc.method, res.StatusCode, res.Header)
			}
		}
	}
}
