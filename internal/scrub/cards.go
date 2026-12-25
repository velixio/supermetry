package scrub

import (
	"regexp"
	"strings"
)

// The pattern for card numbers takes all digits that follow each other, so a number in
// front of a card number ("build 5 4111 1111 1111 1111") becomes part of it, and the check
// digit is wrong. In texts that are shown, the groups in which cards print their number are
// therefore looked for as well: 4-4-4-4, and 4-6-5 of American Express. No card of 16 digits
// starts with 20 or 21, so a row of years is not taken for one here.
const cardLayouts = `(?:(?:2[2-7]|[3-6]\d)\d\d(?: \d{4}){3}|(?:2[2-7]|[3-6]\d)\d\d(?:-\d{4}){3}|3[47]\d\d \d{6} \d{5}|3[47]\d\d-\d{6}-\d{5})`

// shortestLayout is how many digits the shortest of these layouts has.
const shortestLayout = 15

var (
	reCardLayout = regexp.MustCompile(`\b` + cardLayouts + `\b`)
	reCardShape  = regexp.MustCompile(cardLayouts) // also where another replacement makes the border
)

// scrubCards masks what reCard finds and the layouts within longer rows of digits. A part
// that both find is masked once.
func scrubCards(s string) string {
	var spans [][]int
	for _, loc := range reCard.FindAllStringIndex(s, -1) {
		if luhn(s[loc[0]:loc[1]]) {
			spans = append(spans, loc)
		}
	}
	layouts := cardsInLayout(s)
	if len(spans) == 0 && len(layouts) == 0 {
		return s
	}
	var out strings.Builder
	done := 0
	for len(spans) > 0 || len(layouts) > 0 {
		var next []int
		if len(layouts) == 0 || len(spans) > 0 && spans[0][0] <= layouts[0][0] {
			next, spans = spans[0], spans[1:]
		} else {
			next, layouts = layouts[0], layouts[1:]
		}
		if next[0] >= done {
			out.WriteString(s[done:next[0]])
			out.WriteString("[card]")
		}
		done = max(done, next[1])
	}
	return out.String() + s[done:]
}

func cardsInLayout(s string) (found [][]int) {
	for at := 0; ; {
		loc := reCardLayout.FindStringIndex(s[at:])
		if loc == nil {
			return found
		}
		start, end := at+loc[0], at+loc[1]
		if luhn(s[start:end]) {
			found = append(found, []int{start, end})
			at = end
		} else {
			at = start + 4 // the next group; what is in front of it stays in view for the border
		}
	}
}
