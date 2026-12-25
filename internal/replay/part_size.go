package replay

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"sync"
)

// maxPartBytes is how large one part of a recording may be when it is unpacked. Snapshots
// of large pages shrink to a tenth, and those of long lists of equal rows to a fiftieth, so
// the 256 KB of an upload hold up to 13 MB. Only a page that repeats the same image in
// hundreds of rows holds more.
const maxPartBytes = 16 << 20

// deflateRatio is how much smaller deflate can make something at most.
const deflateRatio = 1032

var partReaders = sync.Pool{New: func() any { return new(gzip.Reader) }}

// checkPart returns the status for a part that is too large when it is unpacked, or that
// cannot be unpacked, and 0 for the others. Most parts are so small that they need no look.
func checkPart(body []byte) int {
	if len(body) <= maxPartBytes/deflateRatio {
		return 0
	}
	reader := partReaders.Get().(*gzip.Reader)
	defer partReaders.Put(reader)
	if err := reader.Reset(bytes.NewReader(body)); err != nil {
		return http.StatusBadRequest
	}
	size, err := io.Copy(io.Discard, io.LimitReader(reader, maxPartBytes+1))
	switch {
	case size > maxPartBytes:
		return http.StatusRequestEntityTooLarge
	case err != nil:
		return http.StatusBadRequest
	}
	return 0
}
