package sentryingest

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// allocated returns every byte f allocates, collected or not. It bounds the
// live memory from above and does not depend on when the collector runs.
func allocated(f func()) int64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return int64(after.TotalAlloc - before.TotalAlloc)
}

// emptyFrame is a zstd frame with the given window descriptor and one empty
// raw block.
func emptyFrame(window byte) []byte { return []byte{0x28, 0xb5, 0x2f, 0xfd, 0, window, 1, 0, 0} }

// growingFrames declares every window from 1 KiB up to the given descriptor.
func growingFrames(last byte) []byte {
	var out []byte
	for w := 0; w <= int(last); w++ {
		out = append(out, emptyFrame(byte(w))...)
	}
	return out
}

func zstdStream(t testing.TB, window int, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf, zstd.WithWindowSize(window), zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	for part := range slices.Chunk(data, 100_000) {
		_, _ = w.Write(part)
		_ = w.Flush()
	}
	_ = w.Close()
	return buf.Bytes()
}

func brotliStream(bits, chunk int, data []byte) []byte {
	var buf bytes.Buffer
	w := brotli.NewWriterOptions(&buf, brotli.WriterOptions{Quality: 5, LGWin: bits})
	for part := range slices.Chunk(data, chunk) {
		_, _ = w.Write(part)
		_ = w.Flush()
	}
	_ = w.Close()
	return buf.Bytes()
}

func gzipMembers(n int) []byte {
	var buf bytes.Buffer
	for range n {
		_ = gzip.NewWriter(&buf).Close()
	}
	return buf.Bytes()
}

// textAndNoise mixes literals and matches, so decoders use all their tables.
func textAndNoise(n int) []byte {
	return append(noise(n/4), bytes.Repeat([]byte("2026-12-22 level=info msg=\"request done\"\n"), n*3/4/41)...)
}

type decoderInput struct {
	name, encoding string
	raw            []byte
}

var decoderInputsOnce sync.Once
var decoderInputList []decoderInput

func decoderInputs(t testing.TB) []decoderInput {
	decoderInputsOnce.Do(func() { decoderInputList = makeDecoderInputs(t) })
	return decoderInputList
}

func makeDecoderInputs(t testing.TB) []decoderInput {
	mixed := textAndNoise(12 << 20)
	in := []decoderInput{
		{"growing windows", "zstd", growingFrames(15 << 3)},
		{"30 then 32 MiB windows", "zstd", append(emptyFrame(14<<3|7), emptyFrame(15<<3)...)},
		{"4 then 8 MiB windows", "zstd", append(emptyFrame(12<<3), emptyFrame(13<<3)...)},
		{"growing up to 8 MiB", "zstd", growingFrames(13 << 3)},
		{"many empty frames", "zstd", bytes.Repeat(emptyFrame(13<<3), 20_000)},
		{"frames with data", "zstd", bytes.Join([][]byte{zstdStream(t, 1<<17, mixed[:3<<20]), zstdStream(t, 1<<21, mixed), zstdStream(t, 8<<20, mixed)}, nil)},
		{"many members", "gzip", gzipMembers(5000)},
		{"data", "gzip", compress(t, "gzip", mixed)},
		{"data", "deflate", compress(t, "deflate", mixed)},
	}
	for w := range 8 { // around the point where the decoder changes how it sizes its history
		in = append(in, decoderInput{"window of 1 MiB and more", "zstd", emptyFrame(byte(10<<3 | w))}, decoderInput{"window of 2 MiB and more", "zstd", emptyFrame(byte(11<<3 | w))})
	}
	for _, bits := range []int{16, 22, 24} {
		in = append(in, decoderInput{"one write", "br", brotliStream(bits, len(mixed), mixed)}, decoderInput{"many flushes", "br", brotliStream(bits, 50_000, mixed)})
	}
	return in
}

func TestDecoderAllocatesNoMoreThanItsCharge(t *testing.T) {
	out := make([]byte, 32<<10)
	for _, in := range decoderInputs(t) {
		for warm := range 2 { // the first run also fills the decoders' global tables
			var err error
			got := allocated(func() {
				var r io.ReadCloser
				if r, err = newDecoder(in.raw, in.encoding); err != nil {
					return
				}
				defer r.Close()
				for err == nil {
					_, err = r.Read(out)
				}
			})
			if charge := decoderCost(in.raw, in.encoding); warm == 1 && got > charge {
				t.Errorf("%s, %s: allocated %d KiB, charged %d KiB (%v)", in.encoding, in.name, got>>10, charge>>10, err)
			}
		}
	}
}

func TestKeylessHeaderAllocatesLittle(t *testing.T) {
	const limit = 24 << 20
	for _, in := range decoderInputs(t) {
		e := newStubEnv(t)
		var w *httptest.ResponseRecorder
		got := allocated(func() { w = e.do(encodedPost(fdPath, "", in.encoding, bytes.NewReader(in.raw))) })
		if w.Code == 200 || w.Code == 503 {
			t.Errorf("%s, %s: status %d", in.encoding, in.name, w.Code)
		}
		if got > limit {
			t.Errorf("%s, %s: allocated %d MiB", in.encoding, in.name, got>>20)
		}
	}
}

// TestKeyedSendersKeepWorkingNextToKeylessOnes runs more keyless requests than
// there are slots: some stalled in the body, the rest costly to look into.
func TestKeyedSendersKeepWorkingNextToKeylessOnes(t *testing.T) {
	e := newStubEnv(t)
	e.h.WithSpikeLimit(1_000_000)
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 100}}
	send := func(query, enc string, body io.Reader) int {
		r, _ := http.NewRequest(http.MethodPost, srv.URL+fdPath+query, body)
		if enc != "" {
			r.Header.Set("Content-Encoding", enc)
		}
		resp, err := client.Do(r)
		if err != nil {
			return 0
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var keyless atomic.Int64
	for range DefaultMaxInflight / 2 { // leaves slots for the costly ones
		pr, pw := io.Pipe()
		wg.Go(func() { send("", "", pr) })
		wg.Go(func() { <-stop; pw.Close() })
	}
	costly := [][2]string{
		{"zstd", string(growingFrames(15 << 3))},
		{"zstd", string(emptyFrame(13 << 3))},
		{"br", string(brotliStream(23, 16<<20, make([]byte, 16<<20)))},
	}
	for i := range DefaultMaxInflight {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					c := costly[i%len(costly)]
					send("", c[0], bytes.NewReader([]byte(c[1])))
					keyless.Add(1)
				}
			}
		})
	}
	time.Sleep(200 * time.Millisecond)
	bodies := map[string][]byte{}
	for _, enc := range []string{"", "gzip", "br", "zstd"} {
		bodies[enc] = encode(t, enc, largeEnvelope(goodDSN, textAndNoise(4<<10)))
	}
	codes := map[int]int{}
	for range 50 {
		for enc, body := range bodies {
			codes[send(fdQuery, enc, bytes.NewReader(body))]++
		}
		e.queued()
	}
	close(stop)
	wg.Wait()
	if len(codes) != 1 || codes[200] == 0 {
		t.Errorf("keyed requests: %v, next to %d keyless ones", codes, keyless.Load())
	}
	t.Logf("keyed %v, keyless %d, peak reserved %d MiB", codes, keyless.Load(), e.h.bodyMem.peak.Load()>>20)
	e.assertReleased(t)
}

// TestSmallBodiesDoNotRunOutOfBudget sends small bodies with the default
// windows of common encoders, as many at once as there are slots.
func TestSmallBodiesDoNotRunOutOfBudget(t *testing.T) {
	e := newStubEnv(t)
	e.h.WithSpikeLimit(1_000_000)
	small := largeEnvelope(goodDSN, textAndNoise(6<<10))
	wires := map[string][]byte{"zstd": zstdStream(t, 8<<20, small), "br": brotliStream(22, 1<<20, small)}
	var refused atomic.Int64
	var wg sync.WaitGroup
	for i := range DefaultMaxInflight {
		enc := []string{"zstd", "br"}[i%2]
		wg.Go(func() {
			for range 20 {
				if w := e.do(encodedPost(fdPath, fdQuery, enc, bytes.NewReader(wires[enc]))); w.Code != 200 && w.Header().Get("X-Sentry-Error") != "ingest queue full" {
					refused.Add(1)
				}
			}
		})
	}
	wg.Wait()
	if refused.Load() != 0 {
		t.Errorf("%d requests refused: %v", refused.Load(), e.h.Stats().Snapshot())
	}
	e.assertReleased(t)
}

func TestKeylessZstdFramesAndWindows(t *testing.T) {
	body := largeEnvelope(goodDSN, []byte("x"))
	skippable := []byte{0x50, 0x2a, 0x4d, 0x18, 3, 0, 0, 0, 1, 2, 3}
	split := append(zstdStream(t, 1<<20, body[:20]), zstdStream(t, 1<<20, body[20:])...)
	for name, c := range map[string]struct {
		enc            string
		raw            []byte
		keyless, keyed int
	}{
		"skippable frame first":       {"zstd", append(skippable, zstdStream(t, 1<<20, body)...), 200, 200},
		"items in a second frame":     {"zstd", append(zstdStream(t, 1<<20, body[:len(goodDSN)+1]), zstdStream(t, 8<<20, body[len(goodDSN)+1:])...), 200, 200},
		"header split between frames": {"zstd", split, 413, 200},
		"8 MiB zstd window":           {"zstd", zstdStream(t, 8<<20, body), 200, 200},
		"16 MiB zstd window":          {"zstd", zstdStream(t, 16<<20, body), 413, 413},
		"8 MiB br window":             {"br", brotliStream(23, 1<<20, body), 200, 200},
		"16 MiB br window":            {"br", brotliStream(24, 1<<20, body), 413, 200},
	} {
		for query, want := range map[string]int{"": c.keyless, fdQuery: c.keyed} {
			e := newStubEnv(t)
			if w := e.do(encodedPost(fdPath, query, c.enc, bytes.NewReader(c.raw))); w.Code != want {
				t.Errorf("%s, query %q: status %d %s, want %d", name, query, w.Code, w.Body, want)
			}
			e.assertReleased(t)
		}
	}
}

func TestAttachmentCopiesAreReserved(t *testing.T) {
	e := newStubEnv(t)
	lease := e.h.bodyMem.lease()
	items := []Item{{Type: "event"}}
	for range 7 {
		items = append(items, Item{Type: "attachment", Payload: make([]byte, 1<<20)})
	}
	if err := e.h.detachParts(items, lease); err != nil || lease.held != 5<<20 {
		t.Errorf("held %d, err %v", lease.held, err)
	}
	lease.close()
	e.h.bodyMem = newBodyBudget(1 << 20)
	if err := e.h.detachParts(items, e.h.bodyMem.lease()); err != errBodyBudget {
		t.Errorf("err = %v", err)
	}
}

// heldBody sends data, then keeps the request open until release is closed.
type heldBody struct {
	data    io.Reader
	release chan struct{}
}

func (b heldBody) Read(p []byte) (int, error) {
	n, err := b.data.Read(p)
	if err == io.EOF {
		<-b.release
	}
	return n, err
}

// waitFor polls until done reports true.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func TestBurstOfKeylessEnvelopes(t *testing.T) {
	for _, c := range []struct{ setting, want int }{{0, DefaultMaxInflight}, {1, 1}, {8, 8}, {40, 40}, {1000, maxKeylessInflight}} {
		e := newStubEnv(t)
		if c.setting > 0 {
			e.h.WithMaxInflight(c.setting)
		}
		wire := compress(t, "gzip", largeEnvelope(goodDSN, []byte("x")))
		release := make(chan struct{})
		codes := make(chan int, c.want)
		for range c.want {
			go func() { codes <- e.do(encodedPost(fdPath, "", "gzip", heldBody{bytes.NewReader(wire), release})).Code }()
		}
		held := func() bool { return len(e.h.keyless) == c.want || len(codes) > 0 }
		waitFor(t, "all requests to be in flight", held)
		if w := e.do(encodedPost(fdPath, "", "gzip", bytes.NewReader(wire))); w.Code != 503 {
			t.Errorf("setting %d: one more keyless request = %d", c.setting, w.Code)
		}
		if w := e.do(encodedPost(fdPath, fdQuery, "gzip", bytes.NewReader(wire))); w.Code != 200 {
			t.Errorf("setting %d: keyed request = %d", c.setting, w.Code)
		}
		close(release)
		for range c.want {
			if code := <-codes; code != 200 {
				t.Errorf("setting %d: status %d", c.setting, code)
			}
		}
		e.assertReleased(t)
	}
}

// TestMemoryBeforeTheKeyIsKnown fills every keyless slot with a full first
// buffer and the most expensive decoder that is allowed.
func TestMemoryBeforeTheKeyIsKnown(t *testing.T) {
	wire := brotliStream(23, 1<<20, append([]byte("{}\n"), noise(1<<20)...))
	for setting, limit := range map[int]int64{DefaultMaxInflight: 29 << 20, 1000: 37 << 20} {
		e := newStubEnv(t)
		e.h.WithMaxInflight(setting)
		n := cap(e.h.keyless)
		codes := make(chan int, n)
		e.h.peek.Lock()
		for range n {
			go func() { codes <- e.do(encodedPost(fdPath, "", "br", bytes.NewReader(wire))).Code }()
		}
		waitFor(t, "all first buffers", func() bool { return e.h.bodyMem.used.Load() == int64(n)*firstBuffer })
		e.h.peek.Unlock()
		for range n {
			if code := <-codes; code != http.StatusUnauthorized {
				t.Errorf("status = %d", code)
			}
		}
		if peak := e.h.bodyMem.peak.Load(); peak > limit {
			t.Errorf("%d senders reserved %d KiB", n, peak>>10)
		} else {
			t.Logf("%d senders reserved %.1f MiB", n, float64(peak)/(1<<20))
		}
		e.assertReleased(t)
	}
}

func TestRepeatedMinidumpEventParts(t *testing.T) {
	event := func(release string, size int) []byte {
		return []byte(`{"release":"` + release + `","pad":"` + string(bytes.Repeat([]byte("a"), size)) + `"}`)
	}
	repeat := func(n int, part []byte) (out []formPart) {
		for range n {
			out = append(out, formPart{"sentry", "", part})
		}
		return out
	}
	first := repeat(1, event("first", 10))
	for name, events := range map[string][]formPart{
		"small":                   append(first, repeat(97, event("later", 10))...),
		"over the first buffer":   append(repeat(1, event("first", 300<<10)), repeat(30, event("later", 300<<10))...),
		"after too large ones":    append(repeat(10, event("large", MaxEventBytes)), first...),
		"after ones that are not": append(repeat(90, []byte("{nope")), first...),
	} {
		parts := append([]formPart{{"upload_file_minidump", "x.dmp", appDump()}}, events...)
		body, ct := multipartBody(t, parts...)
		_, boundary, _ := bytes.Cut([]byte(ct), []byte("boundary="))
		b := newBodyBudget(DefaultBodyBudget)
		lease := b.lease()
		form, err := readMinidumpForm(body.Bytes(), string(boundary), lease)
		if err != nil || !bytes.Contains(form.sentry, []byte(`"first"`)) {
			t.Errorf("%s: err %v, event %.40s", name, err, form.sentry)
		}
		if want := int64(cap(form.file) + cap(form.sentry)); lease.held != want {
			t.Errorf("%s: %d parts hold %d KiB, want %d", name, len(parts), lease.held>>10, want>>10)
		}
		if peak := b.peak.Load(); peak > 2<<20 {
			t.Errorf("%s: %d parts reserved %d KiB", name, len(parts), peak>>10)
		}
		lease.close()
	}
}
