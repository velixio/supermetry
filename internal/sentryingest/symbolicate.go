package sentryingest

import (
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/debugfile"
	"supermetry/internal/replay"
	"supermetry/internal/sourcemap"
)

const (
	// DefaultSymbolicateWorkers and the queue size are the hot-path bounds of
	// the stage: the HTTP handler only ever does a non-blocking send.
	DefaultSymbolicateWorkers = 2
	DefaultSymbolicateQueue   = 1000
	// DefaultSymbolicateCacheBytes is the parsed-map LRU budget.
	DefaultSymbolicateCacheBytes = 256 << 20
	// DefaultLookupTTL is how long a release/debug-id lookup result is reused,
	// so a busy release costs one index probe per URL per interval, not per event.
	DefaultLookupTTL = 30 * time.Second

	symbolicateTimeout = 15 * time.Second
	maxMapBytes        = 64 << 20 // the bundle cap for one file
	frameContextLines  = 5
	// mapOverhead estimates the parsed size of a map as a multiple of its JSON
	// size (segment table, decoded strings).
	mapOverhead = 4
)

// minifiedFn finds the blob key of the minified script that goes with a map.
type minifiedFn func(ctx context.Context) (key string, found bool, err error)

// ArtifactStore finds the source map blob for a script. Both lookups are
// scoped to the site's organization and to bundles that cover the site, and
// return the newest matching upload.
type ArtifactStore interface {
	// MapByDebugID returns the blob key of the source map with the debug id.
	MapByDebugID(ctx context.Context, siteID int32, debugID string) (blobKey string, found bool, err error)
	// MapByURL returns the blob key of the map for a script URL of a release
	// and dist. url is either a full URL path or "~/path".
	MapByURL(ctx context.Context, siteID int32, release, dist, url string) (blobKey string, found bool, err error)
}

// ScopeSource is an optional ArtifactStore capability: the minified script
// behind a map, which lets frames report the original name of the enclosing
// function instead of the name mapped at the exact frame position.
type ScopeSource interface {
	// MinifiedByDebugID returns the blob key of the minified script with the debug id.
	MinifiedByDebugID(ctx context.Context, siteID int32, debugID string) (blobKey string, found bool, err error)
	// MinifiedByURL returns the blob key of the minified script of a release and dist.
	MinifiedByURL(ctx context.Context, siteID int32, release, dist, url string) (blobKey string, found bool, err error)
}

// SymbolicatorConfig tunes a Symbolicator. Zero values use the defaults.
type SymbolicatorConfig struct {
	Workers    int
	QueueSize  int
	CacheBytes int64
	// LookupTTL caches lookup results; a negative value disables the cache.
	LookupTTL time.Duration
	Stats     *Stats
	// Deliver receives events submitted through Submit, resolved or not.
	Deliver func(appingest.Event, appingest.Body)
	// Resolvers run in order on every event any of them wants; nil means the
	// JavaScript resolver only.
	Resolvers []Resolver
	// DebugFiles finds uploaded native and JVM debug file caches; nil disables
	// those resolvers' lookups.
	DebugFiles DebugFileStore
	// Disk materialises cache blobs for read-at-offset parsing; nil disables Cache.
	Disk *debugfile.DiskCache
	// Misses is told about debug images no uploaded file covered; nil drops them.
	Misses MissSink
	// Remote finds symbol caches beyond the project's uploads (Electron's public
	// symbols) for minidump modules; nil means none.
	Remote RemoteSymbols
	// MinidumpInflightBytes bounds the raw minidump bytes queued or being
	// processed at once; a dump over the budget is skipped, not waited for.
	MinidumpInflightBytes int64
}

// DefaultMinidumpInflightBytes is the default MinidumpInflightBytes.
const DefaultMinidumpInflightBytes = 128 << 20

// Resolver rewrites the frames of one kind of event: minified JavaScript,
// obfuscated JVM or native. Wants must be cheap and side-effect free, it runs
// on the HTTP path. Resolve runs in a symbolication worker with a body whose
// exceptions and frames are already private copies, so it may change them in
// place, and reports how many frames it tried and how many it resolved.
type Resolver interface {
	Wants(b appingest.Body) bool
	Resolve(ctx context.Context, ev appingest.Event, b *appingest.Body, s *Symbolicator) (attempted, resolved int)
}

// DebugFileStore finds the cache of an uploaded debug file for a project.
type DebugFileStore interface {
	// CacheFor returns the blob key of the newest finished cache of the kind
	// ("macho", "elf", "proguard") and debug id that the site may use.
	CacheFor(ctx context.Context, siteID int32, kind, debugID string) (cacheKey string, found bool, err error)
}

// MissSink receives the debug images an event needed and no uploaded file
// provided, for the missing-symbols banner.
type MissSink interface {
	Missing(siteID int32, kind string, im appingest.DebugImage, at time.Time)
}

type job struct {
	ev      appingest.Event
	body    appingest.Body
	sdkFP   []string
	deliver func(appingest.Event, appingest.Body)
}

// Symbolicator resolves minified JavaScript frames off the HTTP path. Events
// go through a bounded queue to a small worker pool; a full queue means the
// event proceeds unsymbolicated (and is counted), never that the request waits.
type Symbolicator struct {
	store ArtifactStore
	blobs replay.BlobStore
	cfg   SymbolicatorConfig
	queue chan *job // pointers: a job is over 1 KB, and the queue is there from the start
	wg    sync.WaitGroup

	work     context.Context // ends when Close has no time left
	stopWork context.CancelFunc

	mu     sync.RWMutex // guards closed against the send in submit
	closed bool

	cache *mapCache

	dumpBytes atomic.Int64 // minidump bytes queued or in process

	lmu     sync.Mutex
	lookups map[string]lookupEntry
	loading map[string]*loadCall
}

type lookupEntry struct {
	key   string
	found bool
	at    time.Time
}

type loadCall struct {
	done chan struct{}
	m    *sourcemap.Map
	err  error
}

// NewSymbolicator starts the workers. Close stops them after the queue drains.
func NewSymbolicator(store ArtifactStore, blobs replay.BlobStore, cfg SymbolicatorConfig) *Symbolicator {
	if cfg.Workers <= 0 {
		cfg.Workers = DefaultSymbolicateWorkers
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = DefaultSymbolicateQueue
	}
	if cfg.CacheBytes <= 0 {
		cfg.CacheBytes = DefaultSymbolicateCacheBytes
	}
	if cfg.LookupTTL == 0 {
		cfg.LookupTTL = DefaultLookupTTL
	}
	if cfg.MinidumpInflightBytes <= 0 {
		cfg.MinidumpInflightBytes = DefaultMinidumpInflightBytes
	}
	if cfg.Stats == nil {
		cfg.Stats = &Stats{}
	}
	if cfg.Resolvers == nil {
		cfg.Resolvers = []Resolver{JSResolver()}
	}
	work, stopWork := context.WithCancel(context.Background())
	s := &Symbolicator{
		work: work, stopWork: stopWork,
		store: store, blobs: blobs, cfg: cfg, queue: make(chan *job, cfg.QueueSize),
		cache: newMapCache(cfg.CacheBytes), lookups: map[string]lookupEntry{}, loading: map[string]*loadCall{},
	}
	for i := 0; i < cfg.Workers; i++ {
		s.wg.Add(1)
		go s.worker()
	}
	return s
}

// Stats returns the counters (symbolication_ok, _missing, _partial, _skipped, _error).
func (s *Symbolicator) Stats() *Stats { return s.cfg.Stats }

// CacheBytes reports the estimated size of the parsed-map cache.
func (s *Symbolicator) CacheBytes() int64 { return s.cache.size() }

// Close stops accepting events, finishes the queued ones and waits for the workers.
func (s *Symbolicator) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.queue)
	s.mu.Unlock()
	s.wg.Wait()
}

// CloseWithin is Close, but after limit it ends the lookups. The events that still wait are
// then delivered as they were sent, as they are when a lookup takes too long.
func (s *Symbolicator) CloseWithin(limit time.Duration) {
	defer time.AfterFunc(limit, s.stopWork).Stop()
	s.Close()
}

// Submit queues an event for symbolication and reports whether it took it; the
// result goes to the configured Deliver. false means the caller continues with
// the event as it is: it has nothing to resolve, the queue is full (counted as
// symbolication_skipped) or the stage is closed.
func (s *Symbolicator) Submit(ev appingest.Event, body appingest.Body, sdkFingerprint []string) bool {
	return s.SubmitWith(ev, body, sdkFingerprint, s.cfg.Deliver)
}

// SubmitWith is Submit with a per-event delivery function, for callers that
// carry request context (the site, the ingest key) with the event.
func (s *Symbolicator) SubmitWith(ev appingest.Event, body appingest.Body, sdkFingerprint []string, deliver func(appingest.Event, appingest.Body)) bool {
	if deliver == nil || !s.wants(body) {
		return false
	}
	dump := int64(len(body.Minidump))
	if dump > 0 && s.dumpBytes.Add(dump) > s.cfg.MinidumpInflightBytes {
		s.dumpBytes.Add(-dump)
		s.cfg.Stats.Add("minidump_skipped", 1)
		return false
	}
	queued := false
	defer func() {
		if dump > 0 && !queued {
			s.dumpBytes.Add(-dump)
		}
	}()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return false
	}
	select {
	case s.queue <- &job{ev: ev, body: body, sdkFP: sdkFingerprint, deliver: deliver}:
		queued = true
		return true
	default:
		s.cfg.Stats.Add("symbolication_skipped", 1)
		return false
	}
}

func (s *Symbolicator) worker() {
	defer s.wg.Done()
	for j := range s.queue {
		s.run(j)
	}
}

func (s *Symbolicator) run(j *job) {
	ev, body := j.ev, j.body
	func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("sentryingest: symbolication panic", "panic", r)
				s.cfg.Stats.Add("symbolication_error", 1)
				ev, body = j.ev, j.body
				body.Unfinished = true
			}
		}()
		ctx, cancel := context.WithTimeout(s.work, symbolicateTimeout)
		defer cancel()
		ev, body = s.symbolicate(ctx, j.ev, j.body, j.sdkFP)
	}()
	// The raw dump goes out of scope before delivery: it is never stored.
	dump := int64(len(j.body.Minidump))
	j.body.Minidump, body.Minidump = nil, nil
	j.deliver(ev, body)
	if dump > 0 {
		s.dumpBytes.Add(-dump)
	}
}

var jsExt = map[string]struct{}{".js": {}, ".mjs": {}, ".cjs": {}, ".jsx": {}, ".ts": {}, ".tsx": {}}

// jsFrame reports whether the frame looks like a minified script position.
func jsFrame(platform string, f appingest.Frame) bool {
	if f.AbsURL == "" || f.Lineno <= 0 {
		return false
	}
	if platform == "javascript" || platform == "node" {
		return true
	}
	_, ok := jsExt[strings.ToLower(path.Ext(urlPathOf(f.AbsURL)))]
	return ok
}

func (s *Symbolicator) wants(b appingest.Body) bool {
	for _, r := range s.cfg.Resolvers {
		if r.Wants(b) {
			return true
		}
	}
	return false
}

func needsSymbolication(b appingest.Body) bool {
	for _, ex := range b.Exceptions {
		for _, f := range ex.Frames {
			if jsFrame(b.Platform, f) {
				return true
			}
		}
	}
	return false
}

// urlPathOf returns the path of a URL, or the input when it is not one.
func urlPathOf(s string) string {
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return u.Path
		}
	}
	return s
}

// scriptKeys lists the release-file names to try for an abs_path, in order:
// the exact value, then "~/" plus the path.
func scriptKeys(abs string) []string {
	keys := []string{abs}
	p := urlPathOf(abs)
	if strings.Contains(abs, "://") {
		keys = append(keys, "~"+p)
	} else if !strings.HasPrefix(abs, "~/") {
		keys = append(keys, "~/"+strings.TrimPrefix(p, "/"))
	}
	return keys
}

func (s *Symbolicator) symbolicate(ctx context.Context, ev appingest.Event, body appingest.Body, sdkFP []string) (appingest.Event, appingest.Body) {
	ctx = context.WithValue(ctx, failedLookup{}, new(atomic.Int64))
	// Frames are copied before they are changed: the caller's body is not shared.
	work := body
	exceptions := make([]appingest.Exception, len(body.Exceptions))
	copy(exceptions, body.Exceptions)
	for i := range exceptions {
		frames := make([]appingest.Frame, len(exceptions[i].Frames))
		copy(frames, exceptions[i].Frames)
		exceptions[i].Frames = frames
	}
	work.Exceptions = exceptions
	dump := len(body.Minidump) > 0
	attempted, resolved := 0, 0
	for _, r := range s.cfg.Resolvers {
		if !r.Wants(work) {
			continue
		}
		a, rs := r.Resolve(ctx, ev, &work, s)
		attempted += a
		resolved += rs
	}
	// A lookup without an answer, for example because of the stop, has not found out whether
	// there is a file. So the event does not say that one is missing.
	cut := unanswered(ctx) && resolved < attempted
	if dump {
		// The minidump resolver built the exception, images and contexts; they
		// are kept whether or not any frame resolved.
		exceptions = work.Exceptions
		body.BadMinidump = work.BadMinidump
		body.Exceptions, body.DebugImages, body.Contexts, body.Platform = exceptions, work.DebugImages, work.Contexts, work.Platform
		if len(exceptions) == 0 {
			ev.Symbolication, body.Symbolication = "missing", "missing"
			return ev, body
		}
		defer func() { s.cfg.Stats.Add("minidump_processed", 1) }()
	}
	switch {
	case attempted == 0 && !dump:
		body.Unfinished = lookupFailures(ctx) > 0
		return ev, body
	case resolved == 0 && !dump:
		if !cut {
			body.MissingDebug, cut = s.missingDebug(ctx, work)
		}
		if cut {
			body.Unfinished = true
			return ev, body
		}
		ev.Symbolication, body.Symbolication = "missing", "missing"
		s.cfg.Stats.Add("symbolication_missing", 1)
		return ev, body
	}
	body.Exceptions = exceptions
	status := "ok"
	switch {
	case resolved == 0:
		status = "missing"
	case resolved < attempted:
		status = "partial"
	}
	if status != "ok" && !cut {
		body.MissingDebug, cut = s.missingDebug(ctx, work)
	}
	body.Unfinished = cut
	if cut {
		// "missing" and "partial" say that there are no files, and count so per platform.
		status = ""
	} else {
		s.cfg.Stats.Add("symbolication_"+status, 1)
	}
	ev.Symbolication, body.Symbolication = status, status
	if dump {
		ev.ErrorType, ev.Signal = errorTypeAndSignal(exceptions)
		body.Row.Title = titleOf(body)
		ev.Title = body.Row.Title
		if body.Row.Title != "" {
			sum := sha256.Sum256([]byte(body.Row.Title))
			body.Row.MessageHash = sum[:]
			ev.MessageHash = body.Row.MessageHash
		}
	}
	ev.Frames = eventFrames(exceptions)
	ev.Culprit = culprit(exceptions, ev.Transaction)
	body.Row.Culprit = ev.Culprit
	// The key from before the source map is not an alias, although an issue may
	// have it from events that came first. In minified code it stands for every
	// error of the bundle with the same text, and that issue would collect them.
	g := appingest.Group(ev, body, sdkFP, body.Row.Rules)
	ev.Fingerprint, ev.GroupingVersion, ev.GroupingAlias = g.Fingerprint, g.Version, g.Alias
	body.Row.GroupingAlias = ev.GroupingAlias
	ev.OwnerUserID = appingest.OwnerOf(body, body.Row.Rules)
	body.Row.GroupingVersion = ev.GroupingVersion
	return ev, body
}

type jsResolver struct{}

// JSResolver resolves minified JavaScript frames through uploaded source maps.
func JSResolver() Resolver { return jsResolver{} }

func (jsResolver) Wants(b appingest.Body) bool { return needsSymbolication(b) }

func (jsResolver) Resolve(ctx context.Context, ev appingest.Event, body *appingest.Body, s *Symbolicator) (attempted, resolved int) {
	siteID := body.SiteID
	maps := map[string]*sourcemap.Map{} // per event, by script URL
	missing := map[string]bool{}
	budget := newStackBudget(true)                   // names are short: from the uploaded map, or cut by parseFrame
	for i := len(body.Exceptions) - 1; i >= 0; i-- { // innermost frames first: they use the budget first
		frames := body.Exceptions[i].Frames
		lines := map[int]string{} // of the resolved frames, not scrubbed
		for k := len(frames) - 1; k >= 0; k-- {
			f := frames[k]
			if !jsFrame(body.Platform, f) {
				continue
			}
			attempted++
			m := maps[f.AbsURL]
			if m == nil && !missing[f.AbsURL] {
				m = s.mapFor(ctx, siteID, ev, *body, f)
				if m == nil {
					missing[f.AbsURL] = true
				} else {
					maps[f.AbsURL] = m
				}
			}
			if m == nil {
				continue
			}
			if nf, line, ok := resolveFrame(m, f, budget); ok {
				frames[k], lines[k] = nf, line
				resolved++
			}
		}
		// An anonymous function groups by its line; see appingest.
		if k := appingest.GroupingFrame(frames); len(body.Exceptions)-i <= groupingExceptions {
			if line, ok := lines[k]; ok {
				frames[k].GroupLine = groupingLine(line, frames[k].ContextLine)
			}
		}
	}
	return attempted, resolved
}

// Cache opens the cache blob of an uploaded debug file as a local file, through
// the on-disk LRU. It is the resolvers' only way to read cache blobs; the
// caller closes the file.
func (s *Symbolicator) Cache(ctx context.Context, key string) (*os.File, int64, error) {
	if s.cfg.Disk == nil {
		return nil, 0, errors.New("sentryingest: no symbol cache configured")
	}
	return s.cfg.Disk.Open(ctx, key, func(ctx context.Context) (io.ReadCloser, error) { return s.blobs.Open(ctx, key) })
}

// Indexes read records lazily and return a non-match on I/O errors.
type cacheReader struct {
	io.ReaderAt
	ctx context.Context
	s   *Symbolicator
}

func (r cacheReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, off)
	if err != nil && n < len(p) {
		r.s.lookupFailed(r.ctx)
	}
	return n, err
}

func openIndex[T any](ctx context.Context, s *Symbolicator, key string, open func(io.ReaderAt, int64) (*T, error)) (*os.File, *T) {
	f, size, err := s.Cache(ctx, key)
	if err != nil {
		slog.Warn("sentryingest: open debug file", "key", key, "err", err)
		s.lookupFailed(ctx)
		return nil, nil
	}
	index, err := open(cacheReader{f, ctx, s}, size)
	if err != nil {
		f.Close()
		slog.Warn("sentryingest: read debug file", "key", key, "err", err)
		s.lookupFailed(ctx)
		return nil, nil
	}
	return f, index
}

// cacheFor looks up the cache blob key of a debug id, reusing the lookup TTL
// cache so a busy release costs one index probe per interval.
func (s *Symbolicator) cacheFor(ctx context.Context, siteID int32, kind, debugID string) (string, bool) {
	if s.cfg.DebugFiles == nil {
		return "", false
	}
	return s.lookup(ctx, "c|"+itoa32(siteID)+"|"+kind+"|"+debugID, func() (string, bool, error) {
		return s.cfg.DebugFiles.CacheFor(ctx, siteID, kind, debugID)
	})
}

// resolveFrame rewrites one frame from the map; ok is false when the map has
// no mapping at the position. line is the source line as it is in the map.
func resolveFrame(m *sourcemap.Map, f appingest.Frame, budget *stackBudget) (out appingest.Frame, line string, ok bool) {
	mp, ok := m.Lookup(max(f.Lineno-1, 0), max(f.Colno-1, 0))
	if !ok {
		return f, "", false
	}
	src := cleanSource(mp.Source)
	out = f
	out.AbsPath = budget.name(f.AbsURL, true)
	out.Filename = budget.name(src, true)
	out.Lineno = mp.Line
	out.Colno = mp.Col + 1
	if name, ok := m.ScopeName(max(f.Lineno-1, 0), max(f.Colno-1, 0)); ok {
		out.Function = clip(name, 200)
	} else if mp.HasName && mp.Name != "" {
		out.Function = clip(mp.Name, 200)
	}
	out.InApp = inAppSource(src)
	pre, cur, post := m.SourceContext(mp.Source, mp.Line, frameContextLines)
	out.PreContext, out.ContextLine, out.PostContext = budget.source(pre, cur, post)
	out.GroupLine = nil
	return out, cur, true
}

// cleanSource turns a map source name into a display path: bundler schemes
// and leading "../" go.
func cleanSource(src string) string {
	for _, p := range []string{"webpack://", "webpack-internal://", "rollup://", "file://"} {
		if rest, ok := strings.CutPrefix(src, p); ok {
			src = rest
			break
		}
	}
	src = strings.TrimLeft(src, "/")
	for strings.HasPrefix(src, "../") || strings.HasPrefix(src, "./") {
		src = strings.TrimPrefix(strings.TrimPrefix(src, "../"), "./")
	}
	return src
}

func inAppSource(src string) bool {
	return !strings.Contains(src, "node_modules") && !strings.Contains(src, "webpack/runtime")
}

// mapFor finds and loads the map for one frame: debug id first, then the
// release, dist and URL. nil means there is none.
func (s *Symbolicator) mapFor(ctx context.Context, siteID int32, ev appingest.Event, body appingest.Body, f appingest.Frame) *sourcemap.Map {
	ss, _ := s.store.(ScopeSource)
	for _, im := range body.DebugImages {
		if !strings.EqualFold(im.Type, "sourcemap") || im.CodeFile == "" || !sameScript(im.CodeFile, f.AbsURL) {
			continue
		}
		id := sourcemap.NormalizeDebugID(im.DebugID)
		if id == "" {
			continue
		}
		key, found := s.lookup(ctx, "d|"+itoa32(siteID)+"|"+id, func() (string, bool, error) {
			return s.store.MapByDebugID(ctx, siteID, id)
		})
		if found {
			var mf minifiedFn
			if ss != nil {
				mf = func(ctx context.Context) (string, bool, error) { return ss.MinifiedByDebugID(ctx, siteID, id) }
			}
			if m := s.load(ctx, key, mf); m != nil {
				return m
			}
		}
	}
	for _, name := range scriptKeys(f.AbsURL) {
		key, found := s.lookup(ctx, "u|"+itoa32(siteID)+"|"+ev.Release+"|"+ev.Dist+"|"+name, func() (string, bool, error) {
			return s.store.MapByURL(ctx, siteID, ev.Release, ev.Dist, name)
		})
		if found {
			var mf minifiedFn
			if ss != nil {
				mf = func(ctx context.Context) (string, bool, error) {
					return ss.MinifiedByURL(ctx, siteID, ev.Release, ev.Dist, name)
				}
			}
			if m := s.load(ctx, key, mf); m != nil {
				return m
			}
		}
	}
	return nil
}

func itoa32(n int32) string { return strconv.Itoa(int(n)) }

func sameScript(a, b string) bool {
	return a == b || urlPathOf(a) == urlPathOf(b)
}

// failedLookup is the key of what symbolicate notes in the context of an event.
type failedLookup struct{}

// Count failures so a resolver can distinguish a miss on this image from
// an earlier failure on a different image of the same event.
func lookupFailures(ctx context.Context) int64 {
	if failed, ok := ctx.Value(failedLookup{}).(*atomic.Int64); ok {
		return failed.Load()
	}
	return 0
}

func (s *Symbolicator) recordMiss(ctx context.Context, before int64, siteID int32, kind string, im appingest.DebugImage, at time.Time) {
	if s.cfg.Misses == nil || ctx.Err() != nil || lookupFailures(ctx) != before {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.cfg.Misses.Missing(siteID, kind, im, at)
}

func unanswered(ctx context.Context) bool {
	return ctx.Err() != nil || lookupFailures(ctx) > 0
}

func (s *Symbolicator) lookupFailed(ctx context.Context) {
	s.cfg.Stats.Add("symbolication_error", 1)
	if failed, ok := ctx.Value(failedLookup{}).(*atomic.Int64); ok {
		failed.Add(1)
	}
}

func (s *Symbolicator) lookup(ctx context.Context, cacheKey string, fn func() (string, bool, error)) (string, bool) {
	ttl := s.cfg.LookupTTL
	now := time.Now()
	if ttl > 0 {
		s.lmu.Lock()
		e, ok := s.lookups[cacheKey]
		s.lmu.Unlock()
		if ok && now.Sub(e.at) < ttl {
			return e.key, e.found
		}
	}
	key, found, err := fn()
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			slog.Warn("sentryingest: source map lookup", "err", err)
		}
		s.lookupFailed(ctx)
		return "", false
	}
	if ttl > 0 {
		s.lmu.Lock()
		if len(s.lookups) >= 10_000 {
			clear(s.lookups)
		}
		s.lookups[cacheKey] = lookupEntry{key: key, found: found, at: now}
		s.lmu.Unlock()
	}
	return key, found
}

// load returns the parsed map for a blob key, from the cache or the blob
// store, with its scope index when the minified script is available.
// Concurrent loads of one key share one read.
func (s *Symbolicator) load(ctx context.Context, key string, minified minifiedFn) *sourcemap.Map {
	if m := s.cache.get(key); m != nil {
		return m
	}
	s.lmu.Lock()
	if c, ok := s.loading[key]; ok {
		s.lmu.Unlock()
		select {
		case <-c.done:
			if c.err != nil {
				s.lookupFailed(ctx)
			}
			return c.m
		case <-ctx.Done():
			s.lookupFailed(ctx)
			return nil
		}
	}
	c := &loadCall{done: make(chan struct{})}
	s.loading[key] = c
	s.lmu.Unlock()

	var cost int64
	c.m, cost, c.err = s.read(ctx, key, minified)
	if c.err != nil {
		slog.Warn("sentryingest: load source map", "key", key, "err", c.err)
		s.lookupFailed(ctx)
	} else {
		s.cache.put(key, c.m, cost)
	}
	s.lmu.Lock()
	delete(s.loading, key)
	s.lmu.Unlock()
	close(c.done)
	return c.m
}

func (s *Symbolicator) read(ctx context.Context, key string, minified minifiedFn) (*sourcemap.Map, int64, error) {
	rc, err := s.blobs.Open(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxMapBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(raw) > maxMapBytes {
		return nil, 0, errors.New("source map too large")
	}
	m, err := sourcemap.ParseMap(raw)
	if err != nil {
		return nil, 0, err
	}
	cost := int64(len(raw)) * mapOverhead
	if minified != nil {
		sc := s.scopesFor(ctx, minified)
		m.SetScopes(sc)
		cost += sc.Bytes()
	}
	return m, cost, nil
}

// scopesFor builds the scope index of the minified script. Any failure leaves
// frames on the exact-position name: scopes only ever improve a result.
func (s *Symbolicator) scopesFor(ctx context.Context, minified minifiedFn) *sourcemap.Scopes {
	key, found, err := minified(ctx)
	if err != nil || !found {
		return nil
	}
	rc, err := s.blobs.Open(ctx, key)
	if err != nil {
		return nil
	}
	defer rc.Close()
	src, err := io.ReadAll(io.LimitReader(rc, sourcemap.MaxScopeSource+1))
	if err != nil || len(src) > sourcemap.MaxScopeSource {
		return nil
	}
	sc, err := sourcemap.BuildScopes(ctx, src)
	if err != nil {
		return nil
	}
	return sc
}

// mapCache is a byte-budgeted LRU of parsed maps keyed by blob key. A map
// larger than the whole budget is not cached.
type mapCache struct {
	mu     sync.Mutex
	budget int64
	used   int64
	order  *list.List // front = most recent
	items  map[string]*list.Element
}

type cacheItem struct {
	key  string
	m    *sourcemap.Map
	cost int64
}

func newMapCache(budget int64) *mapCache {
	return &mapCache{budget: budget, order: list.New(), items: map[string]*list.Element{}}
}

func (c *mapCache) get(key string) *sourcemap.Map {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil
	}
	c.order.MoveToFront(el)
	return el.Value.(*cacheItem).m
}

func (c *mapCache) put(key string, m *sourcemap.Map, cost int64) {
	if cost > c.budget {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&cacheItem{key: key, m: m, cost: cost})
	c.used += cost
	for c.used > c.budget {
		el := c.order.Back()
		it := el.Value.(*cacheItem)
		c.order.Remove(el)
		delete(c.items, it.key)
		c.used -= it.cost
	}
}

func (c *mapCache) size() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used
}
