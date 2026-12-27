package tracker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"supermetry/internal/config"
	"supermetry/internal/privacy"
	"supermetry/internal/replay"
	"supermetry/internal/sites"
	"supermetry/internal/staticfile"
)

// Each entry holds the script twice, plain and compressed, together about 12 KB.
const maxSiteScriptCacheEntries = 1024

// Script is a generated tracker asset and its strong validator.
type Script struct {
	Body []byte
	ETag string
}

// BuildScript prepends a site's resolved settings to the appropriate embedded
// tracker. Snippet attributes may tighten settings; disabled collection features cannot
// be re-enabled by dataset overrides.
func BuildScript(publicID string, settings sites.TrackerSettings, replaySettings replay.SiteSettings) Script {
	return buildScript(publicID, settings, replaySettings, false)
}

func buildScript(publicID string, settings sites.TrackerSettings, replaySettings replay.SiteSettings, forceFull bool) Script {
	prefix := prelude(publicID, settings, replaySettings)
	parts := [][]byte{script}
	var lazy []string
	if forceFull {
		parts = [][]byte{fullScript}
	} else if settings.AnyExtension() || replaySettings.Enabled {
		parts = [][]byte{runtimeScript, clicksScript}
		if settings.Outbound {
			parts = append(parts, outboundScript)
		}
		if settings.Downloads {
			parts = append(parts, downloadsScript)
		}
		if settings.Forms {
			parts = append(parts, formsScript)
		}
		if settings.NotFound {
			parts = append(parts, notFoundScript)
		}
		if settings.Vitals {
			lazy = append(lazy, "vitals")
		}
		if settings.Clicks {
			lazy = append(lazy, "heatmap")
		}
		if replaySettings.Enabled {
			parts = append(parts, replayScript)
		}
		if len(lazy) != 0 {
			parts = append(parts, moduleLoader(strings.Join(lazy, ",")))
		}
	}
	size := len(prefix) + len(parts)
	for _, part := range parts {
		size += len(part)
	}
	body := make([]byte, 0, size)
	body = append(body, prefix...)
	for index, part := range parts {
		if index != 0 {
			body = append(body, ';')
		}
		body = append(body, part...)
	}
	digest := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(digest[:])[:16] + `"`
	return Script{Body: body, ETag: etag}
}

// moduleCodes are the short names the lazy-module loader puts in ?m=, so the
// script URL never spells out a module name a filter list could match.
var moduleCodes = map[string]string{"vitals": "v", "heatmap": "h", "replay": "r"}

func moduleLoader(names string) []byte {
	codes := strings.Split(names, ",")
	for index, name := range codes {
		codes[index] = moduleCodes[name]
	}
	return []byte(`(()=>{var a=document.currentScript,s=document.createElement("script"),u=new URL(a.src);Object.assign(s.dataset,a.dataset);s.nonce=a.nonce;s.crossOrigin=a.crossOrigin;u.searchParams.set("m",` + strconv.Quote(strings.Join(codes, ",")) + `);s.src=u;document.head.appendChild(s)})()`)
}

// moduleNames turns ?m= codes back into module names; ok is false for an
// unknown code.
func moduleNames(codes string) (string, bool) {
	names := strings.Split(codes, ",")
	for index, code := range names {
		found := false
		for name, short := range moduleCodes {
			if short == code {
				names[index], found = name, true
				break
			}
		}
		if !found {
			return "", false
		}
	}
	return strings.Join(names, ","), true
}

// Only the 15 ordered combinations of distinct modules can enter this cache.
// Check the site's permissions before looking up a shared file.
var moduleFiles sync.Map

func buildModuleScript(names string, settings sites.TrackerSettings, replaySettings replay.SiteSettings) (*staticfile.File, bool) {
	var parts [][]byte
	seen := make(map[string]bool, 3)
	for _, name := range strings.Split(names, ",") {
		if seen[name] {
			return nil, false
		}
		seen[name] = true
		var source []byte
		switch name {
		case "vitals":
			if !settings.Vitals {
				return nil, false
			}
			source = vitalsScript
		case "heatmap":
			if !settings.Clicks {
				return nil, false
			}
			source = heatmapScript
		case "replay":
			if !replaySettings.Enabled {
				return nil, false
			}
			source = replayScript
		default:
			return nil, false
		}
		parts = append(parts, source)
	}
	if len(parts) == 0 {
		return nil, false
	}
	if cached, ok := moduleFiles.Load(names); ok {
		return cached.(*staticfile.File), true
	}
	body := bytes.Join(parts, []byte(";"))
	asset, _ := moduleFiles.LoadOrStore(strings.Clone(names), staticfile.New(body, ""))
	return asset.(*staticfile.File), true
}

const defaultEventPath = "/api/public/v1/events"

var eventPath atomic.Value // string

// SetEventPath sets the ingest path the generated scripts post to
// (SUPERMETRY_EVENT_PATH). An empty path restores the default. Call it before
// serving scripts; already cached scripts keep the old path.
func SetEventPath(p string) {
	if p == "" {
		p = defaultEventPath
	}
	eventPath.Store(p)
}

var neutralBase atomic.Value // string

// SetNeutralBase sets the Supermetry base URL (SUPERMETRY_BASE_URL) that
// per-site scripts compare their own URL with. A script loaded directly from
// "<base><script dir>/" posts events to "<base>/e/<site>" instead of the
// classic event path; loaded from anywhere else (a first-party proxy that
// forwards only the classic paths) it keeps the classic path. An empty base
// turns neutral paths off. Call it before serving scripts.
func SetNeutralBase(base string) {
	neutralBase.Store(strings.TrimRight(base, "/"))
}

func currentNeutralBase() string {
	base, _ := neutralBase.Load().(string)
	return base
}

var scriptDir atomic.Value // string

// SetScriptDir sets the directory per-site scripts are served from (the
// directory of SUPERMETRY_TRACKER_PATH, "/js" by default). Generated scripts
// strip "<dir>/<file>" from their own URL to find the events endpoint, so a
// first-party proxy's path prefix is kept.
func SetScriptDir(dir string) {
	if dir == "" || dir == "." {
		dir = "/js"
	}
	scriptDir.Store(strings.TrimSuffix(dir, "/"))
}

func currentScriptDir() string {
	if d, ok := scriptDir.Load().(string); ok {
		return d
	}
	return "/js"
}

func currentEventPath() string {
	if p, ok := eventPath.Load().(string); ok && p != "" {
		return p
	}
	return defaultEventPath
}

func prelude(publicID string, settings sites.TrackerSettings, replaySettings replay.SiteSettings) string {
	var builder strings.Builder
	builder.WriteString(`(d=>{d.site??="`)
	builder.WriteString(publicID)
	builder.WriteString(`";`)
	// The snippet is a bare <script src>: send events to the origin the script
	// came from (the Supermetry host, or the site's own proxy), never to a path on
	// the page's origin. A first-party proxy under a prefix (/sm/js/<site>.js)
	// keeps that prefix (/sm/api/public/v1/events). An explicit data-api still wins.
	base := currentNeutralBase()
	if base != "" {
		builder.WriteString(`d.api??=(u=>u.startsWith(`)
		builder.WriteString(strconv.Quote(base + currentScriptDir() + "/"))
		builder.WriteString(`)?`)
		builder.WriteString(strconv.Quote(base + "/e/" + publicID))
		builder.WriteString(`:u`)
	} else {
		builder.WriteString(`d.api??=document.currentScript.src`)
	}
	builder.WriteString(`.replace(/`)
	builder.WriteString(strings.ReplaceAll(regexp.QuoteMeta(currentScriptDir()), "/", `\/`))
	builder.WriteString(`\/[^/?#]*([?#].*)?$/,`)
	builder.WriteString(strconv.Quote(currentEventPath()))
	if base != "" {
		builder.WriteString(`))(document.currentScript.src);`)
	} else {
		builder.WriteString(`);`)
	}
	off := func(attribute string, enabled bool) {
		if !enabled {
			builder.WriteString(`d`)
			builder.WriteString(attribute)
			builder.WriteString(`="false";`)
		}
	}
	off(".outbound", settings.Outbound)
	off(".downloads", settings.Downloads)
	off(".forms", settings.Forms)
	off(".vitals", settings.Vitals)
	off("[404]", settings.NotFound)
	// Heatmap capture is opt-in in the tracker, so it is switched on here.
	if settings.Clicks {
		builder.WriteString(`d.heatmap??="true";`)
	} else {
		builder.WriteString(`d.heatmap="false";`)
	}
	if settings.Hash {
		builder.WriteString(`d.hash??="true";`)
	}
	if replaySettings.Enabled {
		// The page may be stricter than the project, up to no recording at all, but not less
		// strict. A value that is not known means no recording, for every version of the tracker.
		auto := "auto"
		if replaySettings.Consent == "always" {
			auto = "always"
		}
		builder.WriteString(`d.replay={auto:"` + auto + `",always:"always"}[d.replay??"auto"]??"";`)
	} else {
		builder.WriteString(`d.replay="";`)
	}
	builder.WriteString(`})(document.currentScript.dataset);` + "\n")
	return builder.String()
}

var siteScriptBuilder = buildScript

type siteScriptCacheKey struct {
	publicID        string
	settings        sites.TrackerSettings
	replayEnabled   bool
	replayConsent   string
	profilesEnabled bool
	mode            privacy.Mode
	full            bool
}

// SiteHandler serves generated tracker scripts for sites in the in-memory
// registry. The mount prefix is deliberately not trusted when extracting the
// final path component.
func SiteHandler(registry sites.Registry, replayEnvs ...config.ReplayEnv) http.Handler {
	var replayEnv config.ReplayEnv
	if len(replayEnvs) != 0 {
		replayEnv = replayEnvs[0]
	}
	return SiteHandlerWithPolicy(registry, replayEnv, privacy.Anonymous)
}

// SiteHandlerWithPolicy exposes the effective instance/project identity gate.
// Server admission remains authoritative when an older script is cached.
func SiteHandlerWithPolicy(registry sites.Registry, replayEnv config.ReplayEnv, mode privacy.Mode) http.Handler {
	cache := make(map[siteScriptCacheKey]*staticfile.File)
	var order [maxSiteScriptCacheEntries]siteScriptCacheKey
	var next int
	var buildMu sync.Mutex

	load := func(key siteScriptCacheKey, replaySettings replay.SiteSettings) *staticfile.File {
		buildMu.Lock()
		defer buildMu.Unlock()
		if cached := cache[key]; cached != nil {
			return cached
		}
		key.publicID = strings.Clone(key.publicID)
		built := siteScriptBuilder(key.publicID, key.settings, replaySettings, key.full)
		identityPrelude := `(d=>{d.tracking=` + strconv.Quote(key.mode.String()) + `;`
		if !key.profilesEnabled {
			identityPrelude += `d.profiles="false";`
		}
		identityPrelude += `})(document.currentScript.dataset);` + "\n"
		built.Body = append([]byte(identityPrelude), built.Body...)
		asset := staticfile.New(built.Body, "")
		delete(cache, order[next])
		order[next] = key
		next = (next + 1) % len(order)
		cache[key] = asset
		return asset
	}

	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			http.NotFound(w, request)
			return
		}
		escapedPath := strings.ToLower(request.URL.EscapedPath())
		if strings.Contains(request.URL.Path, "..") || strings.Contains(escapedPath, "%2f") || strings.Contains(escapedPath, "%5c") {
			http.NotFound(w, request)
			return
		}
		filename := path.Base(request.URL.Path)
		if !strings.HasSuffix(filename, ".js") {
			http.NotFound(w, request)
			return
		}
		publicID := strings.TrimSuffix(filename, ".js")
		if !validPublicID(publicID) {
			http.NotFound(w, request)
			return
		}
		site, ok := registry.ByPublicID(publicID)
		if !ok {
			http.NotFound(w, request)
			return
		}
		settings := site.Tracker.Resolve(site.HeatmapsEnabled)
		replaySettings := replay.ResolveSite(replayEnv, site.Replay)
		modules := request.URL.Query().Get("module")
		if codes := request.URL.Query().Get("m"); codes != "" {
			names, known := moduleNames(codes)
			if !known {
				http.NotFound(w, request)
				return
			}
			modules = names
		}
		if modules != "" {
			generated, valid := buildModuleScript(modules, settings, replaySettings)
			if !valid {
				http.NotFound(w, request)
				return
			}
			serveScript(w, request, generated)
			return
		}
		generated := load(siteScriptCacheKey{
			publicID: publicID, settings: settings, profilesEnabled: mode == privacy.Identified && site.ProfilesEnabled, mode: mode,
			replayEnabled: replaySettings.Enabled, replayConsent: replaySettings.Consent, full: request.URL.Query().Get("full") == "1",
		}, replaySettings)

		serveScript(w, request, generated)
	})
}

func serveScript(w http.ResponseWriter, request *http.Request, generated *staticfile.File) {
	w.Header().Set("Content-Type", "application/javascript")
	w.Header().Set("Cache-Control", "public, max-age=60")
	generated.Serve(w, request, "script.js", false)
}

func validPublicID(publicID string) bool {
	if len(publicID) != 12 {
		return false
	}
	for _, character := range publicID {
		if (character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

// SitePath derives the per-site generated tracker path from the configured
// static tracker path.
func SitePath(trackerPath, publicID string) string {
	return path.Join(path.Dir("/"+strings.TrimLeft(trackerPath, "/")), publicID+".js")
}

// IsRootSitePath limits the root fallback to project filenames so the dashboard
// and its assets keep their normal routes and security headers.
func IsRootSitePath(requestPath string) bool {
	name, ok := strings.CutPrefix(requestPath, "/")
	id, js := strings.CutSuffix(name, ".js")
	return ok && js && validPublicID(id)
}
