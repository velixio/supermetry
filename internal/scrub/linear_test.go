package scrub

import (
	"strings"
	"testing"
	"time"
)

// checkLinear fails if work on one text of 64 KiB takes much longer than on four of 16 KiB.
// When it reads the rest of the text again and again, that is four times as long.
//
// Both sides take equally long, so a busy machine affects them in the same way. Other
// programs can only make a run slower, so the least time counts, and a bad result is
// measured up to 40 times before it counts.
func checkLinear(t *testing.T, name, unit string, work func(string)) {
	t.Helper()
	short, long := strings.Repeat(unit, (16<<10)/len(unit)), strings.Repeat(unit, (64<<10)/len(unit))
	four, one := time.Hour, time.Hour
	for round := 1; round <= 40; round++ {
		four = min(four, workTime(func() {
			for range 4 {
				work(short)
			}
		}))
		one = min(one, workTime(func() { work(long) }))
		if round >= 7 && (one <= 9*four/4 || one <= 20*time.Millisecond) {
			return
		}
	}
	t.Errorf("%s: four texts of 16 KiB took %v, one of 64 KiB %v", name, four, one)
}
