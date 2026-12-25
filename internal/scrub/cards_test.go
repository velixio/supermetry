package scrub

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCardsAfterOtherNumbers(t *testing.T) {
	for in, want := range map[string]string{
		`build 5 4111 1111 1111 1111`:                   `build 5 [card]`,
		`build 5-4111-1111-1111-1111`:                   `build 5-[card]`,
		`build 5 4111-1111-1111-1111 3`:                 `build 5 [card] 3`,
		`1234 4111 1111 1111 1111`:                      `1234 [card]`,
		`step 12 3782 822463 10005`:                     `step 12 [card]`,
		`4111 1111 1111 1111 5500 0000 0000 0004`:       `[card] [card]`,
		`7 4111 1111 1111 1111 9 5500-0000-0000-0004 8`: `7 [card] 9 [card] 8`,
		`4111 1111 1111 1111`:                           `[card]`, // as before
		`4111111111111111`:                              `[card]`,
		`4111 1111 1111 1112`:                           `4111 1111 1111 1112`, // the check digit is wrong
		`5 4111 1111 1111 1112`:                         `5 4111 1111 1111 1112`,
		`order 7 1000 0000 0000 0008`:                   `order 7 1000 0000 0000 0008`, // no card starts with 1
		`5 4111 1111-1111 1111`:                         `5 4111 1111-1111 1111`,       // not how a card prints it
		`x54111 1111 1111 1111`:                         `x54111 1111 1111 1111`,
	} {
		for _, kind := range []Kind{Prose, Code} {
			if got := Text(in, kind); got != want {
				t.Errorf("%q: %q, want %q", in, got, want)
			}
		}
	}
}

// Grouping keys and paths stay as they were, and GroupsAsShown knows where the two differ.
func TestCardLayoutsDoNotChangeGrouping(t *testing.T) {
	const in = `build 5 4111 1111 1111 1111`
	for _, kind := range []Kind{Grouping, Path, Frame} {
		if got := Text(in, kind); got != in {
			t.Errorf("kind %d: %q", kind, got)
		}
	}
	for _, s := range []string{in, `AKIA0123456789ABCDEF4111 1111 1111 1111`, `AKIA0123456789ABCDEF4111 1111 1111 1111 5`, `1234 5678 4111 1111 1111 1111`} {
		if GroupsAsShown(s) && Text(s, Prose) != Text(s, Grouping) {
			t.Errorf("%q is taken for the same", s)
		}
	}
	if !GroupsAsShown(`order 1000 2000 3000`) {
		t.Error("a text without such a number is scrubbed twice")
	}
}

func TestManyGroupsTakeLittleTime(t *testing.T) {
	s := strings.Repeat("4111 ", MaxInput/5)
	if took := workTime(func() { Text(s, Prose) }); took > 2*time.Second {
		t.Errorf("%s for %d bytes", took, len(s))
	}
	checkLinear(t, "groups", "4111 ", func(text string) { Text(text, Prose) })
}

func TestRowsOfYearsAreNotCards(t *testing.T) {
	for first := 2000; first <= 2092; first++ {
		for _, sep := range []string{" ", "-"} {
			var years []string
			for y := first; y < first+8; y++ {
				years = append(years, strconv.Itoa(y))
			}
			row := strings.Join(years, sep)
			if cards := cardsInLayout(row); len(cards) > 0 {
				t.Errorf("%q: %v taken for cards", row, cards)
			}
		}
	}
	// The lowest and the highest number of the cards that start with 2.
	for _, card := range []string{"2221 0000 0000 0009", "2720 9900 0000 0007"} {
		if got := scrubCards("build 5 " + card); got != "build 5 [card]" {
			t.Errorf("%q: got %q", card, got)
		}
	}
}
