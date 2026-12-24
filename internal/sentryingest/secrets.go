package sentryingest

import (
	"regexp"
	"strings"
	"unicode"

	"supermetry/internal/appingest"
	"supermetry/internal/textcut"
)

// This file masks the values that stand next to a secret-looking name, as they
// appear in messages, logs, JSON, YAML, environment files, URL queries and
// lines of source code: password='x', "api_key": "x", DB_PASSWORD=x.

var (
	secretName = regexp.MustCompile(`(?i)(?:(?:password|passwd|passphrase|pwd)(?:[_-]?(?:confirmation|confirm|hash|digest|value))?|` +
		`secret(?:[_-]?access)?(?:[_-]?key)?(?:[_-]?base)?|token(?:[_-]?(?:value|secret))?|` +
		`api[_-]?(?:key|token|secret)|access[_-]?key(?:[_-]?id)?|(?:private|signing|encryption)[_-]?key|authorization|auth|cookies?)`)
	// plainName are the names reSecretKV handles when they stand alone.
	plainName = regexp.MustCompile(`(?i)^(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|authorization|auth)$`)

	separator      = regexp.MustCompile(`^\s*(?::=|=>|={1,3}|!={1,2}|:|\|\||\?\?=?)\s*`)
	typeAnnotation = regexp.MustCompile(`^[A-Za-z_][\w.<>\[\]| ]{0,40}=\s*`)
	stringPrefix   = regexp.MustCompile(`^(?i:[bruf]{1,2}|@|\$)`)

	bareValue   = regexp.MustCompile("^(?:(?i:bearer|basic)\\s+)?[^\\s,;&\"'`]+")
	scheme      = regexp.MustCompile(`^(?i:bearer|basic)\s+`)
	expression  = regexp.MustCompile(`^[A-Za-z_$][\w$]*(?:(?:\.|\?\.|::|->)[A-Za-z_$][\w$]*)*`)
	placeholder = regexp.MustCompile(`^(?i:(?:bearer|basic|token)\s+)?(?:\[[a-z ]+\]|\*+|\$\{[^{}]*\}|#?\{[^{}]*\}|\{\{[^{}]*\}\}|%(?:\(\w+\))?[sdvqw]|\$\d+|\$[A-Z_]+|<[^<>]*>|\?)$`)
	scopeName   = regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|authorization|auth)::`)

	configLine = regexp.MustCompile(`^(?:(?:export|set|env|ENV|declare(?: -x)?|-)\s+)?[\w.\-\[\]]+[=:]\S+(?:\s+[\w.\-]+=\S+)*$`)
	// propertyLine is a line such as "spring.datasource.password = x". A field of
	// an object (self.db.password) has the same form in some languages.
	propertyLine  = regexp.MustCompile(`^\s*[a-z][\w-]*(?:\.[\w-]+){2,}\s*[=:]\s*[^\s;,(){}]+\s*$`)
	commandOption = regexp.MustCompile(`\s--?[A-Za-z]`)
	// blockLine is a line of a PEM block: base64, a header, or nothing.
	blockLine = regexp.MustCompile(`^[\s#*/|>]*(?:[A-Za-z0-9+/=]*|(?:Proc-Type|DEK-Info): .*)\s*$`)
	// callWord are the values with a digit that calls take next to a name: hash
	// functions, types and limits.
	callWord = regexp.MustCompile(`(?i)^(?:(?:sha|md|aes|hmac|bcrypt|argon|scrypt|pbkdf|ripemd|blake|crc|xxh|[rhep]s\d|sm\d|utf)[\w./-]*|(?:u?int|float|varchar|char|string|text)\d+|\w+:\d+)$`)

	keyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)`)
)

// valueWords are what code and messages put after such a name when there is no
// secret: literals and type names.
var valueWords = map[string]struct{}{
	"null": {}, "nil": {}, "none": {}, "undefined": {}, "true": {}, "false": {}, "empty": {}, "missing": {},
	"string": {}, "str": {}, "bytes": {}, "byte": {}, "any": {}, "int": {}, "number": {}, "boolean": {}, "bool": {}, "unknown": {}, "optional": {},
}

// maskSecrets replaces the values of secret-looking names with "[token]". code
// says that s is a line of source code, where an unquoted value is usually an
// expression (password = getPassword()) and stays readable. In a string of that
// line, on a configuration line and in other text every value is masked. Plain
// "password=x" pairs of other text are left to reSecretKV. The work is linear in s.
func maskSecrets(s string, code bool) string {
	if strings.Contains(s, "PRIVATE KEY") {
		s = keyBlock.ReplaceAllString(s, "[token]")
	}
	var out strings.Builder
	done := 0    // s[:done] is in out
	before := -1 // where the value of the last name starts that was not masked here
	line := codeLine{s: s}
	mask := func(from, to int) {
		out.WriteString(s[done:from])
		out.WriteString("[token]")
		done = to
	}
	for at := 0; at < len(s); {
		loc := secretName.FindStringIndex(s[at:])
		if loc == nil {
			break
		}
		start, end := at+loc[0], at+loc[1]
		at = end
		if !nameEnds(s, start, end) || start > 0 && s[start-1] == '[' && end < len(s) && s[end] == ']' {
			continue // the second is a placeholder: [token]
		}
		name := s[start:end]
		i := end
		for i < len(s) && s[i] >= '0' && s[i] <= '9' { // password2
			i++
		}
		afterDigits := i
		if n := quoteAt(s, i); n > 0 {
			i += n
		}
		quoted := i > afterDigits
		if i < len(s) && s[i] == ']' {
			i++
		}
		if i+1 < len(s) && (s[i] == '?' || s[i] == '!') && s[i+1] == ':' {
			i++
		}
		if scoped(s[i:]) {
			continue // Auth::login()
		}
		sep := separator.FindString(s[i:])
		if sep == "" && quoted {
			if open, from, to := callValue(s, start, end, i); from > open {
				mask(open, from)
				at = to
				continue
			}
		}
		if sep == "" && quoted && listSeparates(s, start, end) {
			if n := i + spaces(s[i:]); n < len(s) && s[n] == ',' {
				sep = s[i : n+1+spaces(s[n+1:])]
			}
		}
		if sep == "" {
			continue
		}
		i += len(sep)
		op := strings.TrimSpace(sep)
		if op == ":" {
			if n := len(typeAnnotation.FindString(s[i:])); n > 0 && quoteWithPrefix(s, i+n) > 0 {
				i += n // password: string = "x"
			}
		}
		if code && line.closes(i) {
			continue // "password: " + x
		}
		if next := maskQuoted(s, i, name, mask); next > 0 {
			at = next
			continue
		}
		if op == "," || op == "||" || strings.HasPrefix(op, "??") {
			continue // only a literal is a value here
		}
		inString := code && line.inString(i)
		if code && !inString {
			tight := len(sep) == len(op) // name=value, without spaces
			at = maskCodeValue(s, start, i, op, name, tight, tight && line.config() || line.property(), mask)
			continue
		}
		if !code && plainName.MatchString(name) && !quoted && afterDigits == end && wordAlone(s, start, end) {
			// reSecretKV masks it, unless it takes this name for the value of the
			// one before: "secret: api_key: x".
			inner := before >= 0 && start >= before && !strings.ContainsAny(scheme.ReplaceAllString(s[before:start], ""), " \t\r\n,;&\"'")
			before = i
			if !inner {
				continue
			}
		}
		value := bareValue.FindString(s[i:])
		if value == "" || isBarePlaceholder(value) || isValueWord(value) || !hasContent(value) {
			continue
		}
		if strings.HasPrefix(strings.ToLower(name), "cookie") {
			if strings.Contains(value, "=") { // Cookie: a=1; b=2
				value = s[i:]
				if n := strings.IndexAny(value, "\n\"'`"); n >= 0 {
					value = value[:n]
				}
			}
		}
		// In "pwd:auth = x" the value found holds the name of the next one.
		to := i + len(value)
		tail := max(i, to-32)
		if all := secretName.FindAllStringIndex(s[tail:to], -1); len(all) > 0 {
			last := all[len(all)-1]
			rest := s[tail+last[1] : to]
			if strings.Trim(rest, ":=") == "" && (rest != "" || separator.MatchString(s[to:])) {
				to = tail + last[0]
				before = to
			}
		}
		if to > i {
			mask(i, to)
		}
		at = to
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// maskQuoted masks the string literal at i, or the literals of a list there,
// and returns the index after it, or 0 when there is no literal.
func maskQuoted(s string, i int, name string, mask func(from, to int)) int {
	list := false
	if i < len(s) && (s[i] == '[' || s[i] == '(') {
		if n := i + 1 + spaces(s[i+1:]); quoteWithPrefix(s, n) > 0 {
			i, list = n, true
		}
	}
	end := 0
	for {
		n := quoteWithPrefix(s, i)
		if n == 0 {
			return end
		}
		open := i + n
		from, to := literal(s, open)
		if value := s[open:from]; hasContent(value) && !isPlaceholder(value) && !sameWord(value, name) {
			mask(open, from)
		}
		end = to
		if !list {
			return end
		}
		next := to + spaces(s[to:])
		if next >= len(s) || s[next] != ',' {
			return end
		}
		i = next + 1 + spaces(s[next+1:])
	}
}

// maskCodeValue handles an unquoted value in a line of source code. tight says
// that no space is next to op, config that the line is one of a properties or
// environment file or a command.
func maskCodeValue(s string, nameStart, i int, op, name string, tight, config bool, mask func(from, to int)) int {
	const most = 256 // enough to tell an expression from a value
	value := bareValue.FindString(s[i:min(len(s), i+most)])
	if value == "" {
		return i
	}
	first := nameStart
	for first > 0 && isWord(s[first-1]) {
		first--
	}
	full := s[first : nameStart+len(name)]
	env := op == "=" && tight && full == strings.ToUpper(full)
	query := op == "=" && tight && first > 0 && (s[first-1] == '?' || s[first-1] == '&') || strings.HasSuffix(s[:first], "--")
	yaml := op == ":" && len(s) <= 2*most && strings.TrimSpace(s) == strings.TrimSpace(s[first:i])+" "+value && !strings.ContainsAny(value, "(){}[]<>")
	secret := false
	switch expr := expression.FindString(value); {
	case !hasContent(value):
	case isBarePlaceholder(value) || isValueWord(strings.TrimRight(value, ")]}?!|")):
	case env || query:
		secret = value[0] != '$'
	case strings.HasPrefix(value, "${"): // a shell default, ${PW:-x}; other names are placeholders
		secret = config || bracketedSecret(value)
	case expr == "":
		c := value[0]
		secret = config || bracketedSecret(value) || c >= '0' && c <= '9' && len(value) >= 4 || !strings.ContainsRune("$[({<&*!%@0123456789)]}-/", rune(c))
	case expr != value && strings.ContainsRune("([.?<{", rune(value[len(expr)])): // a call, an index
	case strings.ContainsAny(expr, ".:>"): // a field, or a value with dots
		secret = (config || (tight || yaml) && strings.ContainsAny(expr, "0123456789")) && !secretName.MatchString(expr)
	case secretName.MatchString(expr) && !strings.ContainsAny(strings.TrimRight(expr, "0123456789"), "0123456789"): // a variable named like the value
	case expr != strings.TrimRight(value, ")]}?!|"):
		secret = true // hunter2$x!
	default:
		secret = yaml || config || strings.ContainsAny(expr, "0123456789")
	}
	if secret {
		value = bareValue.FindString(s[i:])
		if !env && !query && !config {
			value = value[:len(value)-openClosers(value)] // login(user, password=hunter2x)
		}
		mask(i, i+len(value))
		return i + len(value)
	}
	// password = env.PW || 'x'
	if n := fallback(s[i:min(len(s), i+most)]); n > 0 {
		if next := maskQuoted(s, i+n, name, mask); next > 0 {
			return next
		}
	}
	return i
}

// fallback returns the index after the "||", "??" or "or" in front of the first
// string of an expression, or 0.
func fallback(s string) int {
	n := strings.IndexAny(s, "'\"`,;\n")
	if n < 0 || strings.IndexByte(",;\n", s[n]) >= 0 {
		return 0
	}
	s = s[:n]
	for _, op := range []string{"||", "??", " or "} {
		if k := strings.LastIndex(s, op); k >= 0 && strings.Trim(s[k+len(op):], " \t[(bBrRuUfF@$") == "" {
			k += len(op)
			return k + spaces(s[k:])
		}
	}
	return 0
}

// nameEnds rejects names that are part of another word: tokenizer, tokens,
// oauth, password-reset.
func nameEnds(s string, start, end int) bool {
	if end < len(s) {
		c := s[end]
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			return false
		}
		if c == '-' && end+1 < len(s) && isWord(s[end+1]) {
			return false
		}
	}
	if strings.EqualFold(s[start:end], "auth") && start > 0 {
		p := s[start-1]
		return !(p >= 'a' && p <= 'z' && s[start] == 'a') && !(p >= 'A' && p <= 'Z')
	}
	return true
}

// listSeparates allows a comma between name and value where a call takes both:
// a header (setHeader("Authorization", "x")) or an environment variable with a
// default (getenv("DB_PASSWORD", "x")). A list of field names is neither.
func listSeparates(s string, start, end int) bool {
	first := start
	for first > 0 && (isWord(s[first-1]) || s[first-1] == '-') {
		first--
	}
	full := s[first:end]
	switch strings.ToLower(full) {
	case "authorization", "cookie", "set-cookie":
		return true
	}
	return strings.Contains(full, "-") || strings.Contains(full, "_") && full == strings.ToUpper(full)
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func wordAlone(s string, start, end int) bool {
	return (start == 0 || !isWord(s[start-1])) && (end == len(s) || !isWord(s[end]))
}

func spaces(s string) int { return len(s) - len(strings.TrimLeft(s, " \t\r\n")) }

// quoteAt returns the length of the quote at i, with the backslashes in front
// of it (a quote inside an encoded string), or 0.
func quoteAt(s string, i int) int {
	n := 0
	for i+n < len(s) && s[i+n] == '\\' {
		n++
	}
	if i+n < len(s) && (s[i+n] == '"' || s[i+n] == '\'' || s[i+n] == '`') {
		return n + 1
	}
	return 0
}

// quoteWithPrefix is quoteAt with a string prefix such as f"" or b”.
func quoteWithPrefix(s string, i int) int {
	if i >= len(s) {
		return 0
	}
	if n := quoteAt(s, i); n > 0 {
		return n
	}
	p := len(stringPrefix.FindString(s[i:min(i+3, len(s))]))
	if p == 2 && quoteAt(s, i+2) == 0 {
		p = 1
	}
	if p == 0 {
		return 0
	}
	if n := quoteAt(s, i+p); n > 0 {
		return p + n
	}
	return 0
}

// literal finds the end of a string whose opening quote (with backslashes) is
// right before open: from is the index after its content, to the one after the
// closing quote. A string that is not closed ends with its line.
func literal(s string, open int) (from, to int) {
	q := s[open-1]
	slashes := 0
	for i := open - 2; i >= 0 && s[i] == '\\'; i-- {
		slashes++
	}
	if open+1 < len(s) && slashes == 0 && q != '`' && s[open] == q && s[open+1] == q { // """
		if n := strings.Index(s[open+2:], strings.Repeat(string(q), 3)); n >= 0 {
			return open + 2 + n, open + 5 + n
		}
		return len(s), len(s)
	}
	run := 0
	for i := open; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			run++
			continue
		case s[i] == q && (slashes == 0 && run%2 == 0 || slashes > 0 && run <= slashes):
			if slashes > 0 {
				return i - run, i + 1
			}
			return i, i + 1
		case s[i] == '\n' && q != '`':
			return i, i
		}
		run = 0
	}
	return len(s), len(s)
}

func isPlaceholder(v string) bool { return len(v) <= 200 && placeholder.MatchString(v) }

// isBarePlaceholder is isPlaceholder for a value without quotes, where braces can
// also be a part of the value itself.
func isBarePlaceholder(v string) bool {
	v = strings.TrimRight(v, ").,;")
	if strings.HasPrefix(v, "${") && strings.ContainsAny(v, ":-") {
		return false // ${DB_PASSWORD:-x}
	}
	if v != "" && (v[0] == '{' || v[0] == '<') && strings.ContainsAny(v, "0123456789") {
		return false
	}
	return isPlaceholder(v)
}

// hasContent reports a letter or digit: a quoted bracket is no secret.
func hasContent(v string) bool {
	return strings.IndexFunc(v, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

// bracketedSecret reports one word in brackets, or behind signs, that has a
// digit and is not named like a secret: [x9secret], ***9ab, ${PW:-x}.
func bracketedSecret(v string) bool {
	if strings.HasPrefix(v, "${") {
		return strings.Contains(v, ":-") || strings.Contains(v, ":=")
	}
	word := strings.Trim(v, "[](){}<>*&!@%$#^~+-/.:=|?\\")
	return strings.ContainsAny(word, "0123456789") && strings.IndexFunc(word, unicode.IsLetter) >= 0 &&
		!strings.ContainsAny(word, "[](){}<>") && !secretName.MatchString(word)
}

func isValueWord(v string) bool {
	if len(v) > 12 {
		return false
	}
	_, ok := valueWords[strings.ToLower(strings.TrimRight(v, ".,;:!?)]}"))]
	return ok
}

// sameWord reports a label: password: 'Password'.
func sameWord(value, name string) bool {
	if len(value) > 2*len(name) {
		return false
	}
	letters := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, s)
	}
	return !strings.ContainsAny(value, "0123456789") && letters(value) == letters(name)
}

// scoped reports "::" and an identifier: Auth::login is a method. One with a
// digit and nothing after it may be a value.
func scoped(s string) bool {
	if !strings.HasPrefix(s, "::") {
		return false
	}
	n := 2
	digit := false
	for ; n < len(s) && isWord(s[n]); n++ {
		digit = digit || s[n] >= '0' && s[n] <= '9'
	}
	if n == 2 || s[2] >= '0' && s[2] <= '9' {
		return false
	}
	return !digit || n < len(s) && (s[n] == '(' || s[n] == ':')
}

// maskPairs applies reSecretKV to text that is shown: methods and values without
// a letter or digit stay as they are.
func maskPairs(s string) string {
	// Nothing in the pattern matches \x01, so a method is no pair meanwhile.
	const hidden = "\x01\x01"
	var b strings.Builder
	done := 0
	for _, loc := range scopeName.FindAllStringIndex(s, -1) {
		if at := loc[1] - 2; scoped(s[at:]) {
			b.WriteString(s[done:at])
			b.WriteString(hidden)
			done = loc[1]
		}
	}
	if done > 0 {
		s = b.String() + s[done:]
	}
	s = reSecretKV.ReplaceAllStringFunc(s, func(m string) string {
		n := strings.IndexAny(m, ":=")
		if !hasContent(m[n:]) {
			return m
		}
		return strings.TrimRight(m[:n], " \t\r\n\f\v") + "=[token]"
	})
	if done > 0 {
		s = strings.ReplaceAll(s, hidden, "::")
	}
	return s
}

// callValue finds the value of a call that takes a name and a value,
// set('password', 'x9y8z7'). The name's string ends before i. Few calls of that
// shape have a secret there, so the value must look like one. open and from are
// its bounds, to is the index after its quote; all are 0 when there is none.
func callValue(s string, start, end, i int) (open, from, to int) {
	first := start
	for first > 0 && end-first < 64 && (isWord(s[first-1]) || s[first-1] == '-' || s[first-1] == '.') {
		first--
	}
	if first == 0 || quoteAt(s, first-1) != 1 {
		return 0, 0, 0
	}
	for first--; first > 0 && s[first-1] == '\\'; first-- {
	}
	if first == 0 || s[first-1] != '(' {
		return 0, 0, 0
	}
	n := i + spaces(s[i:])
	if n >= len(s) || s[n] != ',' {
		return 0, 0, 0
	}
	n += 1 + spaces(s[n+1:])
	q := quoteAt(s, n)
	if q == 0 {
		return 0, 0, 0
	}
	open = n + q
	from, to = literal(s, open)
	after := to + spaces(s[to:])
	value := s[open:from]
	if after >= len(s) || s[after] != ')' || len(value) < 6 || !strings.ContainsAny(value, "0123456789") ||
		strings.IndexFunc(value, unicode.IsLetter) < 0 || strings.ContainsAny(value, "(| \t\r\n") ||
		callWord.MatchString(value) || secretName.MatchString(value) {
		return 0, 0, 0
	}
	return open, from, to
}

// codeLine answers where the strings of a line of source code are. The
// positions asked for must not go down.
type codeLine struct {
	s           string
	pos         int
	quote       byte // the open string's, or 0
	noSingle    bool // no ' is left
	configured  bool
	isConfig    bool
	propChecked bool
	isProperty  bool
	balanced    bool
	torn        bool
}

func (l *codeLine) advance(to int) {
	for ; l.pos < to; l.pos++ {
		c := l.s[l.pos]
		switch {
		case c == '\\':
			l.pos++
		case l.quote != 0:
			if c == l.quote {
				l.quote = 0
			}
		case c == '"' || c == '`':
			l.quote = c
		case c == '\'' && !l.noSingle:
			// Not an apostrophe (don't) or a lifetime (&'a str).
			if p := l.pos; p > 0 && (l.s[p-1] == '&' || l.s[p-1] == '<' || isWord(l.s[p-1]) && stringPrefix.FindString(l.s[wordStart(l.s, p):p]) != l.s[wordStart(l.s, p):p]) {
				continue
			}
			if strings.IndexByte(l.s[l.pos+1:], '\'') < 0 {
				l.noSingle = true
				continue
			}
			l.quote = c
		}
	}
}

// inString reports that i is in a string. In a line with a string that starts or
// ends on another line there is no telling, so the answer is yes.
func (l *codeLine) inString(i int) bool {
	l.advance(i)
	if l.quote != 0 {
		return true
	}
	if !l.balanced {
		l.balanced = true
		rest := *l
		rest.advance(len(l.s))
		l.torn = rest.quote == '"' || rest.quote == '`'
	}
	return l.torn
}

// closes reports that the quote at i ends a string, as in "password: " + x.
func (l *codeLine) closes(i int) bool {
	if i >= len(l.s) || quoteAt(l.s, i) != 1 {
		return false
	}
	l.advance(i)
	if l.quote != l.s[i] {
		return false
	}
	after := strings.TrimLeft(l.s[i+1:], " \t")
	return after == "" || strings.IndexByte("+),;.%]}:", after[0]) >= 0
}

// property reports a line that propertyLine describes.
func (l *codeLine) property() bool {
	if !l.propChecked { // it reads the whole line, which can hold many names
		l.propChecked, l.isProperty = true, propertyLine.MatchString(l.s)
	}
	return l.isProperty
}

// config reports a line of a properties or environment file, a list of
// name=value pairs, or a command with options.
func (l *codeLine) config() bool {
	if !l.configured {
		l.configured = true
		t := strings.TrimSpace(l.s)
		l.isConfig = t != "" && !strings.ContainsAny(t[len(t)-1:], ",;") && openClosers(t) == 0 && !strings.Contains(t, ", ") &&
			(configLine.MatchString(t) || !strings.ContainsAny(t, "();{}") && commandOption.MatchString(t))
	}
	return l.isConfig
}

// openClosers counts the brackets at the end of s that close nothing in it.
func openClosers(s string) int {
	n := 0
	for n < min(len(s), 16) {
		c := s[len(s)-1-n]
		k := strings.IndexByte(")]}", c)
		if k < 0 || strings.Count(s[:len(s)-n], "([{"[k:k+1]) >= strings.Count(s[:len(s)-n], ")]}"[k:k+1]) {
			break
		}
		n++
	}
	return min(n, max(len(s)-1, 0))
}

func wordStart(s string, end int) int {
	for end > 0 && isWord(s[end-1]) {
		end--
	}
	return end
}

// sourceLines scrubs the lines around a source position. A private key that
// spans several lines is masked although no single line shows what it is, as
// long as the string or the block it started in goes on.
type sourceLines struct {
	clip func(string) string
	key  keyState
	end  string // what closes the string of a key
}

type keyState int

const (
	noKey      keyState = iota
	keyString           // in a string over several lines
	keyJoined           // in strings joined with an operator at the end of each line
	keyInBlock          // without quotes: a file, or a YAML block
)

func (l *sourceLines) scrub(raw string) string {
	at := strings.Index(raw, "-----BEGIN")
	switch {
	case at >= 0 && strings.Contains(raw[at:], "PRIVATE KEY") && !strings.Contains(raw[at:], "-----END"):
		l.begin(raw, at)
		return l.clip(raw)
	case l.key != noKey && l.goesOn(raw):
		return "[token]"
	case isKeyLine(raw):
		return "[token]"
	}
	return l.clip(raw)
}

// begin finds out how the key that starts at the index at goes on.
func (l *sourceLines) begin(raw string, at int) {
	line := codeLine{s: raw}
	line.advance(at)
	q := line.quote
	if q == 0 { // a ' that no other follows
		if t := strings.TrimRight(raw[:at], " \\nr"); strings.HasSuffix(t, "'") {
			q = '\''
		}
	}
	l.key, l.end = keyInBlock, ""
	if q == 0 {
		return
	}
	l.end = string(q)
	if triple := strings.Repeat(l.end, 3); strings.Contains(raw[:at], triple) {
		l.end = triple
	}
	switch {
	case !strings.Contains(raw[at:], l.end):
		l.key = keyString
	case joined(raw):
		l.key = keyJoined
	default:
		l.key = noKey
	}
}

// goesOn reports that the line still belongs to the key.
func (l *sourceLines) goesOn(raw string) bool {
	last := strings.Contains(raw, "-----END")
	switch l.key {
	case keyString:
		last = last || strings.Contains(raw, l.end)
	case keyJoined:
		last = last || !joined(raw)
	case keyInBlock:
		if !last && !blockLine.MatchString(raw) {
			l.key = noKey
			return false
		}
	}
	if last {
		l.key = noKey
	}
	return true
}

func joined(raw string) bool {
	raw = strings.TrimRight(raw, " \t\r\n")
	return raw != "" && strings.IndexByte("+.\\", raw[len(raw)-1]) >= 0
}

// isKeyLine reports a line that is nothing but one long run of base64, as the
// lines of a key are.
func isKeyLine(raw string) bool {
	if len(raw) > 512 {
		return false // clip masks the runs in it
	}
	s := strings.TrimSuffix(strings.Trim(raw, " \t\r\n\"'`,+;\\"), `\n`)
	if len(s) < 40 {
		return false
	}
	var upper, lower, digit bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		case c != '+' && c != '/' && c != '=':
			return false
		}
	}
	return upper && lower && digit
}

// maxStackText is more than the 4 KiB that ScrubFrames keeps.
const maxStackText = 12 << 10

// stackFrame matches the lines of a stack trace that name a function or a place.
// The others can carry the error's message.
var stackFrame = regexp.MustCompile(`^(?:\s|#\d+\s|\d+:\s|at\s|File "|goroutine \d|[\w./\\<>$~@-]+:\d+(?::\d+)?(?::in .*['` + "`" + `])?\s*$|[^\s()]+\(.*\)\s*$|[^\s@]*@\S+:\d+:\d+\s*$)`)

// ScrubStackText scrubs a stack trace sent as one text. Paths are shortened
// first: a placeholder inside a path would end it.
func ScrubStackText(s string) string {
	lines := strings.Split(cutUTF8(s, maxStackText), "\n")
	if len(s) > maxStackText {
		lines = lines[:len(lines)-1] // cut in the middle: a part of a secret may not look like one
	}
	kind := textProse
	source := sourceLines{clip: func(l string) string { return scrubText(l, kind) }}
	for i, l := range lines {
		kind = textProse
		if stackFrame.MatchString(l) {
			kind = textFrame
		}
		lines[i] = source.scrub(appingest.ScrubFrames(l))
	}
	return textcut.Own(appingest.ScrubFrames(strings.Join(lines, "\n")), s)
}
