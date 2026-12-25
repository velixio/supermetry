package replay

import (
	"bytes"
	"compress/gzip"
	"io"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"
)

// packedZeros returns one part that unpacks to size zeros.
func packedZeros(t testing.TB, size int64) []byte {
	t.Helper()
	var body bytes.Buffer
	zw, err := gzip.NewWriterLevel(&body, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(zw, zeros{}, size); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestPartsThatUnpackToTooMuchAreRefused(t *testing.T) {
	noise := make([]byte, 100<<10) // does not get smaller
	for i := range noise {
		noise[i] = byte(rand.IntN(256))
	}
	small := gzipBody(t, noise)
	broken := bytes.Clone(small)
	broken[len(broken)-5] ^= 1 // its checksum
	half := packedZeros(t, maxPartBytes/2+1)
	for name, test := range map[string]struct {
		body []byte
		want int
	}{
		"as large as allowed": {packedZeros(t, maxPartBytes), http.StatusAccepted},
		"a byte more":         {packedZeros(t, maxPartBytes+1), http.StatusRequestEntityTooLarge},
		"much more":           {packedZeros(t, 10*maxPartBytes), http.StatusRequestEntityTooLarge},
		"two in one upload":   {append(bytes.Clone(half), half...), http.StatusRequestEntityTooLarge},
		"does not shrink":     {small, http.StatusAccepted},
		"wrong checksum":      {broken, http.StatusBadRequest},
		"cut off":             {small[:len(small)/2], http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
			touchReplaySession(t, sessions, visitorID)
			got := requestChunk(h, 0, true, "", test.body, "192.0.2.1:1234", "test-agent").Code
			if got != test.want || (len(blob.keys) == 1) != (got == http.StatusAccepted) {
				t.Fatalf("%d bytes: status = %d, %d stored; want %d", len(test.body), got, len(blob.keys), test.want)
			}
		})
	}
}

// A part that is not looked at cannot be too large.
func TestSmallPartsNeedNoLook(t *testing.T) {
	const size = 256 << 20
	if packed := len(packedZeros(t, size)); size/packed > deflateRatio {
		t.Fatalf("256 MB fit in %d bytes, so the ratio is above %d", packed, deflateRatio)
	}
}

func BenchmarkCheckPart(b *testing.B) {
	for name, body := range map[string][]byte{"16 MB": packedZeros(b, maxPartBytes), "too large": packedZeros(b, 15*maxPartBytes), "small": packedZeros(b, 1<<20)} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				checkPart(body)
			}
		})
	}
}

// Only a part that would be stored is unpacked.
func TestPartsAreUnpackedLast(t *testing.T) {
	tooLarge := packedZeros(t, maxPartBytes+1)
	send := func(visit bool, options ...HandlerOption) int {
		h, sessions, _, _, visitorID := newReplayTestHandler(t, replayInput(100), options...)
		if visit {
			touchReplaySession(t, sessions, visitorID)
		}
		return requestChunk(h, 0, true, "", tooLarge, "192.0.2.1:1234", "test-agent").Code
	}
	if got := send(false); got != http.StatusAccepted {
		t.Errorf("without a visit: status = %d, want 202", got)
	}
	if got := send(true, WithSiteByteBudget(1, time.Minute)); got != http.StatusServiceUnavailable {
		t.Errorf("above the limit of the project: status = %d, want 503", got)
	}
	if got := send(true); got != http.StatusRequestEntityTooLarge {
		t.Errorf("a part that would be stored: status = %d, want 413", got)
	}
}
