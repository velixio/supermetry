package apprelease

import (
	"math/rand/v2"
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

func TestNeedsFirstSeen(t *testing.T) {
	for _, c := range []struct {
		a, b         string
		need, higher bool
	}{
		{"1.0.0", "2.0.0", false, false}, {"2.0.0", "1.0.0", false, true}, {"nightly", "nightly", false, false},
		{"nightly", "1.0.0", true, false}, {"", "1.0.0", true, false},
		{"app@1.0.0", "app@2.0.0", false, false}, {"app@2.0.0", "app@1.0.0", false, true}, {"app@1.0.0", "app@1.0.0", false, false},
		{"app@1.0.0+1", "app@1.0.0+2", true, false}, {"app@1.0.0", "web@2.0.0", true, false},
		{"app@2", "app@1.0.0", true, false}, {"app@1.0.0.2", "app@1.0.0.1", false, true},
	} {
		if need, higher := NeedsFirstSeen(c.a, c.b), HigherVersion(c.a, c.b); need != c.need || higher != c.higher {
			t.Errorf("%q, %q: needs times %t, higher %t, want %t, %t", c.a, c.b, need, higher, c.need, c.higher)
		}
	}
	// Without the need, the times do not change the result.
	names := []string{"", "1", "1.0.0", "v1.0.0", "1.0.0+b1", "1.0.0-rc.1", "1.0.0-", "1.10.0", "1.9", "app@1.0.0", "app@1.10.0", "app@1.10.0+7", "@org/app@1.9.0",
		"web@1.9.0", "app@20261210", "app@3f2a9c1", "3f2a9c1", "0012345", "1e3", "nightly", " 1.0.0", "1.0.0.0", "1.0.0.7", "app@1.0.0.7", "1.0.0.0.1"}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for range 50_000 {
		seen := map[string]time.Time{}
		for _, name := range names {
			if n := rand.IntN(4); n > 0 {
				seen[name] = at.AddDate(0, 0, n)
			}
		}
		a, b := names[rand.IntN(len(names))], names[rand.IntN(len(names))]
		if with, without := CompareReleases(a, b, seen), CompareReleases(a, b, nil); !NeedsFirstSeen(a, b) && with != without {
			t.Fatalf("CompareReleases(%q, %q) = %d with times, %d without", a, b, with, without)
		}
		if with, without := CameAfter(a, b, seen, true), CameAfter(a, b, nil, true); !NeedsFirstSeen(a, b) && with != without {
			t.Fatalf("CameAfter(%q, %q) = %t with times, %t without", a, b, with, without)
		}
	}
}

// Versions of one package were ordered by the time they were first seen before.
func TestPackageVersions(t *testing.T) {
	early, late := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 9, 0, 0, 0, 0, time.UTC)
	before := func(a, b string, seen map[string]time.Time) int {
		if allSemver([]string{a, b}) {
			return CompareReleases(a, b, nil)
		}
		return compareSeen(a, b, seen)
	}
	for _, c := range []struct {
		name, a, b string // a is seen after b
		old, new   int
	}{
		{"next version", "app@1.10.0", "app@1.9.0", 1, 1},
		{"late patch of an older line", "app@1.2.9", "app@2.0.0", 1, -1},
		{"pre-release seen after the release", "app@2.0.0-rc.1", "app@2.0.0", 1, -1},
		{"package with a scope", "@org/app@1.2.9", "@org/app@2.0.0", 1, -1},
		{"build does not matter for other versions", "app@1.2.9+900", "app@2.0.0+1", 1, -1},
		{"other build of a version", "app@2.0.0+1", "app@2.0.0+2", 1, 1},
		{"with and without a build", "app@2.0.0", "app@2.0.0+2", 1, 1},
		{"other package", "web@1.0.0", "app@2.0.0", 1, 1},
		{"package and plain version", "1.0.0", "app@2.0.0", 1, 1},
		{"commit hash", "app@3f2a9c1", "app@b81e004", 1, 1},
		{"commit hash of digits", "app@1234567", "app@7654321", 1, 1},
		{"plain version", "1.2.9", "2.0.0", -1, -1},
		{"other build of a plain version", "2.0.0+1", "2.0.0+2", 0, 0},
	} {
		seen := map[string]time.Time{c.a: late, c.b: early}
		if got := before(c.a, c.b, seen); got != c.old {
			t.Errorf("%s: before %d, want %d", c.name, got, c.old)
		}
		if got := CompareReleases(c.a, c.b, seen); got != c.new || CompareReleases(c.b, c.a, seen) != -c.new {
			t.Errorf("%s: now %d, want %d", c.name, got, c.new)
		}
	}

	seen := map[string]time.Time{"app@2.0.0+1": early, "app@2.0.0+2": early.Add(time.Hour), "app@1.2.9": late, "web@1.0.0": early.Add(2 * time.Hour)}
	if got := Newest([]string{"app@2.0.0+1", "app@1.2.9", "app@2.0.0+2"}, seen); got != "app@2.0.0+2" {
		t.Errorf("newest of one package = %q", got)
	}
	// Two packages have no common order of versions, so the time decides for all.
	if got := Newest([]string{"app@2.0.0+1", "app@1.2.9", "web@1.0.0"}, seen); got != "app@1.2.9" {
		t.Errorf("newest of two packages = %q", got)
	}
	// 2.0.0 is the higher version, but it was there before the newest release.
	if CameAfter("app@2.0.0+1", "app@1.2.9", seen, false) {
		t.Error("an older release came after the newest one")
	}
	if !CameAfter("app@2.0.0+1", "app@1.2.9", seen, true) {
		t.Error("if versions order all releases, the time does not matter")
	}
	seen["app@2.0.1"] = late.Add(time.Hour)
	if !CameAfter("app@2.0.1", "app@1.2.9", seen, false) || !CameAfter("app@2.0.1", "app@2.0.0+1", seen, false) {
		t.Error("a new release did not come after the newest one")
	}
	for _, c := range []struct {
		releases []string
		want     bool
	}{
		{nil, true}, {[]string{"1.0.0", "v2", "1.2.3.4"}, true}, {[]string{"app@1.0.0", "app@1.2.3.4+7"}, true},
		{[]string{"1.0.0", "nightly"}, false}, {[]string{"app@1.0.0", "web@1.0.0"}, false}, {[]string{"app@1.0.0", "1.0.0"}, false}, {[]string{"app@1.0", "app@2"}, false},
	} {
		if got := OneOrder(c.releases); got != c.want {
			t.Errorf("OneOrder(%q) = %t", c.releases, got)
		}
	}
}

// Four numbers are usual in .NET apps.
func TestFourNumbers(t *testing.T) {
	sorted := []string{"1.2.2.9", "1.2.3-rc.1", "1.2.3.0-rc.2", "1.2.3", "1.2.3.4-rc.1", "1.2.3.4", "1.2.3.10", "1.2.4", "1.10.0.0", "2.0.0.0"}
	for i, a := range sorted {
		for j, b := range sorted {
			for _, prefix := range []string{"", "app@"} {
				if got := CompareReleases(prefix+a, prefix+b, nil); got != cmpInt(i, j) {
					t.Errorf("CompareReleases(%q, %q) = %d, want %d", prefix+a, prefix+b, got, cmpInt(i, j))
				}
			}
		}
	}
	if CompareReleases("1.2.3", "1.2.3.0", nil) != 0 {
		t.Error("1.2.3 and 1.2.3.0 are the same version")
	}
	if _, ok := parse("1.2.3.4.5"); ok {
		t.Error("five numbers are no version")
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
