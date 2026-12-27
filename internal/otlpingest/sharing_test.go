package otlpingest

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"supermetry/internal/appingest"
	"supermetry/internal/dropstats"
	"supermetry/internal/intakeshare"
	"supermetry/internal/obslogs"
	"supermetry/internal/obsmetrics"
	"supermetry/internal/sites"
	"supermetry/internal/spans"
)

type nullLogs struct{}

func (nullLogs) Enqueue(r []obslogs.Record) int { return len(r) }

type nullMetrics struct{}

func (nullMetrics) EnqueueLimited(_ []obsmetrics.Point, limit int) (int, int, bool) {
	return limit, 0, true
}

// readTimeout is the default of the production server.
const readTimeout = 30 * time.Second

// sharingServer serves all three routes with the given read timeout.
// Senders name their address in X-Forwarded-For.
func sharingServer(t testing.TB, timeout time.Duration, options ...func(*Handler)) (*rig, *httptest.Server) {
	t.Helper()
	a, b := testSite(), testSite()
	b.ID, b.App.DSNKeys = 43, []sites.DSNKey{{PublicKey: otherKey}}
	r := &rig{sink: &sink{}, stats: &stats{}}
	r.h = NewHandler(registry{[]sites.Site{a, b}}, nil, r.sink, nil, r.stats, func() time.Time { return testNow }).
		WithMetrics(nullMetrics{}, nil, r.stats).WithLogs(nullLogs{}, nil, r.stats).
		WithTrustedProxies([]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})
	for _, option := range options {
		option(r.h)
	}
	srv := httptest.NewUnstartedServer(r.h)
	srv.Config.ReadTimeout, srv.Config.ReadHeaderTimeout = timeout, 5*time.Second
	srv.Start()
	t.Cleanup(srv.Close)
	return r, srv
}

// stall opens a request that sends the first sent bytes of the largest body and
// then nothing.
func stall(t testing.TB, srv *httptest.Server, path, ip string, sent int) net.Conn {
	t.Helper()
	return stallOf(t, srv, path, ip, sent, MaxCompressedBytes)
}

func stallOf(t testing.TB, srv *httptest.Server, path, ip string, sent, size int) net.Conn {
	t.Helper()
	return stallAt(t, srv.Listener.Addr().String(), path, ip, sent, size)
}

func stallAt(t testing.TB, addr, path, ip string, sent, size int) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer %s\r\nX-Forwarded-For: %s\r\nContent-Type: application/x-protobuf\r\nContent-Length: %d\r\n\r\n",
		path, testKey, ip, size)
	go conn.Write(make([]byte, sent)) // ends late or fails when the server does not read all
	return conn
}

func send(srv *httptest.Server, path, ip, key, ct, encoding string, body []byte) (*http.Response, error) {
	return sendFrom(srv, path, ip, key, ct, encoding, bytes.NewReader(body))
}

// sendFrom sends no Content-Length unless body is a *bytes.Reader.
func sendFrom(srv *httptest.Server, path, ip, key, ct, encoding string, body io.Reader) (*http.Response, error) {
	return sendWith(srv.Client(), srv.URL+path, ip, key, ct, encoding, body)
}

func sendWith(client *http.Client, url, ip, key, ct, encoding string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Forwarded-For", ip)
	req.Header.Set("Content-Type", ct)
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	res, err := client.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
	}
	return res, err
}

// A sender whose bodies do not arrive leaves room for every other sender, on
// every route and in every encoding.
func TestStalledSenderLeavesRoomForOthers(t *testing.T) {
	for _, path := range []string{path42, pathMetrics42, pathLogs42} {
		t.Run(path[strings.LastIndex(path, "/")+1:], func(t *testing.T) {
			_, srv := sharingServer(t, readTimeout)
			for range maxReading {
				stall(t, srv, path, "192.0.2.1", 1000)
			}
			time.Sleep(400 * time.Millisecond) // longer than a request waits for a slot
			for _, ct := range []string{ctProto, ctJSON} {
				for _, enc := range []string{"", "gzip"} {
					body := []byte(nil)
					if ct == ctJSON {
						body = []byte("{}")
					}
					if enc != "" {
						body = gz(body)
					}
					start := time.Now()
					res, err := send(srv, path, "192.0.2.2", testKey, ct, enc, body)
					if err != nil || res.StatusCode != http.StatusOK {
						t.Fatalf("%s %q: %v %v", ct, enc, res, err)
					}
					if d := time.Since(start); d > 200*time.Millisecond {
						t.Errorf("%s %q took %v", ct, enc, d)
					}
				}
			}
		})
	}
}

// released fails unless everything taken from the limits comes back.
func released(t *testing.T, h *Handler) {
	t.Helper()
	releasedWithin(t, h, 5*time.Second)
}

// releasedWithin is released for a test that knows how long it can wait: less than
// the timeouts of its server, which would free the slots too.
func releasedWithin(t *testing.T, h *Handler, wait time.Duration) {
	t.Helper()
	limits := map[string]*intakeshare.Shares{"reading": h.reading, "buffers": h.buffers, "decoding": h.decoding, "inflated": h.inflated, "parsed": h.parsed}
	for name, s := range limits {
		used := func() int64 { n, _ := s.Used(); return n }
		for end := time.Now().Add(wait); used() != 0 && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if n := used(); n != 0 {
			t.Errorf("%s: %d still taken", name, n)
		}
	}
}

// Stalled requests leave room when they come from one IPv6 network, from several
// addresses, and when their bodies stop just before the end.
func TestStalledSendersLeaveRoomForLargeBodies(t *testing.T) {
	for name, tc := range map[string]struct {
		ips  []string
		sent int
	}{
		"one IPv6 network": {[]string{"2001:db8::1", "2001:db8::2", "2001:db8::3:4", "2001:db8:0:0:ffff::"}, 1000},
		"three addresses":  {[]string{"192.0.2.1", "192.0.2.3", "192.0.2.4"}, 1000},
		"large bodies":     {[]string{"192.0.2.1", "192.0.2.3", "192.0.2.4"}, MaxCompressedBytes - 1},
	} {
		t.Run(name, func(t *testing.T) {
			// The stalled requests, and those that wait, stay for the whole test. So
			// others find room or do not, however slow the machine is.
			const stay = 5 * time.Minute
			r, srv := sharingServer(t, stay, func(h *Handler) { h.bodyGrace, h.maxWait = stay, stay })
			srv.Client().Timeout = time.Minute
			var conns []net.Conn
			for _, ip := range tc.ips {
				for range maxReading {
					conns = append(conns, stall(t, srv, path42, ip, tc.sent))
				}
			}
			time.Sleep(time.Second)
			if n, _ := r.h.reading.Used(); name == "one IPv6 network" && n != maxReading/2 {
				t.Errorf("%d slots taken, want %d", n, maxReading/2)
			}
			// Field 15 is unknown to the decoder, which skips it.
			body := protowire.AppendBytes(protowire.AppendTag(nil, 15, protowire.BytesType), make([]byte, MaxCompressedBytes-100))
			for range 3 {
				if res, err := send(srv, path42, "192.0.2.2", testKey, ctProto, "", body); err != nil || res.StatusCode != http.StatusOK {
					t.Fatalf("%v %v", res, err)
				}
			}
			for _, c := range conns {
				c.Close()
			}
			// A busy machine needs a while to notice so many closed connections.
			releasedWithin(t, r.h, time.Minute)
		})
	}
}

// Requests without a valid key never hold a slot.
func TestUnauthenticatedTakesNoSlot(t *testing.T) {
	r, srv := sharingServer(t, readTimeout)
	for range 100 {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer 00000000000000000000000000000000\r\nContent-Type: application/x-protobuf\r\nContent-Length: 1000\r\n\r\nx", path42)
	}
	time.Sleep(100 * time.Millisecond)
	if _, peak := r.h.reading.Used(); peak != 0 {
		t.Errorf("%d slots were taken", peak)
	}
}

// filler returns a body that the decoder skips and that does not compress.
func filler(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	return protowire.AppendBytes(protowire.AppendTag(nil, 15, protowire.BytesType), b)
}

// A Collector sends everything from one address: 10 requests at once for each
// signal. None is refused, also while other senders stall.
func TestCollectorIsNotRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		bodies   map[string][]byte // by path
		perPath  int               // requests at once
		requests int               // for each of those
		encoding string
	}{
		"three signals, gzip batches": {map[string][]byte{
			path42:        gz(append(marshalRequest(manySpans(1000)), filler(300<<10)...)),
			pathMetrics42: gz(append(javaAgent(1000), filler(300<<10)...)),
			pathLogs42:    gz(append(marshalLogs(t, nRecords(900, "x")), filler(300<<10)...)),
		}, 10, 8, "gzip"},
		"largest bodies, uncompressed": {map[string][]byte{path42: filler(MaxCompressedBytes - 100)}, 10, 5, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, srv := sharingServer(t, readTimeout)
			r.h.dedup = newDigestSet(0, DedupTTL)
			for range maxReading {
				stall(t, srv, path42, "192.0.2.9", 1000)
			}
			var wg sync.WaitGroup
			var refused atomic.Int64
			for path, body := range tc.bodies {
				for range tc.perPath {
					wg.Go(func() {
						for range tc.requests {
							res, err := send(srv, path, "192.0.2.1", testKey, ctProto, tc.encoding, body)
							if err != nil || res.StatusCode != http.StatusOK {
								t.Log(path, res, err)
								refused.Add(1)
							}
						}
					})
				}
			}
			wg.Wait()
			if n := refused.Load(); n != 0 {
				t.Errorf("%d of %d requests refused", n, len(tc.bodies)*tc.perPath*tc.requests)
			}
			_, peak := r.h.buffers.Used()
			t.Logf("buffers: peak %d MiB of %d", peak>>20, readingBytes>>20)
		})
	}
}

// A body that arrives too slowly is answered, soon after its grace, with a status
// that OTLP senders retry, and counted.
func TestSlowBodyIsRetryable(t *testing.T) {
	const grace = 300 * time.Millisecond
	r, srv := sharingServer(t, readTimeout, func(h *Handler) { h.bodyGrace = grace })
	recorder := dropstats.New(dropPool(t), dropstats.Options{MaxSites: 10})
	r.h.intake = appingest.NewIntake(appingest.Config{DropStats: recorder})
	want := 0
	for _, size := range []int{2000, 200 << 10, MaxCompressedBytes} {
		want++
		for path, counter := range map[string]string{path42: "span_queue_full", pathMetrics42: "metric_queue_full", pathLogs42: "log_queue_full"} {
			start := time.Now()
			res, err := http.ReadResponse(bufio.NewReader(stallOf(t, srv, path, "192.0.2.1", 1000, size)), nil)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if d := time.Since(start); d < grace || d > grace+3*time.Second {
				t.Errorf("%s, %d bytes: answered after %v", path, size, d)
			}
			if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "5" {
				t.Errorf("%s: %d %v", path, res.StatusCode, res.Header)
			}
			r.stats.mu.Lock()
			if r.stats.m[counter] != want {
				t.Errorf("%s: %v", counter, r.stats.m)
			}
			r.stats.mu.Unlock()
		}
	}
	released(t, r.h)
	wantDrops(t, recorder, map[dropstats.Reason]uint64{dropstats.AppRequestBusy: uint64(3 * want)})
}

// refusals sends body total times, at once at a time, and returns how many were
// not accepted.
func refusals(t *testing.T, srv *httptest.Server, ip, encoding string, body func() io.Reader, at, total int) int64 {
	t.Helper()
	var wg sync.WaitGroup
	var refused atomic.Int64
	for range at {
		wg.Go(func() {
			for range total / at {
				if res, err := sendFrom(srv, path42, ip, testKey, ctProto, encoding, body()); err != nil || res.StatusCode != http.StatusOK {
					refused.Add(1)
				}
			}
		})
	}
	wg.Wait()
	return refused.Load()
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// Large bodies that one address sends at once wait for one another.
func TestLargeBodiesAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		body      []byte
		encoding  string
		chunked   bool
		at, total int
	}{
		"uncompressed":      {filler(2400 << 10), "", false, 30, 240},
		"gzip":              {gz(filler(1200 << 10)), "gzip", false, 60, 480},
		"no Content-Length": {filler(2400 << 10), "", true, 60, 180},
	} {
		t.Run(name, func(t *testing.T) {
			r, srv := sharingServer(t, readTimeout)
			r.h.dedup = newDigestSet(0, DedupTTL)
			// Without a length, the first bodies all stop early until every one
			// has started, so that all of them need more room together.
			var started sync.WaitGroup
			started.Add(tc.at)
			var bodies atomic.Int64
			body := func() io.Reader {
				if !tc.chunked {
					return bytes.NewReader(tc.body)
				}
				first := bodies.Add(1) <= int64(tc.at)
				return io.MultiReader(bytes.NewReader(tc.body[:firstBuffer/2]), readerFunc(func([]byte) (int, error) {
					if first {
						started.Done()
						started.Wait()
					}
					return 0, io.EOF
				}), bytes.NewReader(tc.body[firstBuffer/2:]))
			}
			start := time.Now()
			if n := refusals(t, srv, "192.0.2.1", tc.encoding, body, tc.at, tc.total); n != 0 {
				t.Errorf("%d of %d refused", n, tc.total)
			}
			t.Logf("%d bodies of %d KiB in %v", tc.total, len(tc.body)>>10, time.Since(start))
			released(t, r.h)
		})
	}
}

// One address that keeps many requests open leaves waiting places for others.
func TestWaitingRequestsLeaveRoomForOthers(t *testing.T) {
	// A request that finds no waiting place is refused at once.
	r, srv := sharingServer(t, readTimeout, func(h *Handler) { h.maxWait = time.Minute })
	r.h.dedup = newDigestSet(0, DedupTTL)
	heavy := gz(marshalRequest(manySpans(20000)))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var sent atomic.Int64
	for range 1500 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if res, err := send(srv, path42, "192.0.2.9", testKey, ctProto, "gzip", heavy); err != nil || res.StatusCode != http.StatusOK {
					time.Sleep(100 * time.Millisecond)
				}
				sent.Add(1)
			}
		})
	}
	for sent.Load() < 500 {
		time.Sleep(10 * time.Millisecond)
	}
	small := gz(marshalRequest(manySpans(10)))
	if n := refusals(t, srv, "192.0.2.1", "gzip", func() io.Reader { return bytes.NewReader(small) }, 30, 300); n != 0 {
		t.Errorf("%d of 300 refused", n)
	}
	close(stop)
	wg.Wait()
	t.Logf("the other address sent %d of %d KiB", sent.Load(), len(heavy)>>10)
	released(t, r.h)
}

// maxDecoding times this is the most that decompression can hold.
func TestGunzipMemory(t *testing.T) {
	large := gz(make([]byte, MaxDecompressedBytes))
	lying := append(bytes.Clone(large[:len(large)-4]), 0, 0, 159, 0) // almost 10 MiB, then the last growth
	many := bytes.Repeat(gz(make([]byte, 1<<20)), 21)
	for name, raw := range map[string][]byte{"largest": large, "wrong size": lying, "many members": many, "too large": gz(make([]byte, 100<<20))} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := gunzip(raw, make([]byte, 0, inflatedSize(raw)), MaxDecompressedBytes, func(int64) error { return nil }, func(int64) {})
		runtime.ReadMemStats(&after)
		// Buffers grown out of add up to less than the last but one; everything
		// allocated is an upper bound on what is live.
		n := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s: %d KiB, %v", name, n>>10, err)
		if n > 41<<20 {
			t.Errorf("%s: allocated %d MiB", name, n>>20)
		}
	}
}

// BenchmarkIntake sends gzip trace exports from one address over HTTP, as a
// Collector does.
func BenchmarkIntake(b *testing.B) {
	for _, n := range []int{10, 1000} {
		b.Run(fmt.Sprintf("spans=%d", n), func(b *testing.B) {
			r, srv := sharingServer(b, readTimeout)
			r.h.sink = nullSpans{}
			r.h.dedup = newDigestSet(0, DedupTTL) // the same body counts as new
			body := gz(marshalRequest(manySpans(n)))
			srv.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 64
			var refused atomic.Int64
			b.SetParallelism(4)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					if res, err := send(srv, path42, "192.0.2.1", testKey, ctProto, "gzip", body); err != nil || res.StatusCode != http.StatusOK {
						refused.Add(1)
					}
				}
			})
			b.ReportMetric(float64(refused.Load()), "refused")
		})
	}
}

type nullSpans struct{}

func (nullSpans) Enqueue([]spans.Span) bool { return true }

func manySpans(n int) *Request {
	req := goHTTP()
	scope := req.ResourceSpans[0].ScopeSpans[0]
	for len(scope.Spans) < n {
		sp := proto.Clone(scope.Spans[0]).(*tracepb.Span)
		binary.BigEndian.PutUint32(sp.SpanId, uint32(len(scope.Spans)))
		scope.Spans = append(scope.Spans, sp)
	}
	return req
}
