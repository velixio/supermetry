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

var writers = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(nil, gzip.BestCompression)
	return w
}}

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
	etag := f.plainTag
	if r.Header.Get("Range") == "" && h.Get("Content-Encoding") == "" && acceptsGzip(r.Header.Values("Accept-Encoding")) {
		f.once.Do(func() {
			raw, err := f.read()
			if err != nil {
				return
			}
			var buf bytes.Buffer
			zw := writers.Get().(*gzip.Writer)
			zw.Reset(&buf)
			_, _ = zw.Write(raw)
			_ = zw.Close()
			zw.Reset(nil)
			writers.Put(zw)
			if !font || buf.Len() < len(raw) {
				f.compressed = bytes.Clone(buf.Bytes())
				f.gzipTag = tag(f.compressed)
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
		if etag == "" {
			etag = tag(body)
		}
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
