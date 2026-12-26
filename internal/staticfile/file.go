// Package staticfile serves immutable public assets in identity and gzip form.
package staticfile

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type File struct {
	read       func() ([]byte, error)
	plainTag   string
	plainOnce  sync.Once
	once       sync.Once
	compressed []byte
	gzipTag    string
}

func New(body []byte, etag string) *File {
	if etag == "" {
		etag = tag(body)
	}
	return &File{read: func() ([]byte, error) { return body, nil }, plainTag: etag}
}

// Embedded keeps only the compressed bytes alongside the embedded filesystem.
func Embedded(read func() ([]byte, error)) *File {
	return &File{read: read}
}

func tag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

// One writer for all files: it takes about 1 MB, and many first requests can arrive at once.
var (
	compressing sync.Mutex
	packer, _   = gzip.NewWriterLevel(nil, gzip.BestCompression)
)

func compress(raw []byte) []byte {
	compressing.Lock()
	defer compressing.Unlock()
	var buf bytes.Buffer
	packer.Reset(&buf)
	_, _ = packer.Write(raw)
	_ = packer.Close()
	packer.Reset(nil)
	return bytes.Clone(buf.Bytes())
}

// ServeContent calculates the length only when Content-Encoding is absent.
// Add it when committing a successful response, after preconditions are checked.
type gzipResponse struct{ http.ResponseWriter }

func (w gzipResponse) WriteHeader(status int) {
	if status == http.StatusOK {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (f *File) Serve(w http.ResponseWriter, r *http.Request, name string, font bool) {
	h := w.Header()
	h.Add("Vary", "Accept-Encoding")
	var body []byte
	var etag string
	if r.Header.Get("Range") == "" && h.Get("Content-Encoding") == "" && acceptsGzip(r.Header.Values("Accept-Encoding")) {
		f.once.Do(func() {
			raw, err := f.read()
			if err != nil {
				return
			}
			if packed := compress(raw); !font || len(packed) < len(raw) {
				f.compressed = packed
				f.gzipTag = tag(packed)
			}
		})
		if f.compressed != nil {
			body, etag = f.compressed, f.gzipTag
			w = gzipResponse{w}
		}
	}
	if body == nil {
		var err error
		body, err = f.read()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f.plainOnce.Do(func() {
			if f.plainTag == "" {
				f.plainTag = tag(body)
			}
		})
		etag = f.plainTag
	}
	h.Set("ETag", etag)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

func acceptsGzip(values []string) bool {
	wildcard := false
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			coding, params, _ := strings.Cut(item, ";")
			coding = strings.TrimSpace(coding)
			allowed := true
			for param := range strings.SplitSeq(params, ";") {
				key, v, _ := strings.Cut(param, "=")
				if strings.EqualFold(strings.TrimSpace(key), "q") {
					q, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
					allowed = err == nil && q > 0 && q <= 1
				}
			}
			if strings.EqualFold(coding, "gzip") {
				return allowed
			}
			if coding == "*" {
				wildcard = allowed
			}
		}
	}
	return wildcard
}
