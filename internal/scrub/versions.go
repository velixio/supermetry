package scrub

import (
	"net/netip"
	"regexp"
	"strings"

	"supermetry/internal/textcut"
)

// The patterns for email addresses and IPv4 addresses also match versions: my-app@1.0.0
// and 21.0.5.1. The functions here say which matches are certainly a version. Everything
// else stays replaced, also when it is probably one.

var (
	// packageRef is a package and its version. Each part of the version between two dots
	// starts with a digit, which no top-level domain does. A name with %, + or ' is none:
	// "%40" is an @.
	packageRef = regexp.MustCompile(`^[A-Za-z0-9._-]+@\d{1,5}\.\d{1,5}\.\d{1,5}(?:-[0-9A-Za-z-]+(?:\.\d[0-9A-Za-z-]*)*)?$`)

	fourNumbers = regexp.MustCompile(`\d\.\d+\.\d+\.\d`)

	longWord = regexp.MustCompile(`[0-9A-Za-z]{20,}`)

	// numberInName is a phone number or an account in the name of a package.
	numberInName = regexp.MustCompile(`^[^@]*\d(?:-?\d){5}`)

	javaProperty = regexp.MustCompile(`(?:^|[^\w.-])java(?:\.(?:vm|runtime))?\.version(?:\\?["'])? {0,3}[=:] {0,3}(?:\\?["'])?$`)

	// versionValue is a whole value. Its end cannot hold another address.
	versionValue = regexp.MustCompile(`^(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})(?:\.\d{1,3})?([+-][0-9A-Za-z-]{1,31})?$`)
	camelCase    = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

var runtimeNames = []string{"Eclipse Adoptium ", "Eclipse Temurin ", "OpenJDK ", ".NET ", ".NET Core ", ".NET Framework "}

const (
	// A longer text may have been cut before it came here, and john@1.0.0 at its end may
	// have been john@1.0.0.example.com. The shortest cut is at 200 bytes, less a letter.
	maxUncutText = 190
	// A longer name or value of a field is not looked at.
	maxVersionField = 64
	// No runtime has so high a major version, but most addresses start so.
	maxRuntimeMajor = 40
	versionLookback = 64
	// addressLookahead is more than the longest IPv6 address. Without a limit, a text
	// full of versions would be read to its end once for each of them.
	addressLookahead = 48
	// So many digits are a payment card number, see reCard.
	cardDigits = 13
	// After the numbers of a version, so many are more than a date: a phone number or an
	// account. It can go on after the version, if a part is in it.
	longNumber     = 10
	longNumberPart = 5
)

// holdsNumber reports that s[from:to] has digits that make up a long number, together
// with those after to. The pattern for card numbers looks for the first digit it can
// start from: if a version stays in front of a card number, it would start at the end of
// the version and not know the number. So the version goes too. The separators are those
// of reCard.
func holdsNumber(s string, from, to int) bool {
	digits, inside := 0, 0
	for i := from; i < len(s); i++ {
		switch {
		case isDigit(s[i]):
			digits++
			if i < to {
				inside = digits
			}
			if digits >= cardDigits || digits >= longNumber && inside >= longNumberPart {
				return true
			}
		case (s[i] == ' ' || s[i] == '-') && i > from && isDigit(s[i-1]) && i+1 < len(s) && isDigit(s[i+1]):
		case i >= to:
			return false
		default:
			digits, inside = 0, 0
		}
	}
	return false
}

func scrubEmails(s string) string {
	return replaceUnless(reEmail, s, "[email]", isPackageRef)
}

func scrubIPv4(s string) string {
	return replaceUnless(reIPv4, s, "[ip]", isRuntimeVersion)
}

// replaceUnless replaces the matches that keep does not know as something else.
func replaceUnless(re *regexp.Regexp, s, with string, keep func(s string, from, to int) bool) string {
	var out strings.Builder
	done := 0
	for _, loc := range re.FindAllStringIndex(s, -1) {
		if keep(s, loc[0], loc[1]) {
			continue
		}
		out.WriteString(s[done:loc[0]])
		out.WriteString(with)
		done = loc[1]
	}
	if done == 0 {
		return s
	}
	return out.String() + s[done:]
}

// hasPackageRef reports, cheaply, that s may have a text that isPackageRef keeps.
func hasPackageRef(s string) bool {
	for {
		at := strings.IndexByte(s, '@')
		if at < 0 || at+1 == len(s) {
			return false
		}
		if s = s[at+1:]; isDigit(s[0]) {
			return true
		}
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isPackageRef reports that the match of reEmail is a package with a version of three
// numbers, perhaps with a pre-release: my-app@1.0.0, react@19.0.0-rc.1. Four numbers can
// be an IP address, as in root@10.0.0.1.
func isPackageRef(s string, from, to int) bool {
	for s[from] == '\'' { // the pattern takes the quote before a name with it
		from++
	}
	ref := s[from:to]
	if !packageRef.MatchString(ref) || fourNumbers.MatchString(ref) || numberInName.MatchString(ref) || holdsKey(ref) {
		return false
	}
	return startsPackageRef(s[:from], ref[0]) && endsPackageRef(s, to) && !holdsNumber(s, from, to)
}

// holdsKey reports a long word of digits and letters, which no package and no pre-release
// has: a key or a token.
func holdsKey(ref string) bool {
	for _, word := range longWord.FindAllString(ref, -1) {
		if strings.ContainsAny(word, "0123456789") && strings.Trim(word, "0123456789") != "" {
			return true
		}
	}
	return false
}

// startsPackageRef refuses all that can be more of an address, such as john&#64;example.com@1.0.0
// or john=40example.com@1.0.0, and the place of a user in a URL.
func startsPackageRef(before string, first byte) bool {
	if before == "" {
		return true
	}
	if n := len(before); isDigit(first) && before[n-1] == ' ' && n > 1 && isDigit(before[n-2]) {
		return false // the end of a number in groups
	}
	switch before[len(before)-1] {
	case ' ', '\t', '\n', '\r', '"', '\'', '`', '(', '[', '{', ',':
		return true
	case '=':
		return !isDigit(first)
	case '/':
		return !strings.HasSuffix(before, "//")
	}
	return false
}

// endsPackageRef refuses all after which a domain can go on: john@1.0.0.über.example,
// john@1.0.0%2eexample.com, and a text that was cut.
func endsPackageRef(s string, to int) bool {
	after := s[to:]
	if strings.HasPrefix(after, " {snip}") { // Sentry SDKs cut long source lines so
		return false
	}
	if strings.HasPrefix(after, ".") { // the end of a sentence
		if after = after[1:]; after != "" && !strings.ContainsRune(" \t\n\r\"'`)", rune(after[0])) {
			return false
		}
	}
	if after == "" {
		return len(s) <= maxUncutText
	}
	if after[0] == ':' { // 18.2.0:12:5 is a position, 18.2.0::1 the end of an IPv6 address
		if word, _, _ := strings.Cut(after[:min(len(after), addressLookahead)], " "); strings.Contains(word, "::") {
			return false
		}
	}
	switch after[0] {
	case ' ', '\t', '\n', '\r', '"', '\'', '`', ')', ']', '}', ',', ';', ':', '/', '?':
		return true
	case '+': // build data
		return len(after) > 1 && isWord(after[1])
	case '\\': // of a quote or the end of a line in a quoted text
		return len(after) > 1 && (after[1] == '"' || after[1] == 'n')
	}
	return false
}

// isRuntimeVersion reports that the match of reIPv4 is a version by the words around it:
// a .NET assembly name (Version=1.2.3.4, Culture=neutral), a Java property
// (java.version=21.0.5.1) or a runtime's name right before it (Eclipse Adoptium 21.0.5.1).
func isRuntimeVersion(s string, from, to int) bool {
	if holdsNumber(s, from, to) {
		return false
	}
	before, after := s[max(from-versionLookback, 0):from], s[to:]
	if strings.HasSuffix(before, ", Version=") && strings.HasPrefix(after, ", Culture=") {
		return true
	}
	// A port, a network or a range, or a name such as 1.2.3.4.example.com.
	if after != "" && strings.IndexByte(":/-.@_%", after[0]) >= 0 && (len(after) > 1 && after[1] != ' ' && after[1] != '\n') {
		return false
	}
	addr, err := netip.ParseAddr(s[from:to])
	if err != nil || addr.As4()[0] >= maxRuntimeMajor || addr.As4()[0] == 10 { // 10.0.0.0/8 is private
		return false
	}
	// The expression is slow, and in a long list of addresses none has these signs before it.
	if sign := strings.TrimRight(before, ` "'\\`); strings.HasSuffix(sign, "=") || strings.HasSuffix(sign, ":") {
		return javaProperty.MatchString(before)
	}
	return endsWithRuntime(before)
}

func endsWithRuntime(before string) bool {
	for _, name := range runtimeNames {
		if rest, ok := strings.CutSuffix(before, name); ok {
			return rest == "" || !isWord(rest[len(rest)-1]) && strings.IndexByte(".@/-", rest[len(rest)-1]) < 0
		}
	}
	return false
}

// isLocalAddress is true for the private networks, without 10.0.0.0/8: 10 is a common
// major version.
func isLocalAddress(addr netip.Addr) bool {
	return addr.IsPrivate() && addr.As4()[0] != 10 || addr.IsLinkLocalUnicast()
}

// VersionField reports that the value of a field is a version of four or five numbers
// because its name says so: java.version, app_version, runtimeVersion. Such a value is
// kept as it is; Text would take it for an IP address.
func VersionField(key, value string) bool {
	if len(key) > maxVersionField || len(value) > maxVersionField {
		return false
	}
	parts := versionValue.FindStringSubmatch(value)
	if parts == nil || !isVersionKey(key) || holdsNumber(value, 0, len(value)) || Text(parts[2], Prose) != parts[2] {
		return false
	}
	addr, err := netip.ParseAddr(parts[1])
	return err == nil && !isLocalAddress(addr)
}

func isVersionKey(key string) bool {
	words := strings.FieldsFunc(strings.ToLower(camelCase.ReplaceAllString(key, "$1.$2")), func(r rune) bool { return r == '.' || r == '_' || r == '-' })
	if len(words) == 0 || words[len(words)-1] != "version" {
		return false
	}
	for _, word := range words {
		// clientip, ipaddr, ipv4: also zip, whose version is then replaced.
		if strings.HasPrefix(word, "ip") || strings.HasSuffix(word, "ip") || strings.Contains(word, "addr") {
			return false
		}
	}
	return true
}

// Field scrubs and clips a value with a name.
func Field(key, value string, limit int) string {
	if v := strings.TrimSpace(value); VersionField(key, v) {
		return textcut.Own(ClipPart(v, limit), value)
	}
	return ClipProse(value, limit)
}
