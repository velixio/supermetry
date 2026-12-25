// Package scrub removes personal data and secrets from the texts of app reports
// and knows which names are those of secrets. Every way in uses it.
package scrub

import (
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"

	"supermetry/internal/textcut"
)

// MaxInput is how many bytes of a text are scrubbed. The rest is cut off.
const MaxInput = 64 << 10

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
)

// Kind says what a text is, which decides what is masked in it.
type Kind int

const (
	Prose    Kind = iota
	Code          // a line of source code
	Frame         // a line of a stack trace, where numbers and long names are positions and functions
	Path          // a path or module name: "/home/x" may be a route, and it is part of grouping keys
	Grouping      // what the scrubber made before it knew maskSecrets and versions: grouping keys are computed from it, never store or log it
)

// GroupsAsShown reports, cheaply, that s scrubbed as Grouping and as Prose is the same.
func GroupsAsShown(s string) bool {
	has := look(s)
	return !has.secretWord && !has.ipv6() && !has.ipv4() && !(has.at && hasPackageRef(s)) &&
		!(has.digits >= shortestLayout && reCardShape.MatchString(s))
}

// OnText is told the texts that are scrubbed. Tests only.
var OnText func(string)

// Text removes personal data and secrets from a text: JWTs, bearer tokens,
// "password=..." pairs, well-known API key shapes, emails, UUIDs, IPs, card
// numbers (Luhn-valid), home-directory names, long token-like strings and long
// digit runs. The values of secret-looking names are masked in quotes and in
// JSON, YAML, environment and query style too (see maskSecrets). Input beyond
// 64 KiB is cut first. Versions that look like an email or IP address stay where
// that is certain, see versions.go.
func Text(s string, kind Kind) string {
	if len(s) > MaxInput {
		s = CutUTF8(s, MaxInput)
	}
	if OnText != nil {
		OnText(s)
	}
	// Each pattern only runs on a text that has what it cannot match without.
	// That is true for few texts, and saves most of the time. None of the
	// replacements adds any of these signs.
	has := look(s)
	shown := kind == Prose || kind == Code || kind == Frame
	if shown && has.secretWord {
		s = maskSecrets(s, kind != Prose)
	}
	if has.jwt {
		s = reJWT.ReplaceAllString(s, "[token]")
	}
	if has.bearer {
		s = reBearer.ReplaceAllString(s, "[token]")
	}
	if has.secretWord && has.assign {
		switch kind {
		case Prose:
			s = maskPairs(s)
		case Path, Grouping:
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
	if has.dashes >= 4 && kind != Frame {
		s = reUUID.ReplaceAllString(s, "[uuid]")
	}
	if kind != Path && kind != Frame {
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
	if kind == Frame {
		return s
	}
	if shown && has.digits >= shortestLayout {
		s = scrubCards(s)
	} else if has.digits >= 13 {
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

// CutUTF8 cuts s to at most limit bytes, on a rune boundary. It returns a part of s, for
// texts that are read further. What an event keeps goes through Clip.
func CutUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// Clip cuts s to limit bytes on a rune boundary and drops NULs. A shorter result
// is a copy: the event keeps it, and must not keep the whole of s with it.
func Clip(s string, limit int) string { return textcut.Own(ClipPart(s, limit), s) }

// ClipPart is Clip without the copy.
func ClipPart(s string, limit int) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return CutUTF8(s, limit)
}

// ClipProse scrubs and clips free text.
func ClipProse(s string, limit int) string { return ClipKind(s, limit, Prose) }

// cutMargin is longer than the part of an email address, a key or a token that
// no pattern knows once its end is cut off.
const cutMargin = 256

// ClipKind cuts the text to four times the limit before it is scrubbed. A
// secret at that cut may no longer look like one, so the end is dropped.
func ClipKind(s string, limit int, kind Kind) string {
	in := ClipPart(s, limit*4)
	out := Text(in, kind)
	if len(in) < len(s) && len(in) > limit*4-utf8.UTFMax {
		out = CutUTF8(out, max(len(out)-min(3*limit, cutMargin), 0))
	}
	return textcut.Own(ClipPart(out, limit), s)
}
