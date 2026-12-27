package privacy

import (
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	// longNumber is how many digits in a row make a number that can lead to a person, such as
	// one of a customer or an order. Phone and card numbers are written in groups, so a number
	// with separators needs a few more: a version or a size is no such number.
	longNumber        = 7
	longGroupedNumber = 9
	maxDecodings      = 5
)

// Person is what in a name can lead to a person.
type Person int

const (
	NoPerson Person = iota
	LongNumber
	EmailAddress
)

// NamesPerson says whether a name that a website has chosen, such as an event or a UTM value,
// or the path of a page looks like an email address or contains a long number. If it has both, it
// is an email address. Percent encoding and HTML entities, also several times over, other forms of
// the same characters and digits of all scripts are seen through. A date of this century is no
// long number.
//
// It is a guess about the form of a name. A name of a person without either is not seen.
func NamesPerson(name string) Person {
	found := NoPerson
	for range maxDecodings {
		// Each form is looked at, since decoding can also take a number apart.
		plain := strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cf, r) { // invisible
				return -1
			}
			return r
		}, norm.NFKC.String(name))
		if hasEmail(plain) {
			return EmailAddress
		}
		if hasLongNumber(plain) {
			found = LongNumber
		}
		decoded := html.UnescapeString(decodePercent(plain))
		if decoded == plain {
			return found
		}
		name = decoded
	}
	return EmailAddress // nobody encodes a harmless name that often
}

// decodePercent decodes what is encoded and leaves the rest as it is, unlike net/url.
func decodePercent(text string) string {
	if !strings.Contains(text, "%") {
		return text
	}
	var decoded strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '%' && i+2 < len(text) {
			high, low := hexDigit(text[i+1]), hexDigit(text[i+2])
			if high >= 0 && low >= 0 {
				decoded.WriteByte(byte(high<<4 | low))
				i += 2
				continue
			}
		}
		decoded.WriteByte(text[i])
	}
	return decoded.String()
}

func hexDigit(c byte) int { return strings.IndexByte("0123456789abcdef", c|0x20) }

// hasEmail looks for an @ between a local part and a host. A handle such as @name has none.
func hasEmail(text string) bool {
	runes := []rune(text)
	for i, r := range runes {
		if r != '@' || i == 0 || i == len(runes)-1 {
			continue
		}
		if after := runes[i+1]; !isLetterOrDigit(after) && after != '[' {
			continue
		}
		if before := runes[i-1]; before == '/' { // a path, as in npm/@scope
			continue
		}
		for _, before := range slices.Backward(runes[:i]) {
			if unicode.IsSpace(before) {
				break
			}
			if isLetterOrDigit(before) {
				return true
			}
		}
	}
	return false
}

func isLetterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// A campaign can give the size of a banner and the year.
var bannerSize = regexp.MustCompile(`(?i)^banner_[0-9]{2,4}_[0-9]{2,4}_20[0-9]{2}$`)

// hasLongNumber looks for digits in a row, and for groups of digits with up to three separators
// between them, as in +49 (30) 123 - 4567.
func hasLongNumber(text string) bool {
	var groups []string // the values of the digits do not matter, only those of a date
	var group strings.Builder
	separators := 0
	endGroup := func() {
		if group.Len() > 0 {
			groups = append(groups, group.String())
			group.Reset()
		}
	}
	for _, r := range text {
		switch {
		case unicode.IsDigit(r):
			separators = 0
			group.WriteByte(digitValue(r))
		case separators < 3 && (unicode.IsSpace(r) || unicode.Is(unicode.Pd, r) || strings.ContainsRune("-.()/_,:+", r)):
			endGroup()
			separators++
		default:
			endGroup()
			if isLongNumber(groups) {
				return true
			}
			groups, separators = nil, 0
		}
	}
	endGroup()
	return isLongNumber(groups) && !bannerSize.MatchString(text)
}

// digitValue returns the ASCII digit of r. The decimal digits of a script follow each other
// from zero, and unicode.Nd has them in ranges that begin with a zero.
func digitValue(r rune) byte {
	for _, digits := range unicode.Nd.R16 {
		if rune(digits.Lo) <= r && r <= rune(digits.Hi) {
			return '0' + byte((r-rune(digits.Lo))%10)
		}
	}
	for _, digits := range unicode.Nd.R32 {
		if rune(digits.Lo) <= r && r <= rune(digits.Hi) {
			return '0' + byte((r-rune(digits.Lo))%10)
		}
	}
	return '0'
}

func isLongNumber(groups []string) bool {
	total := 0
	for i := 0; i < len(groups); i++ {
		if isDate("20060102", groups[i]) {
			continue
		}
		if i+2 < len(groups) {
			three := strings.Join(groups[i:i+3], "-")
			if isDate("2006-1-2", three) || isDate("2-1-2006", three) || isDate("1-2-2006", three) {
				i += 2
				continue
			}
		}
		if len(groups[i]) >= longNumber {
			return true
		}
		total += len(groups[i])
	}
	return total >= longGroupedNumber
}

func isDate(layout, text string) bool {
	date, err := time.Parse(layout, text)
	return err == nil && date.Year() >= 2000 && date.Year() < 2100
}
