package otlpingest

import (
	"bytes"
	"errors"
	"runtime"
	"testing"
)

// Any body that parses has a weight, and parsing it allocates in proportion to
// that weight. What it allocates includes slices it has grown out of, which are
// several times what is in use at any moment, and copies of texts that the
// scrubber makes one after another.
func FuzzWeight(f *testing.F) {
	for _, s := range shapes() {
		f.Add(s.body(max(64, 3*len(s.unit)+3)), uint8(kindOf(s.path)), s.json)
	}
	f.Add(jsonOf(nodeExpress()), uint8(routeTraces), true)
	f.Add([]byte(`{"re\u0073ourceSpan\u017f":[{"SCOPESPANS":[{"spans":[null,1,"x",{"events":{}}]}]}]} `), uint8(routeTraces), true)
	f.Fuzz(func(t *testing.T, body []byte, kind uint8, asJSON bool) {
		k := routeKind(kind % 3)
		path, ct := [...]string{routeTraces: path42, routeMetrics: pathMetrics42, routeLogs: pathLogs42}[k], ctProto
		if asJSON {
			ct = ctJSON
		}
		weight, weighErr := weigh(k, ct, body, 1<<40)
		sent := bytes.Clone(body) // the decoder repairs texts in place
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := process(path, asJSON, sent)
		runtime.ReadMemStats(&after)
		if weighErr != nil {
			if err == nil && errors.Is(weighErr, ErrMalformed) && len(body) < 2*maxNesting && bytes.Count(body, []byte{0x32})+bytes.Count(body, []byte{0x3a}) < maxSegments {
				t.Fatalf("%q parses, but the scan calls it malformed", body)
			}
			return
		}
		if n := int64(after.TotalAlloc - before.TotalAlloc); n > 6*weight+32*int64(len(body))+(64<<10) && !raceEnabled {
			t.Fatalf("allocated %d, weight %d: %q", n, weight, body)
		}
	})
}
