package otlpingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/obsmetrics"
)

type shape struct {
	name string
	path string
	json bool
	text bool                      // one long text; the units take no comma
	unit []byte                    // repeated until the body has the wanted size
	wrap func(units []byte) []byte // puts the units into a request
}

func (s shape) body(size int) []byte {
	unit := s.unit
	comma := s.json && !s.text
	if comma {
		unit = append(bytes.Clone(unit), ',')
	}
	units := bytes.Repeat(unit, size/len(unit))
	if comma {
		units = units[:len(units)-1]
	}
	return s.wrap(units)
}

func (s shape) contentType() string {
	if s.json {
		return ctJSON
	}
	return ctProto
}

// shapes are bodies whose parsed form is large for their size: small elements
// of every kind, repeated.
func shapes() []shape {
	var out []shape
	in := func(nums ...int) func([]byte) []byte {
		return func(b []byte) []byte {
			for i := len(nums) - 1; i >= 0; i-- {
				b = msg(nums[i], b)
			}
			return b
		}
	}
	proto := func(name, path string, unit []byte, nums ...int) {
		out = append(out, shape{name: name, path: path, unit: unit, wrap: in(nums...)})
	}
	js := func(name, path, before, unit, after string) {
		out = append(out, shape{name: "json " + name, path: path, json: true, unit: []byte(unit), wrap: func(u []byte) []byte {
			return append(append([]byte(before), u...), after...)
		}})
	}
	nested := func(depth int) []byte { // arrays in arrays
		var v []byte
		for range depth {
			v = msg(5, msg(1, v))
		}
		return v
	}
	attr := msg(1, msg(1, []byte("k")), msg(2, msg(1, []byte("v"))))[2:]
	pick := func(signal string, path string) {
		proto(signal+" resources", path, msg(1))
		proto(signal+" resources with a scope", path, msg(1, msg(2)))
		proto(signal+" scopes", path, msg(2), 1)
		proto(signal+" records", path, msg(2), 1, 2)
		proto(signal+" records, one per scope", path, msg(2, msg(2)), 1)
		proto(signal+" resource attributes", path, msg(1, attr), 1, 1)
		proto(signal+" empty resource attributes", path, msg(1), 1, 1)
		proto(signal+" scope attributes", path, msg(3), 1, 2, 1)
		proto(signal+" schema URLs", path, msg(3, []byte("u")), 1)
		proto(signal+" unknown fields", path, []byte{0x78, 1}, 1, 2)
	}
	pick("traces", path42)
	pick("logs", pathLogs42)
	pick("metrics", pathMetrics42)
	id := append(msg(1, bytes.Repeat([]byte{1}, 16)), msg(2, bytes.Repeat([]byte{1}, 8))...)
	ts := binary.LittleEndian.AppendUint64([]byte{7<<3 | 1}, uint64(testNow.UnixNano()))
	ts = binary.LittleEndian.AppendUint64(append(ts, 8<<3|1), uint64(testNow.UnixNano()))
	proto("traces valid spans", path42, msg(2, id, ts), 1, 2)
	proto("traces attributes", path42, msg(9, attr), 1, 2, 2)
	proto("traces events", path42, msg(11), 1, 2, 2)
	proto("traces links", path42, msg(13), 1, 2, 2)
	proto("traces status", path42, msg(15), 1, 2, 2)
	proto("traces event attributes", path42, msg(3), 1, 2, 2, 11)
	proto("traces array values", path42, msg(1), 1, 2, 2, 9, 2, 5)
	proto("traces nested values", path42, msg(9, msg(2, nested(45))), 1, 2, 2)
	proto("logs attributes", pathLogs42, msg(6, attr), 1, 2, 2)
	proto("logs array body", pathLogs42, msg(1, msg(1)), 1, 2, 2, 5, 5)
	proto("logs map body", pathLogs42, msg(1, msg(2, msg(1, []byte("v")))), 1, 2, 2, 5, 6)
	proto("logs nested bodies", pathLogs42, msg(2, msg(5, nested(45))), 1, 2)
	val := binary.LittleEndian.AppendUint64([]byte{4<<3 | 1}, 1)
	proto("metrics gauge points", pathMetrics42, msg(1), 1, 2, 2, 5)
	proto("metrics valid points", pathMetrics42, msg(2, msg(1, []byte("m")), msg(5, bytes.Repeat(msg(1, val), 100))), 1, 2)
	proto("metrics gauges", pathMetrics42, msg(2, msg(5)), 1, 2)
	proto("metrics point attributes", pathMetrics42, msg(7, attr), 1, 2, 2, 5, 1)
	proto("metrics exemplars", pathMetrics42, msg(5), 1, 2, 2, 5, 1)
	proto("metrics histogram points", pathMetrics42, msg(1), 1, 2, 2, 9)
	proto("metrics histogram bounds", pathMetrics42, append([]byte{7<<3 | 1}, make([]byte, 8)...), 1, 2, 2, 9, 1)
	proto("metrics histogram buckets", pathMetrics42, make([]byte, 8), 1, 2, 2, 9, 1, 6)
	proto("metrics exponential points", pathMetrics42, msg(1), 1, 2, 2, 10)
	proto("metrics exponential points with buckets", pathMetrics42, msg(1, msg(8), msg(9)), 1, 2, 2, 10)
	proto("metrics exponential buckets", pathMetrics42, []byte{1}, 1, 2, 2, 10, 1, 8, 2)
	proto("metrics summary points", pathMetrics42, msg(1), 1, 2, 2, 11)
	proto("metrics summary quantiles", pathMetrics42, msg(6), 1, 2, 2, 11, 1)

	// Records as full as conversion lets them be.
	many := func(num, n int) []byte {
		var b []byte
		for i := range n {
			b = append(b, msg(num, msg(1, fmt.Appendf(nil, "key%d", i)), msg(2, msg(1, []byte("value"))))...)
		}
		return b
	}
	logTS := binary.LittleEndian.AppendUint64([]byte{1<<3 | 1}, uint64(testNow.UnixNano()))
	proto("traces full spans", path42, msg(2, id, ts, msg(5, bytes.Repeat([]byte("n"), 300)), many(9, 128)), 1, 2)
	proto("logs valid records", pathLogs42, msg(2, logTS), 1, 2)
	proto("logs full records", pathLogs42, msg(2, logTS, many(6, 32)), 1, 2)
	proto("logs one record with many attributes", pathLogs42, many(6, 100), 1, 2, 2)
	proto("metrics one point with many attributes", pathMetrics42, many(7, 5000), 1, 2, 2, 5, 1)
	proto("metrics points of one gauge", pathMetrics42, msg(1, val), 1, 2, 2, 5)
	proto("metrics full points", pathMetrics42, msg(2, msg(1, []byte("m")), msg(5, bytes.Repeat(msg(1, val, many(7, 16)), 100))), 1, 2)
	bounds := make([]byte, 0, 8*63)
	for i := range 63 {
		bounds = binary.LittleEndian.AppendUint64(bounds, math.Float64bits(float64(i)))
	}
	point := msg(1, msg(6, make([]byte, 8*64)), msg(7, bounds))
	proto("metrics full histograms", pathMetrics42, msg(2, msg(1, []byte("m")), msg(9, []byte{2 << 3, 1}, bytes.Repeat(point, 10))), 1, 2)

	deep := strings.Repeat(`{"arrayValue":{"values":[`, 60) + strings.Repeat(`]}}`, 60)
	for _, s := range []struct{ signal, path, key, scope, record string }{
		{"traces", path42, "resourceSpans", "scopeSpans", "spans"},
		{"logs", pathLogs42, "resourceLogs", "scopeLogs", "logRecords"},
		{"metrics", pathMetrics42, "resourceMetrics", "scopeMetrics", "metrics"},
	} {
		open := `{"` + s.key + `":[`
		js(s.signal+" resources", s.path, open, `{}`, `]}`)
		js(s.signal+" null resources", s.path, open, `0`, `]}`)
		js(s.signal+" scopes", s.path, open+`{"`+s.scope+`":[`, `{}`, `]}]}`)
		open += `{"` + s.scope + `":[{"` + s.record + `":[`
		js(s.signal+" records", s.path, open, `{}`, `]}]}]}`)
		js(s.signal+" resource attributes", s.path, `{"`+s.key+`":[{"resource":{"attributes":[`, `{"value":{"intValue":1}}`, `]}}]}`)
	}
	span := `{"resourceSpans":[{"scopeSpans":[{"spans":[{`
	js("traces attributes", path42, span+`"attributes":[`, `{}`, `]}]}]}]}`)
	js("traces events", path42, span+`"events":[`, `{}`, `]}]}]}]}`)
	js("traces raw values", path42, span+`"attributes":[`, `{"value":{"arrayValue":[]}}`, `]}]}]}]}`)
	js("traces capitals", path42, strings.ToUpper(span)+`"ATTRIBUTES":[`, `{}`, `]}]}]}]}`)
	log := `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{`
	js("logs attributes", pathLogs42, log+`"attributes":[`, `{"value":{"boolValue":true}}`, `]}]}]}]}`)
	js("logs array body", pathLogs42, log+`"body":{"arrayValue":{"values":[`, `{"boolValue":true}`, `]}}}]}]}]}`)
	js("logs empty array body", pathLogs42, log+`"body":{"arrayValue":{"values":[`, `{}`, `]}}}]}]}]}`)
	js("logs map body", pathLogs42, log+`"body":{"kvlistValue":{"values":[`, `{"value":{"boolValue":true}}`, `]}}}]}]}]}`)
	js("logs nested bodies", pathLogs42, `{"resourceLogs":[{"scopeLogs":[{"logRecords":[`, `{"body":`+deep+`}`, `]}]}]}`)
	metric := `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"m",`
	js("metrics gauges", pathMetrics42, `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[`, `{"gauge":{}}`, `]}]}]}`)
	js("metrics gauge points", pathMetrics42, metric+`"gauge":{"dataPoints":[`, `{}`, `]}}]}]}]}`)
	js("metrics valid points", pathMetrics42, metric+`"gauge":{"dataPoints":[`, `{"asInt":1}`, `]}}]}]}]}`)
	js("metrics histogram points", pathMetrics42, metric+`"histogram":{"dataPoints":[`, `{}`, `]}}]}]}]}`)
	js("metrics histogram buckets", pathMetrics42, metric+`"histogram":{"dataPoints":[{"bucketCounts":[`, `1`, `]}]}}]}]}]}`)
	js("metrics histogram bounds", pathMetrics42, metric+`"histogram":{"dataPoints":[{"explicitBounds":[`, `1`, `]}]}}]}]}]}`)
	js("metrics summary points", pathMetrics42, metric+`"summary":{"dataPoints":[`, `{}`, `]}}]}]}]}`)
	js("metrics exponential points", pathMetrics42, metric+`"exponentialHistogram":{"dataPoints":[`, `{}`, `]}}]}]}]}`)

	// Many small fields and one NUL, for which all of them are looked at again.
	for _, s := range slices.Clone(out) {
		if s.json || !slices.Contains([]string{"traces valid spans", "traces attributes", "traces events", "logs valid records", "logs attributes", "logs map body", "metrics valid points", "metrics point attributes"}, s.name) {
			continue
		}
		wrap := s.wrap
		s.name += " and a NUL"
		s.wrap = func(b []byte) []byte { return append(wrap(b), msg(1, msg(3, []byte{0}))...) } // a schema URL
		out = append(out, s)
	}
	js("traces attributes and a NUL", path42, span+`"name":"\u0000","attributes":[`, `{}`, `]}]}]}]}`)
	js("logs attributes and a NUL", pathLogs42, log+`"severityText":"\u0000","attributes":[`, `{"value":{"boolValue":true}}`, `]}]}]}]}`)

	// Long texts that are split, encoded or decoded.
	n := len(out)
	kv := func(num int, k string, v []byte) []byte { return msg(num, msg(1, []byte(k)), msg(2, v)) }
	for _, unit := range []string{"/", "a ", "<", "\x00", "\x01", "\xff", "x"} {
		text := func(name, path string, field func([]byte) []byte) {
			out = append(out, shape{name: fmt.Sprintf("text %s of %q", name, unit), path: path, unit: []byte(unit), wrap: func(b []byte) []byte { return msg(1, msg(2, msg(2, field(b)))) }})
		}
		valid := bytes.Join([][]byte{id, ts, {6 << 3, 3}}, nil) // a client span
		get := kv(9, "http.method", msg(1, []byte("GET")))
		text("span name", path42, func(b []byte) []byte { return append(bytes.Clone(valid), msg(5, b)...) })
		text("path", path42, func(b []byte) []byte {
			return bytes.Join([][]byte{valid, get, kv(9, "server.address", msg(1, []byte("h"))), kv(9, "url.path", msg(1, b))}, nil)
		})
		text("URL", path42, func(b []byte) []byte {
			return bytes.Join([][]byte{valid, get, kv(9, "url.full", msg(1, append([]byte("http://h/"), b...)))}, nil)
		})
		text("statement", path42, func(b []byte) []byte {
			return bytes.Join([][]byte{valid, kv(9, "db.system", msg(1, []byte("x"))), kv(9, "db.statement", msg(1, b))}, nil)
		})
		text("method", path42, func(b []byte) []byte { return append(bytes.Clone(valid), kv(9, "http.method", msg(1, b))...) })
		text("stack", path42, func(b []byte) []byte {
			return append(bytes.Clone(valid), msg(11, msg(2, []byte("exception")), kv(3, "exception.type", msg(1, []byte("E"))), kv(3, "exception.stacktrace", msg(1, b)))...)
		})
		text("log body", pathLogs42, func(b []byte) []byte { return msg(5, msg(1, b)) })
		text("log bytes", pathLogs42, func(b []byte) []byte { return msg(5, msg(7, b)) })
		text("log array", pathLogs42, func(b []byte) []byte { return msg(5, msg(5, msg(1, msg(1, b)))) })
		text("log map key", pathLogs42, func(b []byte) []byte { return msg(5, msg(6, kv(1, string(b), msg(1, []byte("v"))))) })
		text("log attribute", pathLogs42, func(b []byte) []byte { return kv(6, "k", msg(1, b)) })
		text("log array attribute", pathLogs42, func(b []byte) []byte { return kv(6, "k", msg(5, msg(1, msg(1, b)))) })
		text("log severity", pathLogs42, func(b []byte) []byte { return msg(3, b) })
	}
	text := func(name, path, before, unit, after string) { js("text "+name, path, before, unit, after) }
	text("name", path42, span+`"name":"`+`\u00e9`, `\u00e9`, `"}]}]}]}`)
	text("broken name", path42, span+`"name":"`, "\xff", `"}]}]}]}`)
	text("name of NUL", path42, span+`"name":"`, `\u0000`, `"}]}]}]}`)
	text("long number", path42, span+`"kind":"1`, `1`, `"}]}]}]}`)
	for _, unit := range []string{"k", "\xff", `\n`, `\u00e9`, "é"} {
		text("key of "+unit, path42, `{"`, unit, `":1}`)
	}
	text("one escape in a key", path42, `{"\n`, "k", `":1}`)
	text("bytes", pathLogs42, log+`"body":{"bytesValue":"`, "AAAA", `"}}]}]}]}`)
	for i := range out[n:] {
		out[n+i].text = true
	}
	return out
}

// process does what the handler does with a decompressed body and returns what
// it leaves in memory.
func process(path string, asJSON bool, body []byte) (any, error) {
	switch path {
	case path42:
		req, err := (*Request)(nil), error(nil)
		if asJSON {
			req, err = DecodeJSON(body)
		} else {
			req, err = DecodeProto(body)
		}
		if err != nil {
			return nil, err
		}
		out, errs, _ := Convert(req, testSite(), testNow)
		return []any{req, out, errs}, nil
	case pathLogs42:
		ct := ctProto
		if asJSON {
			ct = ctJSON
		}
		req, err := DecodeLogs(body, ct)
		if err != nil {
			return nil, err
		}
		if CountLogRecords(req) > 10_000 {
			return req, nil
		}
		out, _, _ := NormaliseLogs(req, SiteContext{ID: 42}, testNow)
		return []any{req, out}, nil
	default:
		req, err := (*MetricsRequest)(nil), error(nil)
		if asJSON {
			req, err = DecodeMetricsJSON(body)
		} else {
			req, err = DecodeMetricsProto(body)
		}
		if err != nil {
			return nil, err
		}
		if obsmetrics.CountPoints(req.ResourceMetrics) > obsmetrics.MaxRequestPoints {
			return req, nil
		}
		out, _ := obsmetrics.Normalise(req.ResourceMetrics, 42, testNow, nil)
		return []any{req, out}, nil
	}
}

// exactGC makes peakMemory exact: what is allocated during a collection counts
// as live, unless the program stands still.
const exactGC = "gcstoptheworld=1"

// peakMemory returns the most live heap that f had above what was there before,
// with its result still in use at the end. Every collection, and there are many,
// is a sample of what it found live. That includes what was allocated during the
// collection, so the figure can be too high on a busy machine without exactGC.
func peakMemory(f func() any) int64 {
	defer debug.SetGCPercent(debug.SetGCPercent(5))
	read := func() int64 {
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(s)
		return int64(s[0].Value.Uint64())
	}
	runtime.GC()
	base, stop, done := read(), make(chan struct{}), make(chan int64)
	go func() {
		var peak int64
		for {
			select {
			case <-stop:
				done <- peak
				return
			case <-time.After(100 * time.Microsecond):
				peak = max(peak, read())
			}
		}
	}()
	kept := f()
	runtime.GC()
	last := read()
	runtime.KeepAlive(kept)
	close(stop)
	return max(<-done, last) - base
}

// kindOf returns the route of a path.
func kindOf(path string) routeKind {
	_, kind, _ := parseRoute(path)
	return kind
}

// The weight covers what parsing and converting really take, for every shape,
// and does not exceed it so far that ordinary requests would be refused.
func TestWeightCoversMemory(t *testing.T) {
	// exactGC can only be set when a program starts.
	if os.Getenv("GODEBUG") != exactGC {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWeightCoversMemory$", "-test.v")
		cmd.Env = append(os.Environ(), "GODEBUG="+exactGC)
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil {
			t.Error(err)
		}
		return
	}
	all := shapes()
	for _, path := range []string{path42, pathLogs42, pathMetrics42} {
		for _, asJSON := range []bool{false, true} {
			body := batch(path, asJSON, 1000, 20)
			all = append(all, shape{name: fmt.Sprintf("batch %s json=%t", path[12:], asJSON), path: path, json: asJSON, unit: body, wrap: func([]byte) []byte { return body }})
		}
	}
	for _, s := range all {
		// Conversion takes at most 10,000 records.
		size, spare := max(min(256<<10, 9_000*len(s.unit)), len(s.unit)+1), int64(128<<10)
		if s.text { // what is kept of a text, 64 KiB, can take more while it is encoded
			size, spare = 8<<20, 2<<20
		}
		if os.Getenv("INTAKE_LOAD") != "" && !strings.HasPrefix(s.name, "batch") {
			// As heavy as a request can be.
			weight, _ := weigh(kindOf(s.path), s.contentType(), s.body(size), 1<<40)
			size = int(min(int64(size)*(parsedBytes*9/10)/weight, MaxDecompressedBytes))
		}
		body := s.body(size)
		weight, err := weigh(kindOf(s.path), s.contentType(), body, 1<<40)
		if err != nil {
			t.Errorf("%s: %v", s.name, err)
			continue
		}
		used := peakMemory(func() any {
			kept, _ := process(s.path, s.json, body)
			return kept
		})
		t.Logf("%-45s weight %4dx, used %4dx", s.name, weight/int64(len(body)), used/int64(len(body)))
		if used > weight+weight/10+spare {
			t.Errorf("%s: %d KiB used, weight %d KiB", s.name, used>>10, weight>>10)
		}
	}
}

// A list in many packed segments would be copied for every one of them, also
// when they are in a single message that occurs again.
func TestManySegmentsAreRefused(t *testing.T) {
	for name, point := range map[string]func(n int) []byte{
		"one message":      func(n int) []byte { return msg(9, msg(1, bytes.Repeat(msg(7, make([]byte, 8)), n))) },
		"repeated message": func(n int) []byte { return msg(10, msg(1, bytes.Repeat(msg(8, msg(2, []byte{1})), n))) },
	} {
		for n, want := range map[int]error{1: nil, maxSegments: nil, maxSegments + 1: ErrMalformed} {
			if _, err := weigh(routeMetrics, ctProto, msg(1, msg(2, msg(2, point(n)))), parsedBytes); err != want {
				t.Errorf("%s, %d segments: %v", name, n, err)
			}
		}
	}
	// Points count on their own.
	many := msg(1, msg(2, msg(2, msg(9, bytes.Repeat(msg(1, msg(6, make([]byte, 8)), msg(7)), 1000)))))
	if _, err := weigh(routeMetrics, ctProto, many, parsedBytes); err != nil {
		t.Error(err)
	}
}

// The largest lists that pass are parsed in reasonable time.
func TestParsingTimeIsBounded(t *testing.T) {
	list := bytes.Repeat([]byte{1}, 5<<20)
	body := msg(1, msg(2, msg(2, msg(10, msg(1, msg(8, msg(2, list)), bytes.Repeat(msg(8, msg(2, []byte{1})), maxSegments-1))))))
	if _, err := weigh(routeMetrics, ctProto, body, parsedBytes); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := process(pathMetrics42, false, body); err != nil {
		t.Fatal(err)
	}
	t.Logf("parsed in %v", time.Since(start))
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("parsing took %v", d)
	}
}
