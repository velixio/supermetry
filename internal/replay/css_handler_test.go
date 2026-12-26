package replay

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"supermetry/internal/config"
	"supermetry/internal/ingest"
	"supermetry/internal/intakeshare"
	"supermetry/internal/sites"
)

func TestCSSPutRejectsHashMismatch(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestCSSHandler(store, 1, nil)

	request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash([]byte("different"))+"?s=public-site", bytes.NewReader(gzipCSS(t, []byte("body{}"))))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestCSSPutIdempotent(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestCSSHandler(store, 1, nil)
	css := []byte("body { color: rebeccapurple; }")
	compressed := gzipCSS(t, css)
	url := "/api/replay/css/" + cssHash(css) + "?s=public-site"

	for index, want := range []int{http.StatusCreated, http.StatusOK} {
		request := httptest.NewRequest(http.MethodPut, url, bytes.NewReader(compressed))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("request %d status = %d, want %d", index+1, response.Code, want)
		}
	}

	stored, err := store.Open(t.Context(), CSSKey(42, cssHash(css)))
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	var got bytes.Buffer
	if _, err := got.ReadFrom(stored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), compressed) {
		t.Fatal("stored CSS does not preserve the uploaded gzip bytes")
	}
}

func TestCSSPutRejectsCompressedBodyOverLimit(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestCSSHandler(store, 1, nil)
	css := make([]byte, 2*1024*1024)
	if _, err := rand.Read(css); err != nil {
		t.Fatal(err)
	}
	compressed := gzipCSS(t, css)
	if len(compressed) <= 1024*1024 {
		t.Fatalf("fixture compressed to %d bytes, want over 1 MiB", len(compressed))
	}

	request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(css)+"?s=public-site", bytes.NewReader(compressed))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestCSSPutRejectsDecompressionBomb(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := newTestCSSHandler(store, 1, nil)
	css := make([]byte, 4*1024*1024+1)
	compressed := gzipCSS(t, css)
	if len(compressed) >= 1024*1024 {
		t.Fatalf("fixture compressed to %d bytes, want under 1 MiB", len(compressed))
	}

	request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(css)+"?s=public-site", bytes.NewReader(compressed))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestCSSPutRejectsWhenSemaphoreIsFull(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var drops atomic.Int32
	handler := newTestCSSHandler(store, 1, func() { drops.Add(1) })
	handler.(*cssHandler).uploads.Take(intakeshare.Client{}, 1)
	css := []byte("body{}")

	request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(css)+"?s=public-site", bytes.NewReader(gzipCSS(t, css)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	if got := drops.Load(); got != 1 {
		t.Fatalf("onDrop calls = %d, want 1", got)
	}
}

func TestCSSPutRejectsWhenRateLimited(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var drops atomic.Int32
	handler := newTestCSSHandler(store, 1, func() { drops.Add(1) },
		WithCSSLimiter(denyRateLimiter{}, nil))
	css := []byte("body{}")
	request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(css)+"?s=public-site", bytes.NewReader(gzipCSS(t, css)))
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusTooManyRequests)
	}
	if got := drops.Load(); got != 1 {
		t.Fatalf("onDrop calls = %d, want 1", got)
	}
}

func TestCSSPutRejectsWhenDiskGuardTripped(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var drops atomic.Int32
	handler := newTestCSSHandler(store, 1, func() { drops.Add(1) },
		WithCSSDiskGuard(func() bool { return true }))
	css := []byte("body{}")
	request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(css)+"?s=public-site", bytes.NewReader(gzipCSS(t, css)))
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	if got := drops.Load(); got != 1 {
		t.Fatalf("onDrop calls = %d, want 1", got)
	}
}

func TestCSSPutEnforcesPerSiteCountCap(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var drops atomic.Int32
	handler := newTestCSSHandler(store, 1, func() { drops.Add(1) }, WithCSSLimits(1, 1<<20))
	first := []byte("body{color:red}")
	second := []byte("body{color:blue}")
	for _, css := range [][]byte{first, second} {
		request := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(css)+"?s=public-site", bytes.NewReader(gzipCSS(t, css)))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if cssHash(css) == cssHash(first) && response.Code != http.StatusCreated {
			t.Fatalf("first status = %d, want %d", response.Code, http.StatusCreated)
		}
		if cssHash(css) == cssHash(second) && response.Code != http.StatusServiceUnavailable {
			t.Fatalf("second status = %d, want %d", response.Code, http.StatusServiceUnavailable)
		}
	}
	if got := drops.Load(); got != 1 {
		t.Fatalf("onDrop calls = %d, want 1", got)
	}
}

func TestCSSPutEnforcesPerSiteByteCap(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first := []byte("body{color:red}")
	firstCompressed := gzipCSS(t, first)
	handler := newTestCSSHandler(store, 1, nil, WithCSSLimits(10, int64(len(firstCompressed))))
	firstRequest := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(first)+"?s=public-site", bytes.NewReader(firstCompressed))
	firstResponse := httptest.NewRecorder()
	handler.ServeHTTP(firstResponse, firstRequest)
	if firstResponse.Code != http.StatusCreated {
		t.Fatalf("first status = %d, want %d", firstResponse.Code, http.StatusCreated)
	}

	second := []byte("body{color:blue}")
	secondRequest := httptest.NewRequest(http.MethodPut, "/api/replay/css/"+cssHash(second)+"?s=public-site", bytes.NewReader(gzipCSS(t, second)))
	secondResponse := httptest.NewRecorder()
	handler.ServeHTTP(secondResponse, secondRequest)
	if secondResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("second status = %d, want %d", secondResponse.Code, http.StatusServiceUnavailable)
	}
}

type denyRateLimiter struct{}

func (denyRateLimiter) Allow(string) bool { return false }

var _ ingest.RateLimiter = denyRateLimiter{}

func newTestCSSHandler(store BlobStore, uploads int, onDrop func(), options ...CSSHandlerOption) http.Handler {
	return NewCSSHandler(store, func(publicID string) (int32, bool) {
		return 42, publicID == "public-site"
	}, uploads, onDrop, options...)
}

func gzipCSS(t *testing.T, css []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(css); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func cssHash(css []byte) string {
	sum := sha256.Sum256(css)
	return hex.EncodeToString(sum[:])
}

// The settings also count when they change while a style sheet is on its way.
func TestCSSPutAsksAgainBeforeStoring(t *testing.T) {
	const css = "body{color:red}"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(css)))
	env := config.ReplayEnv{Enabled: true}
	for name, test := range map[string]struct {
		change func(*sites.Site)
		want   int
	}{
		"nothing changes":    {func(*sites.Site) {}, http.StatusCreated},
		"never":              {func(site *sites.Site) { site.Replay.Consent = ptr("never") }, http.StatusForbidden},
		"switched off":       {func(site *sites.Site) { site.Replay.Enabled = false }, http.StatusForbidden},
		"sample rate 0":      {func(site *sites.Site) { site.Replay.SampleRate = ptr(0) }, http.StatusForbidden},
		"masking":            {func(site *sites.Site) { site.Replay.Mask = ptr(true) }, http.StatusForbidden},
		"another allow list": {func(site *sites.Site) { site.AllowedHosts = []string{"other.example"} }, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			site := sites.Site{ID: 7, PublicID: "site-public", AllowedHosts: []string{"supermetry.com"}, Replay: replayInput(100)}
			registry := &changingRegistry{replayTestRegistry{site: site}}
			folder := t.TempDir()
			blobs, err := NewDiskStore(folder)
			if err != nil {
				t.Fatal(err)
			}
			handler := CollectionGuard(registry, env, NewCSSHandler(blobs, func(string) (int32, bool) { return 7, true }, 1, nil))
			body := &replayReadHook{Reader: bytes.NewReader(gzipBody(t, []byte(css))), before: func() { test.change(&registry.site) }}
			request := httptest.NewRequest(http.MethodPut, cssPathPrefix+hash+"?s=site-public&v="+policyVersion(ResolveSite(env, site.Replay)), body)
			request.Header.Set("Origin", "https://supermetry.com")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			stored, err := blobs.List(request.Context(), "replay/7/css/")
			if err != nil {
				t.Fatal(err)
			}
			if response.Code != test.want || (len(stored) == 1) != (test.want == http.StatusCreated) {
				t.Errorf("status = %d, %d stored; want %d", response.Code, len(stored), test.want)
			}
		})
	}
}

type changingRegistry struct{ replayTestRegistry }
