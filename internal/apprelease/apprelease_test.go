package apprelease

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCompareReleases(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	seen := map[string]time.Time{"nightly-7": t0.Add(48 * time.Hour), "alpha": t0, "1.0.0": t0.Add(24 * time.Hour)}
	cases := []struct {
		a, b string
		want int
	}{
		{"1.10.0", "1.9.0", 1},
		{"1.9.0", "1.10.0", -1},
		{"v2.0.0", "1.9.9", 1},
		{"1.0.0-beta", "1.0.0", -1},
		{"1.0.0-beta.2", "1.0.0-beta.10", -1},
		{"1.0.0-alpha", "1.0.0-beta", -1},
		{"1.2", "1.2.0", 0},
		{"1.2.3+build5", "1.2.3", 0},
		{"v1.2.3", "1.2.3", 0},
		{"nightly-7", "alpha", 1}, // not semver: first seen decides
		{"nightly-7", "1.0.0", 1}, // a mix falls back to first seen
		{"1.0.0", "nightly-7", -1},
		{"alpha", "alpha", 0},
		{"zzz", "yyy", 1}, // unknown to first-seen: string order is the last resort
	}
	for _, c := range cases {
		if got := CompareReleases(c.a, c.b, seen); got != c.want {
			t.Errorf("CompareReleases(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestNewest(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := Newest([]string{"1.9.0", "1.10.0", "1.2.0"}, nil); got != "1.10.0" {
		t.Fatalf("semver newest = %q", got)
	}
	if got := Newest([]string{"a", "b"}, map[string]time.Time{"a": t0.Add(time.Hour), "b": t0}); got != "a" {
		t.Fatalf("first-seen newest = %q", got)
	}
	if got := Newest(nil, nil); got != "" {
		t.Fatalf("empty newest = %q", got)
	}
}

func TestSortNewestFirstUsesOneModeForTheWholeSet(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	seen := map[string]time.Time{"1.0.0": t0.Add(3 * time.Hour), "2.0.0": t0, "dev": t0.Add(time.Hour)}
	got := SortNewestFirst([]string{"2.0.0", "dev", "1.0.0"}, seen)
	want := []string{"1.0.0", "dev", "2.0.0"} // dev is not semver, so first-seen orders all three
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	got = SortNewestFirst([]string{"1.9.0", "1.10.0", "v2.0.0"}, nil)
	want = []string{"v2.0.0", "1.10.0", "1.9.0"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("semver order = %v, want %v", got, want)
		}
	}
}

func TestOldNames(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	prefix := strings.Repeat("a", 60)
	a, b, c := prefix+"1111-build-a", prefix+"2222-build-b", prefix+"3333-build-c"
	b2 := prefix + "2222-build-z"
	accent := strings.Repeat("a", 63) + "\u00e9 and more" // the old cut fell inside this letter
	if got := WithOldNames([]string{"1.0", a, accent}); !slices.Equal(got, []string{"1.0", a, accent, a[:64], accent[:63]}) {
		t.Fatalf("WithOldNames = %q", got)
	}
	seen := map[string]time.Time{a[:64]: at(1), b[:64]: at(2), b: at(20), a: at(21), b2: at(22), c: at(23)}
	for release, want := range map[string]time.Time{a: at(1), b: at(2), b2: at(2), b[:64]: at(2), c: at(23), prefix + "2222-build-y": at(2), "never": {}} {
		if got := startedAt(release, seen); !got.Equal(want) {
			t.Fatalf("startedAt(%q) = %v, want %v", release, got, want)
		}
	}
	if got := SortNewestFirst([]string{a, b, c}, seen); !slices.Equal(got, []string{c, b, a}) {
		t.Fatalf("order = %q", got)
	}
	version := "1.2.3-" + strings.Repeat("a", 70)
	for _, tt := range []struct {
		release, fix string
		c            int
		known        bool
	}{
		{a, b, -1, true}, {c, b, 1, true}, {a, b[:64], -1, true}, {c, b[:64], 1, true},
		{b, b[:64], 0, true}, {b[:64], b, 0, true}, {b, b, 0, true},
		{b2, b, 1, false},                     // both were stored as the same name
		{c + "x", c, 1, true},                 // nothing was stored cut
		{version, version[:64], 0, true},      // the same release, although the versions differ
		{"1.2.3+" + a, "1.2.3+" + b, 0, true}, // equal versions
		{"1.2.4+" + a, "1.2.3+" + b, 1, true}, // versions
		{"x", "y", -1, true}, {"1.0.1", "1.0.0", 1, true},
	} {
		seen[c+"x"] = at(24)
		if got, known := CompareToFix(tt.release, tt.fix, seen); got != tt.c || known != tt.known {
			t.Errorf("CompareToFix(%q, %q) = %d, %t, want %d, %t", tt.release, tt.fix, got, known, tt.c, tt.known)
		}
	}
}

// Builds with the same first 64 bytes have one old name. The order among them is
// when their full names were first seen, not "build-9" after "build-10".
func TestBuildsWithOneOldName(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	name := strings.Repeat("a", 64)
	b9, b10, b11, between := name+"-build-9", name+"-build-10", name+"-build-11", "between"
	seen := map[string]time.Time{name: at(1), b9: at(20), b10: at(22), b11: at(24), between: at(21), "before": at(1).Add(-time.Hour)}
	want := []string{between, b11, b10, b9, name, "before"}
	for range 50 {
		in := slices.Clone(want)
		rand.Shuffle(len(in), func(i, j int) { in[i], in[j] = in[j], in[i] })
		if got := SortNewestFirst(in, seen); !slices.Equal(got, want) {
			t.Fatalf("order of %q = %q", in, got)
		}
	}
	if c, known := CompareToFix(b10, b9, seen); c != 1 || known {
		t.Errorf("CompareToFix = %d, %t", c, known)
	}

	// No cycles and no contradictions, whatever was stored.
	names := []string{name, b9, b10, b11, between, name[:63] + "b-1", name[:63] + "b-2", name[:63] + "b", "x"}
	for range 3000 {
		seen := map[string]time.Time{}
		for _, n := range names {
			if d := rand.IntN(5); d > 0 {
				seen[n] = at(d)
			}
		}
		a, b, c := names[rand.IntN(len(names))], names[rand.IntN(len(names))], names[rand.IntN(len(names))]
		ab, bc, ac := CompareReleases(a, b, seen), CompareReleases(b, c, seen), CompareReleases(a, c, seen)
		if ab != -CompareReleases(b, a, seen) || (ab == 0) != (a == b) || ab > 0 && bc > 0 && ac <= 0 {
			t.Fatalf("%q, %q, %q: %d, %d, %d with %v", a, b, c, ab, bc, ac, seen)
		}
	}
}
