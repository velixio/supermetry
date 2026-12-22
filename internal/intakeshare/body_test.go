package intakeshare

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// pacedServer reads bodies with a grace of 200 ms and then 10 KiB/s, and calls
// after once the body is read.
func pacedServer(t *testing.T, timeout time.Duration, after func(*http.Request)) (addr string, result chan error) {
	t.Helper()
	result = make(chan error, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := Pace(w, r, r.Body, 200*time.Millisecond)
		b.rate = 10 << 10
		_, err := io.Copy(io.Discard, b)
		b.Done(err)
		if after != nil {
			after(r)
		}
		result <- err
	}))
	srv.Config.ReadTimeout = timeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), result
}

// trickle sends chunks of size bytes, one every 50 ms.
func trickle(t *testing.T, addr string, chunks, size int) time.Time {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	start := time.Now()
	_, _ = conn.Write([]byte("POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 20480\r\n\r\n"))
	go func() {
		for range chunks {
			if _, err := conn.Write(make([]byte, size)); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	return start
}

func TestPace(t *testing.T) {
	for name, tc := range map[string]struct {
		timeout      time.Duration
		chunks, size int
		slow         bool
		least, most  time.Duration
	}{
		"steady connection":      {time.Minute, 20, 1024, false, 900 * time.Millisecond, 5 * time.Second}, // 20 KiB/s
		"a byte now and then":    {time.Minute, 200, 1, true, 200 * time.Millisecond, 1500 * time.Millisecond},
		"nothing":                {time.Minute, 0, 0, true, 200 * time.Millisecond, 1500 * time.Millisecond},
		"no server timeout":      {0, 0, 0, true, 200 * time.Millisecond, 1500 * time.Millisecond},
		"server timeout first":   {100 * time.Millisecond, 0, 0, true, 90 * time.Millisecond, 190 * time.Millisecond},
		"server timeout, steady": {500 * time.Millisecond, 20, 1024, true, 450 * time.Millisecond, 850 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			addr, result := pacedServer(t, tc.timeout, nil)
			start := trickle(t, addr, tc.chunks, tc.size)
			err := <-result
			if d := time.Since(start); Slow(err) != tc.slow || (err != nil) != tc.slow || d < tc.least || d > tc.most {
				t.Errorf("%v after %v", err, d)
			}
		})
	}
}

// Handling a request may take longer than its body had.
func TestPaceEndsWithTheBody(t *testing.T) {
	addr, result := pacedServer(t, time.Minute, func(r *http.Request) {
		select {
		case <-r.Context().Done():
			t.Error("the request was cancelled")
		case <-time.After(500 * time.Millisecond):
		}
	})
	res, err := http.Post("http://"+addr, "text/plain", bytes.NewReader(make([]byte, 100)))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

// A refused request is answered soon although little of its body arrived, and
// one whose body did arrive keeps its connection.
func TestRefuse(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Refuse(w, r)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	srv.Config.ReadTimeout = 30 * time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	answers := bufio.NewReader(conn)
	for _, tc := range []struct {
		sent int
		most time.Duration
		open bool
	}{{20480, drainTime / 2, true}, {1, 3 * drainTime, false}} {
		start := time.Now()
		_, _ = conn.Write([]byte("POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 20480\r\n\r\n"))
		_, _ = conn.Write(make([]byte, tc.sent))
		res, err := http.ReadResponse(answers, nil)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if d := time.Since(start); res.StatusCode != http.StatusServiceUnavailable || d > tc.most || res.Close == tc.open {
			t.Errorf("%d bytes sent: %d after %v, closed %v", tc.sent, res.StatusCode, d, res.Close)
		}
	}
}
