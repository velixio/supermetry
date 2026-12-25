package otlpingest

import (
	"bytes"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	textattrs "supermetry/internal/otlpingest/attrs"
)

// Parameterisation here is written from the behaviour the plan describes
// (literals become "?", variable path segments become "*"); it is not derived
// from any other project's normaliser.

// Texts can be megabytes, of which little is kept. The functions below stop as
// soon as the kept part is certain, and make no list of all the parts.

// maxURLBytes is the longest URL that is parsed; longer ones lose the end of
// their path first.
const maxURLBytes = 64 << 10

// maxStatement is where a statement ends that is cut to maxDescription. A later
// placeholder can still take back a comma and a space.
const maxStatement = maxDescription + 4

// statement collects a parameterised SQL statement. White space becomes single
// spaces, and a list of placeholders becomes one.
type statement struct {
	b     []byte
	space bool // before the next character
}

func (s *statement) add(text string) {
	for len(text) > 0 && len(s.b) < maxStatement {
		r, n := utf8.DecodeRuneInString(text)
		if unicode.IsSpace(r) {
			s.space = len(s.b) > 0
		} else {
			if r == '?' {
				list, ok := bytes.CutSuffix(bytes.TrimSuffix(s.b, []byte(" ")), []byte(","))
				if list = bytes.TrimSuffix(list, []byte(" ")); ok && bytes.HasSuffix(list, []byte("?")) {
					s.b, s.space = list, false
					text = text[n:]
					continue
				}
			}
			if s.space {
				s.b, s.space = append(s.b, ' '), false
			}
			s.b = append(s.b, text[:n]...)
		}
		text = text[n:]
	}
}

// parameteriseSQL replaces string and numeric literals with "?", drops
// comments and collapses literal lists, so a stored statement never holds a
// value from the application's data.
func parameteriseSQL(q string) string {
	var b statement
	n := len(q)
	for i := 0; i < n && len(b.b) < maxStatement; {
		c := q[i]
		switch {
		case c == '\'':
			i++
			for i < n {
				if q[i] == '\'' {
					if i+1 < n && q[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.add("?")
		case c == '-' && i+1 < n && q[i+1] == '-':
			for i < n && q[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && q[i+1] == '*':
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				i = n
			} else {
				i += end + 4
			}
		case c == '$' && i+1 < n && q[i+1] == '$':
			end := strings.Index(q[i+2:], "$$")
			if end < 0 {
				i = n
			} else {
				i += end + 4
			}
			b.add("?")
		case c >= '0' && c <= '9' && !prevIdent(q, i):
			for i < n && (isDigit(q[i]) || q[i] == '.' || q[i] == 'e' || q[i] == 'E' || q[i] == 'x' || (q[i] >= 'a' && q[i] <= 'f') || (q[i] >= 'A' && q[i] <= 'F')) {
				i++
			}
			b.add("?")
		case c == '"':
			// quoted identifier: keep as is
			j := i + 1
			for j < n && q[j] != '"' {
				j++
			}
			if j < n {
				j++
			}
			b.add(q[i:j])
			i = j
		default:
			_, size := utf8.DecodeRuneInString(q[i:])
			b.add(q[i : i+size])
			i += size
		}
	}
	return clip(string(b.b), maxDescription)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func prevIdent(s string, i int) bool {
	if i == 0 {
		return false
	}
	p := s[i-1]
	return p == '_' || p == '$' || (p >= 'a' && p <= 'z') || (p >= 'A' && p <= 'Z') || p >= 0x80
}

// paramSegment reports whether a path segment looks like a value (an id, a
// uuid, a token, an address) rather than a route word.
func paramSegment(s string) bool {
	if s == "" {
		return false
	}
	allDigits, allHex, hasDigit := true, true, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		d := isDigit(c)
		hasDigit = hasDigit || d
		if !d {
			allDigits = false
		}
		if !d && !(c >= 'a' && c <= 'f') && !(c >= 'A' && c <= 'F') && c != '-' {
			allHex = false
		}
		if c == '@' || c == '%' || c == ':' {
			return true
		}
	}
	switch {
	case allDigits:
		return true
	case allHex && len(s) >= 8:
		return true // hex ids and uuids
	case len(s) >= 20 && hasDigit:
		return true // long mixed tokens
	}
	return false
}

// parameterisePath replaces variable segments of a URL path with "*" and
// drops any query or fragment. A long path ends after maxDescription bytes or
// more.
func parameterisePath(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	var b strings.Builder
	first := true
	for s := range strings.SplitSeq(p, "/") {
		if !first {
			b.WriteByte('/')
		}
		first = false
		if paramSegment(s) {
			s = "*"
		}
		b.WriteString(s[:min(len(s), maxDescription+utf8.UTFMax)])
		if b.Len() > maxDescription {
			break
		}
	}
	return b.String()
}

// parameteriseURL reduces a URL to scheme://host/path with variable segments
// replaced; user info, query and fragment are dropped. ok is false when raw is
// not an absolute URL.
func parameteriseURL(raw string) (string, bool) {
	if len(raw) > maxURLBytes {
		// Between two segments, so that nothing is cut in half: of a part of the
		// user info it could not be told what it is.
		raw = raw[:strings.LastIndexByte(raw[:maxURLBytes], '/')+1]
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return "", false
	}
	// url.Parse decodes %FF in a host name.
	return textattrs.CleanText(u.Scheme + "://" + u.Host + parameterisePath(u.EscapedPath())), true
}

// parameteriseName parameterises a span name that may embed a path ("GET
// /users/42?x=1"): words stay, path tokens lose variable segments. What looks like
// a URL and is none, such as http://{host}/x, stays too, but not with an "@": there
// can be user info in front of it.
func parameteriseName(name string) string {
	var b strings.Builder
	for f := range strings.FieldsSeq(name) {
		if strings.HasPrefix(f, "/") {
			f = parameterisePath(f)
		} else if strings.Contains(f, "://") {
			if p, ok := parameteriseURL(f); ok {
				f = p
			} else if len(f) > maxURLBytes || strings.Contains(f, "@") {
				f = "*"
			}
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(f[:min(len(f), maxName+utf8.UTFMax)])
		if b.Len() > maxName {
			break
		}
	}
	return clip(b.String(), maxName)
}

// clip makes s storable and cuts it to at most max bytes on a rune boundary. A cut text is a copy, so
// it does not keep the whole one in memory.
func clip(s string, max int) string {
	s = textattrs.CleanText(s)
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.Clone(s[:cut])
}
