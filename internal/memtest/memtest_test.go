package memtest

import (
	"strings"
	"testing"
)

func TestAgreed(t *testing.T) {
	for name, tc := range map[string]struct {
		values []int
		want   int
	}{
		"the same twice":             {[]int{480, 424}, 424},
		"noise first":                {[]int{7000, 480, 480}, 480},
		"noise second":               {[]int{480, 7000, 480, 480}, 480},
		"noise hides a kept request": {[]int{16_000, 200, 16_000, 16_100}, 16_000},
		"large at once":              {[]int{100_000}, 100_000},
		"large only once":            {[]int{480, 7000, 100_000}, 100_000},
		"just below large":           {[]int{65_535, 480, 480}, 480},
		"never the same":             {[]int{0, 9000, 2000, 7000, 4000, 6000, 1000, 8000, 3000, 5000}, 5000},
	} {
		i := 0
		got := agreed(func() int { i++; return tc.values[i-1] })
		if got != tc.want || i != len(tc.values) {
			t.Errorf("%s: %d after %d measurements, want %d after %d", name, got, i, tc.want, len(tc.values))
		}
	}
}

func TestKeptFindsAKeptText(t *testing.T) {
	if Race {
		t.Skip("the race detector needs memory of its own")
	}
	const long = 14 << 10
	text := func() string { return strings.Repeat("a", long) }
	if kept := Kept(func() any { return strings.Clone(text()[:3]) }); kept > 1<<10 {
		t.Errorf("a copy of three bytes keeps %d bytes", kept)
	}
	if kept := Kept(func() any { return text()[:3] }); kept < long-tolerance {
		t.Errorf("a part of the text keeps %d bytes, want at least %d", kept, long-tolerance)
	}
}
