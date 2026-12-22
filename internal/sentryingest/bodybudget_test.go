package sentryingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/sites"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// wireEncodings maps the names compress takes to Content-Encoding values.
var wireEncodings = map[string]string{"": "", "gzip": "gzip", "deflate": "deflate", "deflate-raw": "deflate", "br": "br", "zstd": "zstd"}

func encode(t testing.TB, enc string, data []byte) []byte {
	if enc == "" {
		return data
	}
	return compress(t, enc, data)
}

const (
	goodDSN = `{"event_id":"77777777777777777777777777777777","dsn":"https://` + fdKey + `@h/42"}`
	badDSN  = `{"event_id":"77777777777777777777777777777777","dsn":"https://22222222222222222222222222222222@h/42"}`
)

// largeEnvelope is an envelope with one event and an attachment of payload.
func largeEnvelope(header string, payload []byte) []byte {
	head := fmt.Sprintf("%s\n{\"type\":\"event\"}\n{\"message\":\"m\"}\n{\"type\":\"attachment\",\"length\":%d}\n", header, len(payload))
	return append([]byte(head), payload...)
}

func noise(n int) []byte {
	out := make([]byte, n)
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(out)
	return out
}

// countingBody counts what the handler reads of a request body.
type countingBody struct {
	r io.Reader
	n int
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func encodedPost(path, query, enc string, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path+query, body)
	if enc != "" {
		r.Header.Set("Content-Encoding", wireEncodings[enc])
	}
	return r
}

func (e *env) assertReleased(t *testing.T) {
	t.Helper()
	if used := e.h.bodyMem.used.Load(); used != 0 {
		t.Errorf("%d budget bytes still held", used)
	}
	if n := len(e.h.inflight) + len(e.h.keyless) + len(e.h.bodyMem.decoders); n != 0 {
		t.Errorf("%d slots still held", n)
	}
}

func TestUnknownSenderCostsOnlyTheHeader(t *testing.T) {
	zeros := make([]byte, MaxEnvelopeBytes-1024)
	for enc := range wireEncodings {
		for name, header := range map[string]string{"no key": "{}", "bad key": badDSN} {
			t.Run(enc+"/"+name, func(t *testing.T) {
				e := newStubEnv(t)
				wire := encode(t, enc, largeEnvelope(header, zeros))
				body := &countingBody{r: bytes.NewReader(wire)}
				w := e.do(encodedPost(fdPath, "", enc, body))
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d %s", w.Code, w.Body)
				}
				if body.n > firstBuffer {
					t.Errorf("read %d body bytes", body.n)
				}
				prefix := wire[:min(len(wire), firstBuffer)]
				limit := firstBuffer + decoderCost(prefix, wireEncodings[enc]) + MaxHeaderLine + 1
				if peak := e.h.bodyMem.peak.Load(); peak > limit || peak > 13<<20 {
					t.Errorf("peak = %d bytes, limit %d", peak, limit)
				}
				e.assertReleased(t)

				dec, err := newDecoder(prefix, wireEncodings[enc])
				if err != nil {
					t.Fatal(err)
				}
				defer dec.Close()
				out := &countingBody{r: dec}
				if line, err := peekLine(out, MaxHeaderLine); err != nil || string(line) != header {
					t.Errorf("line %q, err %v", line, err)
				}
				if out.n > MaxHeaderLine+1 {
					t.Errorf("decoded %d bytes", out.n)
				}
			})
		}
	}
}

func TestStoreAndSecurityWithoutKeyReadNothing(t *testing.T) {
	e := newStubEnv(t)
	for _, path := range []string{"/api/42/store/", "/api/42/security/"} {
		body := &countingBody{r: strings.NewReader(`{"dsn":"https://` + fdKey + `@h/42"}`)}
		if w := e.do(encodedPost(path, "", "", body)); w.Code != http.StatusUnauthorized || body.n != 0 {
			t.Errorf("%s = %d after %d bytes", path, w.Code, body.n)
		}
	}
	e.assertReleased(t)
}

func TestKeylessEnvelopesAreAccepted(t *testing.T) {
	bodies := map[string][]byte{
		"small": largeEnvelope(goodDSN, []byte("x")),
		// About 1 MiB in every encoding, past the part the header is read from.
		"incompressible": largeEnvelope(goodDSN, noise(1<<20)),
		"compressible":   largeEnvelope(goodDSN, bytes.Repeat([]byte("log line\n"), 2_200_000)),
	}
	for enc := range wireEncodings {
		for name, plain := range bodies {
			if enc == "" && len(plain) > MaxUnauthenticatedBytes {
				continue
			}
			t.Run(enc+"/"+name, func(t *testing.T) {
				e := newStubEnv(t)
				w := e.do(encodedPost(fdPath, "", enc, bytes.NewReader(encode(t, enc, plain))))
				if w.Code != 200 || e.queued() != 1 {
					t.Fatalf("status = %d %s", w.Code, w.Body)
				}
				e.assertReleased(t)
			})
		}
	}
}

func TestKeylessHeaderLine(t *testing.T) {
	pad := func(n int) string { // a valid header line of n bytes
		return goodDSN[:len(goodDSN)-1] + strings.Repeat(" ", n-len(goodDSN)) + "}"
	}
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"no newline":             {goodDSN, 200},
		"no newline, bad key":    {badDSN, 401},
		"no newline, no key":     {"{}", 401},
		"no newline, not JSON":   {"hello", 400},
		"empty":                  {"", 400},
		"carriage return":        {goodDSN + "\r\n", 200},
		"at the limit":           {pad(MaxHeaderLine) + "\n", 200},
		"at the limit, no line":  {pad(MaxHeaderLine), 200},
		"over the limit":         {pad(MaxHeaderLine+1) + "\n", 413},
		"over the limit, no end": {strings.Repeat("a", 1<<20), 413},
		"incompressible, no end": {strings.ReplaceAll(string(noise(1<<20)), "\n", " "), 413},
	} {
		for enc := range wireEncodings {
			t.Run(name+"/"+enc, func(t *testing.T) {
				e := newStubEnv(t)
				if w := e.do(encodedPost(fdPath, "", enc, bytes.NewReader(encode(t, enc, []byte(c.body))))); w.Code != c.want {
					t.Errorf("status = %d %s, want %d", w.Code, w.Body, c.want)
				}
				e.assertReleased(t)
			})
		}
	}
	// With the key in the query the line may be longer.
	e := newStubEnv(t)
	if w := e.do(post(fdPath, fdQuery, pad(MaxHeaderLine+1)+"\n", nil)); w.Code != 200 {
		t.Errorf("keyed long header = %d", w.Code)
	}
}

func TestDefaultBudgetAdmitsTheLargestEnvelope(t *testing.T) {
	plain := largeEnvelope(goodDSN, noise(MaxEnvelopeBytes-64<<10))
	for enc := range wireEncodings {
		wire := encode(t, enc, plain)
		if enc == "zstd" { // the widest window that is accepted
			var buf bytes.Buffer
			zw, err := zstd.NewWriter(&buf, zstd.WithWindowSize(zstdMaxWindow))
			if err != nil {
				t.Fatal(err)
			}
			_, _ = zw.Write(plain)
			_ = zw.Close()
			wire = buf.Bytes()
		}
		e := newStubEnv(t)
		if w := e.do(encodedPost(fdPath, fdQuery, enc, bytes.NewReader(wire))); w.Code != 200 {
			t.Errorf("%q = %d %s", enc, w.Code, w.Body)
		}
		t.Logf("%q: peak %.1f MiB", enc, float64(e.h.bodyMem.peak.Load())/(1<<20))
		e.assertReleased(t)
	}
}

func assertBusy(t *testing.T, e *env, w *httptest.ResponseRecorder, n uint64) {
	t.Helper()
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" || w.Header().Get("X-Sentry-Error") == "" {
		t.Errorf("status = %d %v", w.Code, w.Header())
	}
	if got := e.h.Stats().Snapshot()["body_budget_full"]; got != n {
		t.Errorf("body_budget_full = %d, want %d", got, n)
	}
}

func TestBodyBudgetExhausted(t *testing.T) {
	large := largeEnvelope(goodDSN, bytes.Repeat([]byte("a"), 4<<20))
	for enc := range wireEncodings {
		t.Run(enc, func(t *testing.T) {
			wire := encode(t, enc, large)
			e := newStubEnv(t)
			e.h.bodyMem = newBodyBudget(3 << 20) // fails while the body grows
			assertBusy(t, e, e.do(encodedPost(fdPath, fdQuery, enc, bytes.NewReader(wire))), 1)
			e.assertReleased(t)
			e.h.bodyMem = newBodyBudget(firstBuffer) // no room to decode the header
			assertBusy(t, e, e.do(encodedPost(fdPath, "", enc, bytes.NewReader(wire))), 2)
			e.assertReleased(t)
			e.h.bodyMem = newBodyBudget(firstBuffer - 1) // no room to read
			assertBusy(t, e, e.do(encodedPost(fdPath, "", enc, bytes.NewReader(wire))), 3)
			e.assertReleased(t)
			e.h.bodyMem = newBodyBudget(DefaultBodyBudget)
			if w := e.do(encodedPost(fdPath, fdQuery, enc, bytes.NewReader(wire))); w.Code != 200 {
				t.Errorf("with room again = %d", w.Code)
			}
			e.assertReleased(t)
		})
	}
}

func TestBodyBudgetIsSharedAndReturned(t *testing.T) {
	e := newStubEnv(t)
	e.h.bodyMem = newBodyBudget(firstBuffer + firstBuffer/2)
	held := &blockingBody{started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan int)
	go func() { done <- e.do(httptest.NewRequest(http.MethodPost, fdPath+fdQuery, held)).Code }()
	<-held.started
	assertBusy(t, e, e.do(post(fdPath, fdQuery, simpleEnvelope, nil)), 1)
	close(held.release)
	<-done
	e.assertReleased(t)
	if w := e.do(post(fdPath, fdQuery, simpleEnvelope, nil)); w.Code != 200 {
		t.Errorf("after release = %d", w.Code)
	}
}

func TestMinidumpUsesTheBodyBudget(t *testing.T) {
	body, ct := multipartBody(t, formPart{"upload_file_minidump", "x.dmp", append(appDump(), make([]byte, 1<<20)...)})
	upload := func() *http.Request {
		return post("/api/42/minidump/", fdQuery, body.String(), map[string]string{"Content-Type": ct})
	}
	e := dumpEnv(t)
	for i, limit := range []int64{firstBuffer - 1, 1 << 20, 3 << 20} { // reading, growing, copying the dump
		e.h.bodyMem = newBodyBudget(limit)
		assertBusy(t, e, e.do(upload()), uint64(i+1))
		e.assertReleased(t)
	}
	e.h.bodyMem = newBodyBudget(DefaultBodyBudget)
	if w := e.do(upload()); w.Code != 200 {
		t.Fatalf("status = %d %s", w.Code, w.Body)
	}
	e.assertReleased(t)
}

type failingBody struct {
	r   io.Reader
	err error
}

func (f failingBody) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		err = f.err
	}
	return n, err
}

func TestBodyBudgetReturnedOnEveryExit(t *testing.T) {
	event := string(largeEnvelope(goodDSN, []byte("x")))
	key := sites.DSNKey{PublicKey: fdKey, AllowedOrigins: []string{"https://app.example.test"}}
	reset := errors.New("connection reset")
	for name, c := range map[string]struct {
		req   *http.Request
		setup func(*env)
		want  int
	}{
		"accepted":           {req: post(fdPath, fdQuery, event, nil), want: 200},
		"accepted, keyless":  {req: post(fdPath, "", event, nil), want: 200},
		"bad items":          {req: post(fdPath, fdQuery, "{}\nnope\n", nil), want: 400},
		"bad items, keyless": {req: post(fdPath, "", goodDSN+"\nnope\n", nil), want: 400},
		"second key":         {req: post(fdPath, fdQuery, badDSN+"\n", nil), want: 401},
		"bad gzip":           {req: post(fdPath, fdQuery, event, map[string]string{"Content-Encoding": "gzip"}), want: 400},
		"unknown encoding":   {req: post(fdPath, "", event, map[string]string{"Content-Encoding": "compress"}), want: 400},
		"too large":          {req: post(fdPath, "", goodDSN+"\n"+strings.Repeat("a", 3<<20), nil), want: 413},
		"origin":             {req: post(fdPath, fdQuery, event, map[string]string{"Origin": "https://other.example.test"}), want: 403},
		"spike": {req: post(fdPath, fdQuery, "{}\n{\"type\":\"event\"}\n{}\n{\"type\":\"event\"}\n{}\n", nil),
			setup: func(e *env) { e.h.WithSpikeLimit(1) }, want: 429},
		"disconnect":          {req: httptest.NewRequest(http.MethodPost, fdPath+fdQuery, failingBody{strings.NewReader(event), reset}), want: 400},
		"disconnect, keyless": {req: httptest.NewRequest(http.MethodPost, fdPath, failingBody{strings.NewReader(event), reset}), want: 400},
		"disconnect later": {req: httptest.NewRequest(http.MethodPost, fdPath,
			failingBody{bytes.NewReader(largeEnvelope(goodDSN, make([]byte, 1<<20))), reset}), want: 400},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStubEnv(t, key)
			if c.setup != nil {
				c.setup(e)
			}
			if w := e.do(c.req); w.Code != c.want {
				t.Errorf("status = %d %s, want %d", w.Code, w.Body, c.want)
			}
			if e.h.bodyMem.peak.Load() == 0 {
				t.Error("the request reserved nothing")
			}
			e.assertReleased(t)
		})
	}
	for name, setup := range map[string]func(*env) *http.Request{
		"panic while processing": func(e *env) *http.Request {
			e.h.WithNormaliser(func([]byte, EventContext, sites.Site, time.Time) (appingest.Event, appingest.Body, error) {
				panic("boom")
			})
			return post(fdPath, "", event, nil)
		},
		"panic while reading": func(*env) *http.Request {
			return httptest.NewRequest(http.MethodPost, fdPath, panickingBody{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStubEnv(t)
			req := setup(e)
			func() {
				defer func() {
					if recover() == nil {
						t.Error("no panic")
					}
				}()
				e.do(req)
			}()
			e.assertReleased(t)
		})
	}
}

type panickingBody struct{}

func (panickingBody) Read([]byte) (int, error) { panic("boom") }

func TestBodyBudgetUnderConcurrency(t *testing.T) {
	const limit = 12 << 20
	e := newStubEnv(t)
	e.h.WithSpikeLimit(1_000_000)
	e.h.bodyMem = newBodyBudget(limit)
	plain := largeEnvelope(goodDSN, bytes.Repeat([]byte("a"), 3<<20))
	var requests []func() *http.Request
	for enc := range wireEncodings {
		wire := encode(t, enc, plain)
		requests = append(requests, func() *http.Request { return encodedPost(fdPath, fdQuery, enc, bytes.NewReader(wire)) })
		if enc != "" {
			requests = append(requests, func() *http.Request { return encodedPost(fdPath, "", enc, bytes.NewReader(wire)) })
		}
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for j := range 12 {
				if w := e.do(requests[(i+j)%len(requests)]()); w.Code != 200 && w.Code != 503 {
					t.Errorf("status = %d %s", w.Code, w.Body)
				}
			}
		})
	}
	wg.Wait()
	if peak := e.h.bodyMem.peak.Load(); peak > limit {
		t.Errorf("peak = %d over the limit", peak)
	}
	e.assertReleased(t)
}

func TestLeaseReturnsOnce(t *testing.T) {
	b := newBodyBudget(100)
	l := b.lease()
	if err := l.reserve(60); err != nil {
		t.Fatal(err)
	}
	if err := l.reserve(41); !errors.Is(err, errBodyBudget) || b.used.Load() != 60 {
		t.Fatalf("err %v used %d", err, b.used.Load())
	}
	other := b.lease()
	_ = other.reserve(30)
	l.release(1000) // more than it holds
	l.close()
	l.close()
	if b.used.Load() != 30 {
		t.Fatalf("used = %d", b.used.Load())
	}
	other.close()
	if b.used.Load() != 0 || b.peak.Load() != 90 {
		t.Fatalf("used = %d peak = %d", b.used.Load(), b.peak.Load())
	}
}

func TestReadGrowing(t *testing.T) {
	const max = 3 << 20
	src := noise(max + 1)
	for _, n := range []int{0, 1, firstBuffer - 1, firstBuffer, firstBuffer + 1, max / 2, max/2 + 1, max} {
		b := newBodyBudget(max*3/2 + 1)
		l := b.lease()
		out, err := readGrowing(bytes.NewReader(src[:n]), nil, max, l)
		if err != nil || !bytes.Equal(out, src[:n]) || l.held != int64(cap(out)) {
			t.Errorf("%d bytes: err %v len %d cap %d held %d", n, err, len(out), cap(out), l.held)
		}
	}
	if _, err := readGrowing(bytes.NewReader(src), nil, max, nil); !errors.Is(err, ErrTooLarge) {
		t.Errorf("max+1: %v", err)
	}
}

func TestBrotliWindow(t *testing.T) {
	for bits := 10; bits <= 24; bits++ {
		var buf bytes.Buffer
		w := brotli.NewWriterOptions(&buf, brotli.WriterOptions{Quality: 5, LGWin: bits})
		_, _ = w.Write([]byte("window"))
		_ = w.Close()
		if got := brotliWindow(buf.Bytes()); got != 1<<bits {
			t.Errorf("window of %d bits = %d", bits, got)
		}
	}
}

func TestZstdWindow(t *testing.T) {
	frame := func(size, window int, stream bool) []byte {
		var buf bytes.Buffer
		w, err := zstd.NewWriter(&buf, zstd.WithWindowSize(window), zstd.WithEncoderCRC(size%2 == 0))
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		data := append(noise(size/2), make([]byte, size-size/2)...)
		if !stream {
			return w.EncodeAll(data, nil)
		}
		_, _ = w.Write(data[:size/3])
		_ = w.Flush()
		_, _ = w.Write(data[size/3:])
		_ = w.Close()
		return buf.Bytes()
	}
	skippable := []byte{0x50, 0x2a, 0x4d, 0x18, 3, 0, 0, 0, 1, 2, 3}
	// Later frames may declare larger windows than the first.
	wire := bytes.Join([][]byte{frame(5000, 1<<20, false), skippable, frame(300_001, 1<<17, true), frame(5<<20, 8<<20, true)}, nil)
	if got, end := scanZstd(wire); got != 8<<20 || end != len(frame(5000, 1<<20, false)) {
		t.Errorf("window = %d, first frame ends at %d", got, end)
	}
	out, err := decodeBody(bodyRequest("zstd", wire), MaxEnvelopeBytes)
	if want := 5000 + 300_001 + 5<<20; err != nil || len(out) != want {
		t.Errorf("decoded %d bytes, want %d: %v", len(out), want, err)
	}
	if got, end := scanZstd([]byte("not zstd")); got != 0 || end != 8 {
		t.Errorf("no frame = %d, %d", got, end)
	}
	if _, err := decodeBody(bodyRequest("zstd", frame(1<<20, 16<<20, true)), MaxEnvelopeBytes); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a window over the cap: %v", err)
	}
}

// capResolver records the capacity of the dump it is given.
type capResolver chan int

func (capResolver) Wants(b appingest.Body) bool { return len(b.Minidump) > 0 }
func (r capResolver) Resolve(_ context.Context, _ appingest.Event, b *appingest.Body, _ *Symbolicator) (int, int) {
	r <- cap(b.Minidump)
	return 0, 0
}

func TestQueuedPartsDoNotKeepTheBody(t *testing.T) {
	caps := make(capResolver, 1)
	e := dumpEnv(t, func(c *SymbolicatorConfig) { c.Resolvers = []Resolver{caps} })
	body := envelopeWithDump(fmt.Sprintf("%032d", 9), appDump()) + "{\"type\":\"attachment\",\"length\":2097152}\n" + strings.Repeat("a", 2<<20)
	if w := e.do(post(fdPath, fdQuery, body, nil)); w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	select {
	case got := <-caps:
		if got != len(appDump()) {
			t.Errorf("the queued dump keeps %d bytes, its size is %d", got, len(appDump()))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no dump reached the resolver")
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	raw := append(png, make([]byte, 1<<20)...)
	prep := e.h.prepareAttachments([]Item{{Type: "event"}, {Type: "attachment", Filename: "a.png", ContentType: "image/png", Payload: raw[:len(png)]}})
	if len(prep.Files) != 1 || !bytes.Equal(prep.Files[0].Data, png) || cap(prep.Files[0].Data) != len(png) {
		t.Errorf("files = %+v", prep.Files)
	}
}
