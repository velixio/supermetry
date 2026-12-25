package otlpingest

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	textattrs "supermetry/internal/otlpingest/attrs"
)

// The parameterised texts are parts of keys that spans are grouped by. These are
// the plain versions of the functions, which make lists of all the parts.

var listRun = regexp.MustCompile(`\?(?:\s*,\s*\?)+`)

func plainStatement(q string) string { // of a text without literals and comments
	return clip(listRun.ReplaceAllString(strings.Join(strings.Fields(q), " "), "?"), 1000)
}

func plainPath(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if paramSegment(s) {
			parts[i] = "*"
		}
	}
	return strings.Join(parts, "/")
}

func plainURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return "", false
	}
	return textattrs.CleanText(u.Scheme + "://" + u.Host + plainPath(u.EscapedPath())), true
}

func plainName(name string) string {
	fields := strings.Fields(name)
	for i, f := range fields {
		if strings.HasPrefix(f, "/") {
			fields[i] = plainPath(f)
		} else if strings.Contains(f, "://") {
			if p, ok := plainURL(f); ok {
				fields[i] = p
			} else if strings.Contains(f, "@") {
				fields[i] = "*"
			}
		}
	}
	return clip(strings.Join(fields, " "), 200)
}

func FuzzParameteriseLikePlain(f *testing.F) {
	for _, s := range []string{
		"GET /users/42?x=1", " a  b\u00a0c\t", "/a//b/12345678/c d/é", "http://u:p@h/a/1/%2F/é?q#f", "?, ?,?\n, ? ,x ? , ", `in (?,?) "a?,  ?" ?,`,
		"\xff /\xc3/\x85 ?\u0085,?", "x://", "http://h", "http://h%FF/a", "GET http://u:p@h:port/a http://{h}/a", "?" + strings.Repeat(" , ?", 9),
	} {
		f.Add(s, uint16(1))
		f.Add(s, uint16(150))
		f.Add(s, uint16(999))
	}
	plain := regexp.MustCompile(`['0-9$]|--|/\*`)
	f.Fuzz(func(t *testing.T, s string, times uint16) {
		s = strings.Repeat(s, 1+int(times)%1000)
		if len(s) > maxURLBytes {
			return
		}
		if got, want := parameteriseName(s), plainName(s); got != want {
			t.Errorf("name %q: %q, want %q", s, got, want)
		}
		if got, want := clip(parameterisePath(s), maxDescription), clip(plainPath(s), maxDescription); got != want {
			t.Errorf("path %q: %q, want %q", s, got, want)
		}
		got, ok := parameteriseURL(s)
		want, wantOK := plainURL(s)
		if clip(got, maxDescription) != clip(want, maxDescription) || ok != wantOK {
			t.Errorf("URL %q: %q, want %q", s, got, want)
		}
		if q := plain.ReplaceAllString(s, ""); !plain.MatchString(q) {
			if got, want := parameteriseSQL(q), plainStatement(q); got != want {
				t.Errorf("statement %q: %q, want %q", q, got, want)
			}
		}
	})
}

func TestNamesWithBrokenURLs(t *testing.T) {
	for in, want := range map[string]string{
		"GET http://user:pw@db:port/x":  "GET *",
		"GET http://user:pw@db:5432~/x": "GET *",
		"url=http://user:pw@db/x":       "*",
		"GET http://user:pw@db:5432/x":  "GET http://db:5432/x",
		"GET http://{host}/x":           "GET http://{host}/x",
		"GET http://db:port/x":          "GET http://db:port/x",
		"send to me@db":                 "send to me@db",
	} {
		if got := parameteriseName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Nothing that a URL hides is seen when it is too long to be parsed.
func TestLongURLs(t *testing.T) {
	long := strings.Repeat("x", maxURLBytes)
	for in, want := range map[string]string{
		"http://user:hunter2" + long + "@h/a":               "*",
		"http://user:hunter2@h/a/" + long:                   "http://h/a/",
		"http://user:hunter2@h/a?token=hunter2/" + long:     "http://h/a",
		"http://user:hunter2@h/a%2" + long + "/b?t=hunter2": "http://h/",
	} {
		if got := parameteriseName(in); got != want {
			t.Errorf("%.40q: %q, want %q", in, got, want)
		}
	}
}
