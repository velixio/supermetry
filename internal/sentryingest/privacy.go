package sentryingest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"supermetry/internal/appingest"
	"supermetry/internal/textcut"
)

const (
	maxScrubInput        = 64 << 10
	maxBreadcrumbs       = 100
	maxBreadcrumbBytes   = 16 << 10
	maxBreadcrumbMessage = 512
	maxBreadcrumbValue   = 256
	maxBreadcrumbData    = 10
	maxContextKeys       = 24
	maxContextValue      = 200
)

var (
	reJWT       = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`)
	reBearer    = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	reSecretKV  = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|authorization|auth)\b\s*[:=]\s*(?:(?:bearer|basic)\s+)?[^\s,;&"']+`)
	rePrefixKey = regexp.MustCompile(`\b(?:(?:sk|pk|rk)_(?:live|test)_[A-Za-z0-9]{8,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{10,}|AIza[0-9A-Za-z_-]{30,})`)
	reEmail     = regexp.MustCompile(`[A-Za-z0-9._%+'-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	reUUID      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reIPv4      = regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`)
	reIPv6      = regexp.MustCompile(`(?i)(?:\b|:)(?:[0-9a-f]{0,4}:){2,7}[0-9a-f]{0,4}\b`)
	reCard      = regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`)
	reHomeUnix  = regexp.MustCompile(`(?:/home|/Users)/[^/\s:'"()\[\]]+`)
	reHomeWin   = regexp.MustCompile(`(?i)[A-Za-z]:\\users\\[^\\\s:'"()\[\]]+`)
	reLongToken = regexp.MustCompile(`\b[A-Za-z0-9_-]{32,}\b`)
	reLongDigit = regexp.MustCompile(`\d{6,}`)
	reMethod    = regexp.MustCompile(`^[A-Z]{1,16}$`)
)

// ScrubText removes personal data and secrets from free text: JWTs, bearer
// tokens, "password=..." pairs, well-known API key shapes, emails, UUIDs, IPs,
// card numbers (Luhn-valid), home-directory names, long token-like strings and
// long digit runs. The values of secret-looking names are masked in quotes and
// in JSON, YAML, environment and query style too (see maskSecrets). Input beyond
// 64 KiB is cut first. Versions that look like an email or IP address stay where
// that is certain, see versions.go.
func ScrubText(s string) string { return textcut.Own(scrubText(s, textProse), s) }

// GroupingText is the text a message or an exception value groups by. Grouping
// keys are computed from what the scrubber made before it knew maskSecrets and versions, so
// that existing issues keep their events. The result must only be hashed, never
// stored or logged.
func GroupingText(s string) string { return textcut.Own(scrubText(s, textGrouping), s) }

// GroupsAsShown reports, cheaply, that GroupingText and ScrubText are the same
// for s.
func GroupsAsShown(s string) bool {
	has := look(s)
	return !has.secretWord && !has.ipv6() && !has.ipv4() && !(has.at && hasPackageRef(s))
}

type textKind int

const (
	textProse    textKind = iota
	textCode              // a line of source code
	textFrame             // a line of a stack trace, where numbers and long names are positions and functions
	textPath              // a path or module name: "/home/x" may be a route, and it is part of grouping keys
	textGrouping          // see GroupingText
)

// onScrub is told the texts that are scrubbed. Tests only.
var onScrub func(string)

func scrubText(s string, kind textKind) string {
	if len(s) > maxScrubInput {
		s = cutUTF8(s, maxScrubInput)
	}
	if onScrub != nil {
		onScrub(s)
	}
	// Each pattern only runs on a text that has what it cannot match without.
	// That is true for few texts, and saves most of the time. None of the
	// replacements adds any of these signs.
	has := look(s)
	shown := kind == textProse || kind == textCode || kind == textFrame
	if shown && has.secretWord {
		s = maskSecrets(s, kind != textProse)
	}
	if has.jwt {
		s = reJWT.ReplaceAllString(s, "[token]")
	}
	if has.bearer {
		s = reBearer.ReplaceAllString(s, "[token]")
	}
	if has.secretWord && has.assign {
		switch kind {
		case textProse:
			s = maskPairs(s)
		case textPath, textGrouping:
			s = reSecretKV.ReplaceAllString(s, "$1=[token]")
		}
	}
	if has.keyPrefix {
		s = rePrefixKey.ReplaceAllString(s, "[token]")
	}
	if has.at {
		if shown {
			s = scrubEmails(s)
		} else {
			s = reEmail.ReplaceAllString(s, "[email]")
		}
	}
	if has.dashes >= 4 && kind != textFrame {
		s = reUUID.ReplaceAllString(s, "[uuid]")
	}
	if kind != textPath && kind != textFrame {
		if has.homeUnix {
			s = reHomeUnix.ReplaceAllString(s, "~")
		}
		if has.homeWin {
			s = reHomeWin.ReplaceAllString(s, "~")
		}
	}
	if has.ipv4() {
		if shown {
			s = scrubIPv4(s)
		} else {
			s = reIPv4.ReplaceAllString(s, "[ip]")
		}
	}
	if has.ipv6() {
		if shown {
			s = scrubIPv6Shown(s)
		} else {
			s = scrubIPv6(s)
		}
	}
	if kind == textFrame {
		return s
	}
	if has.digits >= 13 {
		s = reCard.ReplaceAllStringFunc(s, func(m string) string {
			if luhn(m) {
				return "[card]"
			}
			return m
		})
	}
	if has.wordRun >= 32 {
		s = reLongToken.ReplaceAllStringFunc(s, func(m string) string {
			if strings.ContainsAny(m, "0123456789") && strings.ContainsAny(m, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
				return "[token]"
			}
			return m
		})
	}
	if has.digitRun >= 6 {
		s = reLongDigit.ReplaceAllString(s, "[num]")
	}
	return s
}

// signs are the parts of a text that the patterns above cannot match without.
type signs struct {
	digits, digitRun, wordRun, dots, colons, dashes                          int
	at, assign, scope, jwt, bearer, secretWord, keyPrefix, homeUnix, homeWin bool
}

func (h signs) ipv4() bool { return h.dots >= 3 && h.digits >= 4 }

func (h signs) ipv6() bool { return h.colons >= 4 || h.scope }

func look(s string) signs {
	var h signs
	digitRun, wordRun := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		digit := c >= '0' && c <= '9'
		if digit {
			h.digits++
			digitRun++
			h.digitRun = max(h.digitRun, digitRun)
		} else {
			digitRun = 0
		}
		if isWord(c) || c == '-' {
			wordRun++
			h.wordRun = max(h.wordRun, wordRun)
		} else {
			wordRun = 0
		}
		switch c {
		case '.':
			h.dots++
		case ':':
			h.colons++
			h.assign = true
		case '=':
			h.assign = true
		case '-':
			h.dashes++
		case '@':
			h.at = true
		}
	}
	h.scope = h.colons >= 2 && strings.Contains(s, "::")
	h.jwt = strings.Contains(s, "eyJ")
	h.homeUnix = strings.Contains(s, "/home/") || strings.Contains(s, "/Users/")
	h.keyPrefix = containsAny(s, "_live_", "_test_", "gh", "AKIA", "xox", "AIza")
	fold := strings.ToLower(s)
	if strings.Contains(s, "\u017f") { // the (?i) patterns take this letter for an s
		fold = strings.ReplaceAll(fold, "\u017f", "s")
	}
	h.bearer = containsAny(fold, "bearer", "basic")
	h.homeWin = strings.Contains(fold, `:\users\`)
	h.secretWord = containsAny(fold, "pass", "pwd", "secret", "token", "key", "auth", "cookie")
	return h
}

func containsAny(s string, parts ...string) bool {
	for _, p := range parts {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func scrubIPv6(s string) string {
	return reIPv6.ReplaceAllStringFunc(s, func(m string) string {
		if isIPv6(m) {
			return "[ip]"
		}
		return m
	})
}

// scrubIPv6Shown is scrubIPv6 without the names that only look like an address:
// Cart::add, my_app::cart, a::b. An address does not touch another word and has
// a digit, or more groups than such a name.
func scrubIPv6Shown(s string) string {
	var out strings.Builder
	done := 0
	for _, loc := range reIPv6.FindAllStringIndex(s, -1) {
		m := s[loc[0]:loc[1]]
		if loc[0] > 0 && isWord(s[loc[0]-1]) || loc[1] < len(s) && isWord(s[loc[1]]) ||
			!strings.ContainsAny(m, "0123456789") && strings.Count(m, ":") < 4 || !isIPv6(m) {
			continue
		}
		out.WriteString(s[done:loc[0]])
		out.WriteString("[ip]")
		done = loc[1]
	}
	if done == 0 {
		return s
	}
	return out.String() + s[done:]
}

func isIPv6(m string) bool {
	if strings.HasPrefix(m, ":") && !strings.HasPrefix(m, "::") {
		return false
	}
	if strings.Count(m, ":") < 4 && !strings.Contains(m, "::") {
		return false
	}
	_, err := netip.ParseAddr(m)
	return err == nil
}

func luhn(s string) bool {
	sum, double, n := 0, false, 0
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		d := int(c - '0')
		if double {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
		n++
	}
	return n >= 13 && sum%10 == 0
}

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

// cutUTF8 returns a part of s, for texts that are read further. What an event
// keeps goes through clip.
func cutUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// clip cuts s to limit bytes on a rune boundary and drops NULs. A shorter result
// is a copy: the event keeps it, and must not keep the whole of s with it.
func clip(s string, limit int) string { return textcut.Own(clipPart(s, limit), s) }

// clipPart is clip without the copy.
func clipPart(s string, limit int) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return cutUTF8(s, limit)
}

// scrubClip scrubs and clips free text.
func scrubClip(s string, limit int) string { return scrubClipKind(s, limit, textProse) }

// cutMargin is longer than the part of an email address, a key or a token that
// no pattern knows once its end is cut off.
const cutMargin = 256

// scrubClipKind cuts the text to four times the limit before it is scrubbed. A
// secret at that cut may no longer look like one, so the end is dropped.
func scrubClipKind(s string, limit int, kind textKind) string {
	in := clipPart(s, limit*4)
	out := scrubText(in, kind)
	if len(in) < len(s) && len(in) > limit*4-utf8.UTFMax {
		out = cutUTF8(out, max(len(out)-min(3*limit, cutMargin), 0))
	}
	return textcut.Own(clipPart(out, limit), s)
}

// groupingClip is what scrubClip returned before maskSecrets, or "" when that
// is the same as shown. See GroupingText.
func groupingClip(s string, limit int, shown string) string {
	if len(s) <= limit*4 && GroupsAsShown(s) {
		return ""
	}
	if old := textcut.Own(clipPart(scrubText(clipPart(s, limit*4), textGrouping), limit), s); old != shown {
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
	if old := textcut.Own(clipPart(scrubText(clipPart(raw, 4*maxContextLine), textGrouping), maxContextLine), raw); old != shown {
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
	l := sourceLines{clip: b.line}
	all := func(in []string) []string {
		var out []string
		for _, s := range in[:min(len(in), maxContextLines)] {
			out = append(out, l.scrub(s))
		}
		return out
	}
	pre = all(pre)
	cur = l.scrub(cur)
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
	for n := 8 * limit; n < len(p) && n < maxScrubInput; n *= 4 {
		out := scrubText(cutUTF8(p, n), textPath)
		read += n
		if len(out) >= 3*limit { // the end may hold a part of a match
			return clip(out, limit), read
		}
	}
	return clip(scrubText(p, textPath), limit), read + min(len(p), maxScrubInput)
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

var sensitiveKey = []string{"auth", "cookie", "password", "passwd", "secret", "token", "email", "ip_address", "apikey", "api_key", "session", "credential", "username", "geo"}

func isSensitiveKey(k string) bool {
	k = strings.ToLower(k)
	for _, s := range sensitiveKey {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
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
					if VersionField(k, s) {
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
			if val, ok := scalar(m[k], maxContextValue, func(s string, limit int) string { return scrubField(k, s, limit) }); ok {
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
