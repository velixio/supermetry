package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAFallbackAndCaching(t *testing.T) {
	h := Handler()
	tests := []struct {
		name string
		path string
	}{
		{name: "root", path: "/"},
		{name: "site dashboard", path: "/acme/blog"},
		{name: "nested site settings", path: "/acme/blog/settings/goals"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest("GET", tt.path, nil))
			if rr.Code != 200 || !strings.Contains(rr.Header().Get("Content-Type"), "text/html") {
				t.Errorf("%s: %d %s", tt.path, rr.Code, rr.Header().Get("Content-Type"))
			}
			if rr.Header().Get("Cache-Control") != "no-cache" {
				t.Errorf("%s cache: %q", tt.path, rr.Header().Get("Cache-Control"))
			}
		})
	}

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/api/private/me", nil))
	if rr.Code != 404 {
		t.Errorf("api paths must not fall back to index.html: %d", rr.Code)
	}
}

func TestAssetCaching(t *testing.T) {
	h := newHandler(fstest.MapFS{
		"index.html":    {Data: []byte("<main>Supermetry</main>")},
		"assets/app.js": {Data: []byte("export {}")},
	})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/assets/app.js", nil))

	if rr.Code != 200 {
		t.Fatalf("asset status: got %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("asset cache: got %q", got)
	}
}

func TestFlagCaching(t *testing.T) {
	h := newHandler(fstest.MapFS{
		"index.html":   {Data: []byte("<main>Supermetry</main>")},
		"flags/in.svg": {Data: []byte("<svg></svg>")},
	})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/flags/in.svg", nil))

	if rr.Code != 200 {
		t.Fatalf("flag status: got %d, want 200", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("flag cache: got %q", got)
	}
}

// Browser, OS and device logos live under /icons/; without this they fell
// through to index.html and the dashboard showed text with no logo.
func TestIconsAreServedAsFiles(t *testing.T) {
	h := newHandler(fstest.MapFS{
		"index.html":               {Data: []byte("<main>Supermetry</main>")},
		"icons/browser/chrome.png": {Data: []byte("\x89PNG")},
	})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/icons/browser/chrome.png", nil))
	if rr.Code != 200 || rr.Body.String() != "\x89PNG" {
		t.Fatalf("icon: status %d body %q, want the PNG", rr.Code, rr.Body.String())
	}
	missing := httptest.NewRecorder()
	h.ServeHTTP(missing, httptest.NewRequest("GET", "/icons/browser/nope.png", nil))
	if missing.Code != 404 {
		t.Fatalf("missing icon: status %d, want 404", missing.Code)
	}
}

// The product logo and favicons keep fixed names, so they must be served as
// files (not index.html) with a short cache that picks up a new logo.
func TestBrandFilesAndFavicons(t *testing.T) {
	h := newHandler(fstest.MapFS{
		"index.html":                {Data: []byte("<main>Supermetry</main>")},
		"favicon.ico":               {Data: []byte("ICO")},
		"favicon-32x32.png":         {Data: []byte("PNG32")},
		"apple-touch-icon.png":      {Data: []byte("PNG180")},
		"brand/supermetry-mark.svg": {Data: []byte("<svg/>")},
	})
	for path, want := range map[string]string{
		"/favicon.ico":               "ICO",
		"/favicon-32x32.png":         "PNG32",
		"/apple-touch-icon.png":      "PNG180",
		"/brand/supermetry-mark.svg": "<svg/>",
	} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
		if rr.Code != 200 || rr.Body.String() != want {
			t.Errorf("%s: status %d body %q, want %q", path, rr.Code, rr.Body.String(), want)
		}
		if got := rr.Header().Get("Cache-Control"); got != "public, max-age=86400" {
			t.Errorf("%s cache: got %q", path, got)
		}
	}
	missing := httptest.NewRecorder()
	h.ServeHTTP(missing, httptest.NewRequest("GET", "/brand/nope.svg", nil))
	if missing.Code != 404 {
		t.Fatalf("missing brand file: status %d, want 404", missing.Code)
	}
}

func TestDashboardGzip(t *testing.T) {
	files := fstest.MapFS{}
	body := strings.Repeat("dashboard", 80)
	for _, name := range []string{"index.html", "assets/app.js", "assets/style.css", "assets/data.json", "flags/de.svg", "assets/font.ttf", "assets/image.png"} {
		files[name] = &fstest.MapFile{Data: []byte(body)}
	}
	files["assets/font.woff2"] = &fstest.MapFile{Data: []byte("tiny")}
	h := newHandler(files)
	for path, contentType := range map[string]string{
		"/": "text/html", "/settings": "text/html",
		"/assets/app.js": "javascript", "/assets/style.css": "text/css",
		"/assets/data.json": "application/json", "/flags/de.svg": "image/svg+xml",
		"/assets/font.ttf": "font/ttf", "/assets/font.woff2": "font/woff2",
		"/assets/image.png": "image/png", "/api/private/me": "text/plain",
	} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			w.Header().Set("Content-Security-Policy", "default-src 'self'")
			h.ServeHTTP(w, r)
			if !strings.Contains(w.Header().Get("Content-Type"), contentType) || w.Header().Get("Content-Security-Policy") != "default-src 'self'" {
				t.Fatalf("headers: %v", w.Header())
			}
			if path == "/assets/font.woff2" || path == "/assets/image.png" || path == "/api/private/me" {
				if w.Header().Get("Content-Encoding") != "" {
					t.Fatal("unexpected compression")
				}
				return
			}
			wantCache := immutableCache
			if contentType == "text/html" {
				wantCache = "no-cache"
			}
			if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Cache-Control") != wantCache {
				t.Fatalf("headers: %v", w.Header())
			}
		})
	}
}
