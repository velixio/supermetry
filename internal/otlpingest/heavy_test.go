package otlpingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A request that would take too much memory once parsed is refused with a
// status that senders do not retry, says what to change, and is counted.
func TestHeavyRequestIsRefused(t *testing.T) {
	r, srv := sharingServer(t, readTimeout)
	counters := map[string]string{path42: "span_invalid", pathMetrics42: "metric_invalid", pathLogs42: "log_invalid"}
	refused := map[string]int{}
	for _, s := range shapes() {
		if !strings.HasSuffix(s.name, " records") || strings.Contains(s.name, "valid") || strings.Contains(s.name, "full") {
			continue
		}
		body := s.body(MaxCompressedBytes - 1000)
		for _, enc := range []string{"", "gzip"} {
			if enc != "" {
				body = gz(body)
			}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+s.path, bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+testKey)
			req.Header.Set("Content-Type", s.contentType())
			req.Header.Set("Content-Encoding", enc)
			start := time.Now()
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var text bytes.Buffer
			_, _ = text.ReadFrom(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusRequestEntityTooLarge || res.Header.Get("Retry-After") != "" || !strings.Contains(text.String(), "smaller batches") {
				t.Errorf("%s %q: %d %q", s.name, enc, res.StatusCode, text.String())
			}
			t.Logf("%s %q: refused after %v", s.name, enc, time.Since(start))
			refused[counters[s.path]]++
		}
	}
	for name, n := range refused {
		if got := r.stats.m[name]; got != n {
			t.Errorf("%s = %d, want %d", name, got, n)
		}
	}
	released(t, r.h)
}

// Batches of SDKs (512), of a Collector (8,192) and the most records a request
// may have (10,000) pass, with many attributes on each.
func TestRealBatchesPass(t *testing.T) {
	_, srv := sharingServer(t, readTimeout)
	sizes := []int{512, 8192, 10_000}
	if raceEnabled {
		sizes = sizes[:1]
	}
	if !raceEnabled {
		if _, err := weigh(routeLogs, ctProto, batch(pathLogs42, false, 10_000, 40), parsedBytes); err != nil {
			t.Error("10,000 log records with 40 attributes:", err)
		}
	}
	for _, path := range []string{path42, pathLogs42, pathMetrics42} {
		for _, asJSON := range []bool{false, true} {
			for _, n := range sizes {
				body, ct := batch(path, asJSON, n, 20), ctProto
				if asJSON {
					ct = ctJSON
				}
				weight, err := weigh(kindOf(path), ct, body, parsedBytes)
				t.Logf("%s json=%t %d records: %.1f MiB, weight %.1f MiB, %d%% of the limit", path, asJSON, n, float64(len(body))/(1<<20), float64(weight)/(1<<20), weight*100/parsedBytes)
				if err != nil {
					t.Error(err)
				}
				if res, err := send(srv, path, "192.0.2.1", testKey, ct, "gzip", gz(body)); err != nil || res.StatusCode != http.StatusOK {
					t.Errorf("%v %v", res, err)
				}
			}
		}
	}
}

// A large batch gets its turn while others keep sending small ones, and so do
// all the large batches of one Collector. With INTAKE_LOAD=1 they wait no longer
// than in production.
func TestLargeBatchesGetTheirTurn(t *testing.T) {
	if raceEnabled {
		t.Skip("large batches take minutes with the race detector")
	}
	small, large := gz(batch(pathLogs42, false, 2500, 20)), gz(batch(pathLogs42, true, 8192, 20))
	for name, tc := range map[string]struct{ small, at, total int }{
		"among small ones": {6, 1, 4},
		"one Collector":    {0, 10, 10},
	} {
		t.Run(name, func(t *testing.T) {
			r, srv := sharingServer(t, readTimeout, func(h *Handler) {
				h.dedup = newDigestSet(0, DedupTTL)
				if os.Getenv("INTAKE_LOAD") == "" {
					h.maxWait = time.Minute
				}
			})
			stop := make(chan struct{})
			var wg sync.WaitGroup
			var passed, refused atomic.Int64
			for i := range tc.small {
				wg.Go(func() {
					for {
						select {
						case <-stop:
							return
						default:
						}
						if res, err := send(srv, pathLogs42, fmt.Sprintf("203.0.113.%d", i%2), testKey, ctProto, "gzip", small); err == nil && res.StatusCode == http.StatusOK {
							passed.Add(1)
						} else {
							refused.Add(1)
						}
					}
				})
			}
			var big sync.WaitGroup
			for range tc.at {
				big.Go(func() {
					for range tc.total / tc.at {
						start := time.Now()
						res, err := send(srv, pathLogs42, "192.0.2.1", testKey, ctJSON, "gzip", large)
						if err != nil || res.StatusCode != http.StatusOK {
							t.Errorf("%v %v after %v", res, err, time.Since(start))
						}
						t.Logf("answered after %v", time.Since(start))
					}
				})
			}
			big.Wait()
			close(stop)
			wg.Wait()
			t.Logf("small batches: %d passed, %d refused", passed.Load(), refused.Load())
			released(t, r.h)
		})
	}
}

// The memory of the whole intake stays within its budgets while senders fill
// all of them. With INTAKE_LOAD=1 the collector runs as in production and the
// highest resident memory of the process is logged.
func TestIntakeMemoryWhenFull(t *testing.T) {
	r, srv := sharingServer(t, readTimeout)
	r.h.sink = nullSpans{}
	r.h.dedup = newDigestSet(0, DedupTTL)
	srv.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 64
	fit := func(s shape, size int) []byte { // as heavy as possible
		for {
			body := s.body(size)
			if _, err := weigh(kindOf(s.path), s.contentType(), body, parsedBytes); err == nil {
				return gz(body)
			}
			size = size * 9 / 10
		}
	}
	type load struct {
		path, ct string
		body     []byte
	}
	var loads []load
	for _, s := range shapes() {
		switch s.name {
		case "traces links", "logs full records", "metrics exponential points", "json traces attributes", "traces unknown fields", "traces resources":
			loads = append(loads, load{s.path, s.contentType(), fit(s, MaxDecompressedBytes)})
		}
	}
	// Little weight, but the largest texts there are.
	text := func(s string) []byte { return bytes.Repeat([]byte(s), MaxDecompressedBytes-200) }
	at := uint64(testNow.UnixNano())
	times := binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint64([]byte{7<<3 | 1}, at), 8<<3|1)[:10]
	times = binary.LittleEndian.AppendUint64(times, at)
	span := msg(2, msg(1, []byte("0123456789abcdef")), msg(2, []byte("01234567")), times, msg(5, text("/")))
	record := msg(2, msg(5, msg(5, msg(1, msg(1, text("<"))))))
	loads = append(loads, load{path42, ctProto, gz(msg(1, msg(2, span)))}, load{pathLogs42, ctProto, gz(msg(1, msg(2, record)))})
	run := func() {
		for i := range 30 { // bodies that stop just before their end
			defer stall(t, srv, path42, fmt.Sprintf("198.51.100.%d", i+1), MaxCompressedBytes-1).Close()
		}
		time.Sleep(200 * time.Millisecond)
		var wg sync.WaitGroup
		var ok, busy, other atomic.Int64
		end := time.Now().Add(6 * time.Second)
		for i := range 24 {
			wg.Go(func() {
				for n := i; time.Now().Before(end); n++ {
					l := loads[n%len(loads)]
					res, err := send(srv, l.path, fmt.Sprintf("203.0.113.%d", i+1), testKey, l.ct, "gzip", l.body)
					switch {
					case err == nil && (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusRequestEntityTooLarge):
						ok.Add(1)
					case err == nil && res.StatusCode == http.StatusServiceUnavailable:
						busy.Add(1)
					default:
						other.Add(1)
						t.Log(l.path, res, err)
					}
				}
			})
		}
		wg.Wait()
		t.Logf("%d answered, %d refused as busy, %d failed", ok.Load(), busy.Load(), other.Load())
	}
	if os.Getenv("INTAKE_LOAD") != "" {
		run()
		status, _ := os.ReadFile("/proc/self/status")
		for line := range strings.Lines(string(status)) {
			if strings.HasPrefix(line, "VmHWM") {
				t.Log(strings.TrimSpace(line))
			}
		}
	} else {
		used := peakMemory(func() any { run(); return nil })
		t.Logf("heap: %d MiB", used>>20)
		if limit := int64(readingBytes + inflatedBytes + parsedBytes); used > limit+limit/8 { // connections
			t.Errorf("%d MiB in use, the budgets are %d MiB", used>>20, limit>>20)
		}
	}
	for name, s := range map[string]interface{ Used() (int64, int64) }{"buffers": r.h.buffers, "decoding": r.h.decoding, "inflated": r.h.inflated, "parsed": r.h.parsed} {
		_, peak := s.Used()
		t.Logf("%s: peak %d (%d MiB)", name, peak, peak>>20)
	}
	released(t, r.h)
}
