package sentryingest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"supermetry/internal/appingest"
	"supermetry/internal/scrub"
	"supermetry/internal/textcut"
)

const (
	maxBreadcrumbs       = 100
	maxBreadcrumbBytes   = 16 << 10
	maxBreadcrumbMessage = 512
	maxBreadcrumbValue   = 256
	maxBreadcrumbData    = 10
	maxContextKeys       = 24
	maxContextValue      = 200
)

// reMethod is an HTTP method.
var reMethod = regexp.MustCompile(`^[A-Z]{1,16}$`)

// HashUser is the HMAC-SHA256 of a user id under the app's secret, the same
// MAC the writer applies to install ids. It returns nil for an empty id or
// secret.
func HashUser(secret []byte, id string) []byte {
	if id == "" || len(secret) == 0 {
		return nil
	}
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(id))
	return h.Sum(nil)
}

// groupingClip is what scrubClip returned before maskSecrets, or "" when that
// is the same as shown. See GroupingText.
func groupingClip(s string, limit int, shown string) string {
	if len(s) <= limit*4 && GroupsAsShown(s) {
		return ""
	}
	if old := textcut.Own(scrub.ClipPart(scrubText(scrub.ClipPart(s, limit*4), textGrouping), limit), s); old != shown {
		return old
	}
	return ""
}

// groupingLine is groupingClip for the source line of a frame, nil when it is the
// same as shown. The shown line can also be missing for lack of budget, or hidden
// as a part of a private key.
func groupingLine(raw, shown string) *string {
	if shown != "" && shown != "[token]" && len(raw) <= 4*maxContextLine && GroupsAsShown(raw) {
		return nil
	}
	if old := textcut.Own(scrub.ClipPart(scrubText(scrub.ClipPart(raw, 4*maxContextLine), textGrouping), maxContextLine), raw); old != shown {
		return &old
	}
	return nil
}

// scrubBudget bounds the text one event can have scrubbed, and so the time it
// takes. Text over the budget is dropped, never kept as it is. Repeated texts
// (the file name of every frame) count once.
type scrubBudget struct {
	left int
	seen map[scrubbed]string
}

type scrubbed struct {
	limit int // 0 for a path
	text  string
}

func newScrubBudget(bytes int) *scrubBudget {
	return &scrubBudget{left: bytes, seen: map[scrubbed]string{}}
}

// path charges what scrub says it read: most of a long URL never is. A needed
// text is scrubbed when nothing is left, too.
func (b *scrubBudget) path(s string, needed bool, scrub func(string) (string, int)) string {
	return b.do(scrubbed{text: s}, needed, func() (string, int) { return scrub(s) })
}

func (b *scrubBudget) clip(s string, limit int, kind textKind) string {
	return b.do(scrubbed{limit, s}, false, func() (string, int) { return scrubClipKind(s, limit, kind), min(len(s), 4*limit) })
}

func (b *scrubBudget) do(key scrubbed, needed bool, scrub func() (string, int)) string {
	if key.text == "" {
		return ""
	}
	if out, ok := b.seen[key]; ok {
		return out
	}
	if b.left <= 0 && !needed {
		return ""
	}
	out, read := scrub()
	b.left -= read
	b.seen[key] = out
	return out
}

// stackBudget is the budget of an event's frames. File names have their own,
// because grouping needs them: long source lines cannot use it up.
type stackBudget struct{ names, lines *scrubBudget }

const (
	maxStackNameBytes  = 256 << 10 // not counting the names that grouping keys read
	maxStackLineBytes  = 512 << 10
	maxBreadcrumbInput = 256 << 10
)

// newStackBudget makes a budget for one event. allNames is for events whose
// file names all have a use beyond the event page: a project rule can match any.
func newStackBudget(allNames bool) *stackBudget {
	names := maxStackNameBytes
	if allNames {
		names = math.MaxInt
	}
	return &stackBudget{names: newScrubBudget(names), lines: newScrubBudget(maxStackLineBytes)}
}

// name scrubs a file name. needed is set when the grouping key reads it.
func (b *stackBudget) name(s string, needed bool) string {
	return b.names.path(s, needed, func(s string) (string, int) {
		out, read := readURLPath(s)
		return textcut.Own(clip(appingest.ScrubFrames(out), 200), s), read
	})
}

func (b *stackBudget) line(s string) string {
	return b.lines.clip(s, maxContextLine, textCode)
}

// source scrubs the lines around a frame's position.
func (b *stackBudget) source(pre []string, cur string, post []string) ([]string, string, []string) {
	l := scrub.SourceLines{Clip: b.line}
	all := func(in []string) []string {
		var out []string
		for _, s := range in[:min(len(in), maxContextLines)] {
			out = append(out, l.Scrub(s))
		}
		return out
	}
	pre = all(pre)
	cur = l.Scrub(cur)
	return pre, cur, all(post)
}

// urlPath reduces a URL to its scrubbed path: no scheme, host, port, query or
// fragment. A value without "://" is treated as a path or module name.
func urlPath(raw string) string {
	out, _ := readURLPath(raw)
	return out
}

// readURLPath is urlPath, with the number of bytes that were scrubbed.
func readURLPath(raw string) (string, int) {
	out, read := readPathPart(raw)
	return textcut.Own(out, raw), read
}

func readPathPart(raw string) (string, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", 0
		}
		p := u.Path
		if p == "" {
			p = "/"
		}
		return scrubPathText(p)
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	return scrubPathText(raw)
}

// scrubPathText scrubs a path and cuts it to 512 bytes. A long one (a data URL)
// is scrubbed only as far as the result needs; the result is the same. read is the
// number of bytes that were scrubbed.
func scrubPathText(p string) (out string, read int) {
	const limit = 512
	for n := 8 * limit; n < len(p) && n < scrub.MaxInput; n *= 4 {
		out := scrubText(cutUTF8(p, n), textPath)
		read += n
		if len(out) >= 3*limit { // the end may hold a part of a match
			return clip(out, limit), read
		}
	}
	return clip(scrubText(p, textPath), limit), read + min(len(p), scrub.MaxInput)
}

var requestHeaderAllow = map[string]struct{}{
	"content-type": {}, "content-length": {}, "accept": {}, "accept-language": {},
}

// ScrubRequest builds the stored request from a Sentry request interface. It
// keeps the method, the URL path and a few harmless headers. Cookies,
// credentials, query strings, bodies, env (REMOTE_ADDR) and the user agent
// are dropped. It returns nil when nothing is left.
func ScrubRequest(raw map[string]any) *appingest.Request {
	if raw == nil {
		return nil
	}
	r := &appingest.Request{}
	if u, ok := raw["url"].(string); ok {
		r.Path = urlPath(u)
	}
	if m, ok := raw["method"].(string); ok {
		m = strings.ToUpper(clip(m, 16))
		if reMethod.MatchString(m) {
			r.Method = m
		}
	}
	for k, v := range headerPairs(raw["headers"]) {
		k = strings.ToLower(k)
		if _, ok := requestHeaderAllow[k]; ok {
			if r.Headers == nil {
				r.Headers = map[string]string{}
			}
			r.Headers[k] = scrubClip(v, 120)
		}
	}
	if r.Path == "" && r.Method == "" && len(r.Headers) == 0 {
		return nil
	}
	return r
}

// headerPairs reads headers sent as an object or as a list of [name, value].
func headerPairs(v any) map[string]string {
	out := map[string]string{}
	switch h := v.(type) {
	case map[string]any:
		for k, val := range h {
			if s, ok := val.(string); ok {
				out[k] = s
			}
		}
	case []any:
		for _, pair := range h {
			if p, ok := pair.([]any); ok && len(p) == 2 {
				k, _ := p[0].(string)
				val, _ := p[1].(string)
				if k != "" {
					out[k] = val
				}
			}
		}
	}
	return out
}

// sensitiveKey are parts of the names whose values are dropped from breadcrumbs,
// contexts, logs and metrics, besides the names of secrets (scrub.SecretName).
var sensitiveKey = []string{"auth", "cookie", "password", "passwd", "secret", "token", "email", "ip_address", "apikey", "api_key", "session", "credential", "username", "geo"}

func isSensitiveKey(k string) bool {
	lower := strings.ToLower(k)
	for _, s := range sensitiveKey {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return scrub.SecretName(k)
}

// scalar converts a decoded JSON scalar; ok is false for objects and arrays.
func scalar(v any, limit int, text func(string, int) string) (any, bool) {
	switch t := v.(type) {
	case string:
		return text(t, limit), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case float64:
		return t, true
	case bool:
		return t, true
	}
	return nil, false
}

func isURLKey(k string) bool {
	switch strings.ToLower(k) {
	case "url", "from", "to", "href", "uri", "referrer":
		return true
	}
	return false
}

// scrubBreadcrumbs keeps the newest 100 breadcrumbs within 16 KiB of JSON.
// Each keeps type, category, level, timestamp, a scrubbed message and up to
// ten scalar data values (URLs reduced to paths, sensitive keys dropped).
func scrubBreadcrumbs(in []any) []appingest.Breadcrumb {
	var rev []appingest.Breadcrumb
	size := 2
	budget := newScrubBudget(maxBreadcrumbInput)
	text := func(s string, limit int) string { return budget.clip(s, limit, textProse) }
	for i := len(in) - 1; i >= 0 && len(rev) < maxBreadcrumbs; i-- {
		m, ok := in[i].(map[string]any)
		if !ok {
			continue
		}
		if budget.left <= 0 {
			break
		}
		b := appingest.Breadcrumb{
			Type:     clip(str(m["type"]), 32),
			Category: clip(str(m["category"]), 64),
			Level:    clip(str(m["level"]), 16),
			Message:  text(str(m["message"]), maxBreadcrumbMessage),
		}
		if ts, ok := parseTime(m["timestamp"]); ok {
			b.Timestamp = float64(ts.UnixMilli()) / 1000
		}
		if d, ok := m["data"].(map[string]any); ok {
			keys := make([]string, 0, len(d))
			for k := range d {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if len(b.Data) >= maxBreadcrumbData || isSensitiveKey(k) {
					continue
				}
				if u, ok := d[k].(string); ok && isURLKey(k) {
					if b.Data == nil {
						b.Data = map[string]any{}
					}
					b.Data[clip(k, 48)] = budget.path(u, false, readURLPath)
					continue
				}
				field := func(s string, limit int) string {
					if scrub.VersionField(k, s) {
						return clip(s, limit)
					}
					return text(s, limit)
				}
				if v, ok := scalar(d[k], maxBreadcrumbValue, field); ok {
					if b.Data == nil {
						b.Data = map[string]any{}
					}
					b.Data[clip(k, 48)] = v
				}
			}
		}
		raw, err := json.Marshal(b)
		if err != nil || size+len(raw)+1 > maxBreadcrumbBytes {
			break
		}
		size += len(raw) + 1
		rev = append(rev, b)
	}
	out := make([]appingest.Breadcrumb, len(rev))
	for i, b := range rev {
		out[len(rev)-1-i] = b
	}
	return out
}

var contextAllow = map[string]struct{}{
	"os": {}, "device": {}, "runtime": {}, "app": {}, "browser": {}, "culture": {},
	"trace": {}, "gpu": {}, "chrome": {}, "node": {}, "response": {},
}

// scrubContexts keeps the known device, OS, runtime and app contexts with
// scalar values only. Free-form contexts, names (device.name), IPs and emails
// are dropped.
func scrubContexts(in map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for name, v := range in {
		if _, ok := contextAllow[name]; !ok {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		ctx := map[string]any{}
		for _, k := range keys {
			if len(ctx) >= maxContextKeys || isSensitiveKey(k) || (k == "name" && name == "device") {
				continue
			}
			if val, ok := scalar(m[k], maxContextValue, func(s string, limit int) string { return scrub.Field(k, s, limit) }); ok {
				if s, isStr := val.(string); isStr {
					val = strings.TrimSpace(s)
				}
				ctx[clip(k, 48)] = val
			}
		}
		if len(ctx) > 0 {
			out[name] = ctx
		}
	}
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// IsSensitiveKey reports whether an attribute key names a credential, cookie,
// address or similar value that must never be stored.
func IsSensitiveKey(k string) bool { return isSensitiveKey(k) }
