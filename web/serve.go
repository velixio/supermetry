package web

import (
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"

	"supermetry/internal/staticfile"
)

const immutableCache = "public, max-age=31536000, immutable"

// Brand files keep fixed names, so a short cache lets a new logo reach browsers.
const brandCache = "public, max-age=86400"

var rootIcons = map[string]bool{
	"/favicon.ico":          true,
	"/favicon-32x32.png":    true,
	"/apple-touch-icon.png": true,
	"/email-logo.png":       true, // linked from transactional emails; must be public
	"/email-logo-light.png": true,
}

// Handler serves the embedded dashboard and its static assets.
func Handler() http.Handler {
	return wrapUI(newHandler(builtUI.files()))
}

func newHandler(files fs.FS) http.Handler {
	server := http.FileServer(http.FS(files))
	index, indexErr := fs.ReadFile(files, "index.html")
	shell := staticfile.New(index, "")
	var assets sync.Map
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}

		urlPath := r.URL.Path
		// Issued invitations use a query token; the SPA accepts a path token.
		// Keep already-issued links working without caching their credentials.
		if urlPath == "/invite" {
			if token := r.URL.Query().Get("token"); token != "" {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, "/invite/"+url.PathEscape(token), http.StatusFound)
				return
			}
		}
		// Older reset emails linked to /password-reset?token=; the SPA route is
		// /reset/{token}. The token is a credential: never cache or refer it.
		if urlPath == "/password-reset" {
			if token := r.URL.Query().Get("token"); token != "" {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Referrer-Policy", "no-referrer")
				http.Redirect(w, r, "/reset/"+url.PathEscape(token), http.StatusFound)
				return
			}
		}
		if urlPath == "/api" || strings.HasPrefix(urlPath, "/api/") {
			http.NotFound(w, r)
			return
		}

		cache := ""
		switch {
		case strings.HasPrefix(urlPath, "/assets/") || strings.HasPrefix(urlPath, "/flags/") || strings.HasPrefix(urlPath, "/icons/"):
			cache = immutableCache
		case strings.HasPrefix(urlPath, "/brand/") || rootIcons[urlPath]:
			cache = brandCache
		}
		if cache != "" {
			name := strings.TrimPrefix(urlPath, "/")
			if info, err := fs.Stat(files, name); err != nil || info.IsDir() {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", cache)
			font := false
			switch ext := strings.ToLower(path.Ext(name)); ext {
			case ".woff", ".woff2", ".ttf", ".otf":
				w.Header().Set("Content-Type", "font/"+ext[1:])
				font = true
			case ".eot":
				w.Header().Set("Content-Type", "application/vnd.ms-fontobject")
				font = true
			case ".js", ".mjs", ".css", ".html", ".svg", ".json":
			default:
				server.ServeHTTP(w, r)
				return
			}
			asset, ok := assets.Load(name)
			if !ok {
				name = strings.Clone(name)
				asset, _ = assets.LoadOrStore(name, staticfile.Embedded(func() ([]byte, error) { return fs.ReadFile(files, name) }))
			}
			asset.(*staticfile.File).Serve(w, r, name, font)
			return
		}

		w.Header().Set("Cache-Control", "no-cache")
		if indexErr != nil {
			http.Error(w, "UI index is unavailable", http.StatusInternalServerError)
			return
		}
		shell.Serve(w, r, "index.html", false)
	})
}
