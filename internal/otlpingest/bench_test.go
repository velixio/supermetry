package otlpingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// msg encodes a protobuf field that holds the concatenated parts.
func msg(num int, parts ...[]byte) []byte {
	b := bytes.Join(parts, nil)
	out := binary.AppendUvarint(nil, uint64(num)<<3|2)
	return append(binary.AppendUvarint(out, uint64(len(b))), b...)
}

// batch is an export of n valid records with the given number of attributes
// each, as large as instrumented services make them.
func batch(path string, asJSON bool, n, attributes int) []byte {
	at := uint64(testNow.UnixNano())
	key := func(i int) string { return fmt.Sprintf("http.request.header.%02d", i) }
	value := func(i, j int) string { return fmt.Sprintf("value-%d-%d", i, j) }
	var list []byte
	for i := range n {
		id := binary.BigEndian.AppendUint64([]byte("trace-id"), uint64(i+1))
		var kvs []byte
		for j := range attributes {
			if asJSON {
				kvs = fmt.Appendf(kvs, `{"key":%q,"value":{"stringValue":%q}},`, key(j), value(i, j))
			} else {
				num := map[string]int{path42: 9, pathLogs42: 6, pathMetrics42: 7}[path]
				kvs = append(kvs, msg(num, msg(1, []byte(key(j))), msg(2, msg(1, []byte(value(i, j)))))...)
			}
		}
		kvs = bytes.TrimSuffix(kvs, []byte(","))
		fixed := func(num int, v uint64) []byte {
			return binary.LittleEndian.AppendUint64([]byte{byte(num<<3 | 1)}, v)
		}
		switch {
		case asJSON && path == path42:
			list = fmt.Appendf(list, `{"traceId":"%x","spanId":"%x","name":"GET /items","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]},`, id, id[8:], at, at, kvs)
		case asJSON && path == pathLogs42:
			list = fmt.Appendf(list, `{"timeUnixNano":"%d","severityNumber":9,"body":{"stringValue":"request %d handled"},"attributes":[%s]},`, at, i, kvs)
		case asJSON:
			list = fmt.Appendf(list, `{"timeUnixNano":"%d","asInt":"%d","attributes":[%s]},`, at, i, kvs)
		case path == path42:
			list = append(list, msg(2, msg(1, id), msg(2, id[8:]), msg(5, []byte("GET /items")), fixed(7, at), fixed(8, at), kvs)...)
		case path == pathLogs42:
			list = append(list, msg(2, fixed(1, at), []byte{2 << 3, 9}, msg(5, msg(1, fmt.Appendf(nil, "request %d handled", i))), kvs)...)
		default:
			list = append(list, msg(1, fixed(3, at), fixed(4, uint64(i)), kvs)...)
		}
	}
	list = bytes.TrimSuffix(list, []byte(","))
	switch {
	case asJSON && path == path42:
		return fmt.Appendf(nil, `{"resourceSpans":[{"scopeSpans":[{"spans":[%s]}]}]}`, list)
	case asJSON && path == pathLogs42:
		return fmt.Appendf(nil, `{"resourceLogs":[{"scopeLogs":[{"logRecords":[%s]}]}]}`, list)
	case asJSON:
		return fmt.Appendf(nil, `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"m","gauge":{"dataPoints":[%s]}}]}]}]}`, list)
	case path == pathMetrics42:
		return msg(1, msg(2, msg(2, msg(1, []byte("m")), msg(5, list))))
	}
	return msg(1, msg(2, list))
}

// BenchmarkBatch handles one gzip export at a time, without the network.
func BenchmarkBatch(b *testing.B) {
	for _, path := range []string{path42, pathLogs42, pathMetrics42} {
		for _, asJSON := range []bool{false, true} {
			for _, n := range []int{512, 8192} {
				b.Run(fmt.Sprintf("%s/json=%t/records=%d", path[len("/api/42/otlp/v1/"):], asJSON, n), func(b *testing.B) {
					r, _ := sharingServer(b, readTimeout)
					r.h.sink = nullSpans{}
					r.h.dedup = newDigestSet(0, DedupTTL)
					body, ct := gz(batch(path, asJSON, n, 10)), ctProto
					if asJSON {
						ct = ctJSON
					}
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
						req.Header.Set("Authorization", "Bearer "+testKey)
						req.Header.Set("Content-Type", ct)
						req.Header.Set("Content-Encoding", "gzip")
						w := httptest.NewRecorder()
						if r.h.ServeHTTP(w, req); w.Code != http.StatusOK {
							b.Fatal(w.Code, w.Body)
						}
					}
				})
			}
		}
	}
}
