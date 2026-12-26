package staticfile

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestRepresentations(t *testing.T) {
	raw := bytes.Repeat([]byte("const x = 1;"), 100)
	file := New(raw, "")
	request := func(method, encoding, match, byteRange string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/file.js", nil)
		r.Header.Set("Accept-Encoding", encoding)
		r.Header.Set("If-None-Match", match)
		r.Header.Set("Range", byteRange)
		w := httptest.NewRecorder()
		w.Header().Set("Vary", "Origin")
		file.Serve(w, r, "file.js", false)
		if v := w.Header().Values("Vary"); len(v) != 2 || v[0] != "Origin" || v[1] != "Accept-Encoding" {
			t.Errorf("Vary = %v", v)
		}
		return w
	}
	plain := request("GET", "", "", "")
	zipped := request("GET", "br, GZip ; Q=0.5", "", "")
	plainTag, zipTag := plain.Header().Get("ETag"), zipped.Header().Get("ETag")
	if plainTag == "" || zipTag == "" || plainTag == zipTag {
		t.Fatal("expected distinct validators")
	}
	for _, encoding := range []string{"", "br", "gzip;q=0", "*;q=0", "*, gzip; q=0.000", "gzip;q=0, *;q=1"} {
		w := request("GET", encoding, zipTag, "")
		if w.Code != 200 || !bytes.Equal(raw, w.Body.Bytes()) || w.Header().Get("Content-Encoding") != "" {
			t.Errorf("expected identity for %q", encoding)
		}
	}
	for _, encoding := range []string{"gzip", "br, *", "*;q=0, gzip;q=1"} {
		w := request("GET", encoding, plainTag, "")
		if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
			t.Fatalf("gzip %q: %v", encoding, w.Header())
		}
		z, err := gzip.NewReader(w.Body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(z)
		z.Close()
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatal("decoded body changed")
		}
	}
	for _, w := range []*httptest.ResponseRecorder{request("GET", "gzip", `"other", W/`+zipTag, ""), request("HEAD", "", plainTag, "")} {
		if w.Code != 304 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "" || w.Header().Get("ETag") == "" {
			t.Fatalf("revalidation: %d %v", w.Code, w.Header())
		}
	}
	head := request("HEAD", "gzip", "", "")
	if head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(zipped.Body.Len()) || head.Header().Get("ETag") != zipTag {
		t.Fatal("HEAD differs from GET")
	}
	part := request("GET", "gzip", "", "bytes=1-3")
	if part.Code != 206 || part.Body.String() != "ons" || part.Header().Get("Content-Encoding") != "" || part.Header().Get("ETag") != plainTag {
		t.Fatal("range did not use identity")
	}
}

func TestConcurrentCompressionReadsOnce(t *testing.T) {
	var reads atomic.Int32
	f := Embedded(func() ([]byte, error) { reads.Add(1); return bytes.Repeat([]byte("hello"), 500), nil })
	var group sync.WaitGroup
	for range 32 {
		group.Go(func() {
			r := httptest.NewRequest(http.MethodGet, "/file.css", nil)
			r.Header.Add("Accept-Encoding", "br")
			r.Header.Add("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			f.Serve(w, r, "file.css", false)
			if w.Header().Get("Content-Encoding") != "gzip" {
				t.Error("missing encoding")
			}
		})
	}
	group.Wait()
	if reads.Load() != 1 {
		t.Fatalf("read asset %d times", reads.Load())
	}
}
