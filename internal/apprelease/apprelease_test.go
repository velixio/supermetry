package apprelease

import (
	"cmp"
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
	compareToFix := func(a, b string, seen map[string]time.Time) int {
		c, _ := CompareToFix(a, b, seen)
		return c
	}
	names := []string{"", "1", "1.0.0", "v1.0.0", "1.0.0+b1", "1.0.0-rc.1", "1.0.0-", "1.0.0-3f2a9c1", "app@1.0.0-5-g3f2a9c1", "app@1.0.0-rc.1", "1.10.0", "1.9", "app@1.0.0", "app@1.10.0", "app@1.10.0+7", "@org/app@1.9.0",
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
		if with, without := compareToFix(a, b, seen), compareToFix(a, b, nil); !NeedsFirstSeen(a, b) && with != without {
			t.Fatalf("CompareToFix(%q, %q) = %d with times, %d without", a, b, with, without)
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
		if SameVersion(a, b) {
			return 0
		}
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
		{"other build of a plain version", "2.0.0+1", "2.0.0+2", 0, 1},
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
				if got := CompareReleases(prefix+a, prefix+b, nil); got != cmp.Compare(i, j) {
					t.Errorf("CompareReleases(%q, %q) = %d, want %d", prefix+a, prefix+b, got, cmp.Compare(i, j))
				}
			}
		}
	}
	if !SameVersion("1.2.3", "1.2.3.0") {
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
		if got := StartedAt(release, seen); !got.Equal(want) {
			t.Fatalf("StartedAt(%q) = %v, want %v", release, got, want)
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

// The version in a cut name can be a part of the real one: 1.2.1 of 1.2.10. So a
// name of that length goes by time, and the full names by version.
func TestVersionInAnOldName(t *testing.T) {
	at := func(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }
	name := strings.Repeat("a", 58)
	nine, cut, ten, twenty := name+"@1.2.9", name+"@1.2.1", name+"@1.2.10", name+"@1.2.20"
	seen := map[string]time.Time{nine: at(1), cut: at(2)}
	if CompareReleases(cut, nine, seen) != 1 || HigherVersion(nine, cut) || !NeedsFirstSeen(nine, cut) {
		t.Error("the version in a cut name was used")
	}
	if !HigherVersion(twenty, ten) || CompareReleases(ten, twenty, map[string]time.Time{twenty: at(1), ten: at(2)}) != -1 {
		t.Error("the version in a full name was not used")
	}
	if NeedsFirstSeen(ten, cut) || HigherVersion(ten, cut) || CameAfter(ten, cut, seen, false) {
		t.Error("a cut name and its full name are one release")
	}
	if c, known := CompareToFix(twenty, ten, map[string]time.Time{name + "@1.2.2": at(1), cut: at(2)}); c != 1 || !known {
		t.Errorf("full names: %d, %t", c, known)
	}
}

// Text after "-" is a pre-release only if it starts with a word for one. A commit has
// no order, so builds with the same numbers go by time.
func TestSuffixes(t *testing.T) {
	early, late := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 9, 0, 0, 0, 0, time.UTC)
	const byTime = 0
	for _, c := range []struct {
		a, b string // the versions, with and without a package
		want int
	}{
		{"1.2.3-3f2a9c1", "1.2.3-b81e004", byTime},
		{"1.2.3-5-g3f2a9c1", "1.2.3", byTime},
		{"1.2.3-10-gb81e004", "1.2.3-9-g3f2a9c1", byTime},
		{"1.2.3-41", "1.2.3-42", byTime},
		{"1.2.3-nightly.7", "1.2.3", byTime},
		{"1.2.3-hotfix", "1.2.3-rc.1", 1},
		{"1.2.3-3f2a9c1", "1.2.3-rc.1", 1},
		{"1.2.3-3f2a9c1", "1.2.4-rc.1", -1},
		{"1.2.3-9-g3f2a9c1", "1.2.4", -1},
		{"1.2.3", "1.2.3-rc.1", 1},
		{"1.2.3", "1.2.3-SNAPSHOT", 1},
		{"1.2.3-rc.10", "1.2.3-rc.2", 1},
		{"1.2.3-rc10", "1.2.3-rc2", 1},
		{"1.2.3-RC.2", "1.2.3-rc.1", 1},
		{"1.2.3-rc.1", "1.2.3-rc", 1},
		{"1.2.3-rc.1", "1.2.3-beta.7", 1},
		{"1.2.3-preview.3.24172.9", "1.2.3-preview.3.24171.11", 1},
		{"1.2.3-rc.2", "1.2.3-rc.1-5-g3f2a9c1", 1},
		{"1.2.3-rc.1-5-g3f2a9c1", "1.2.3-rc.1", 1},
		{"1.2.3-canary.7-3f2a9c1", "1.2.3-canary.7-b81e004", byTime},
		{"1.2.3-next-1234567", "1.2.3-next-3f2a9c1", byTime}, // a commit of digits only
		{"1.2.3-dev.7654321", "1.2.3-dev.b81e004", byTime},
		{"1.2.3-dev.20261223", "1.2.3-dev.20261222", byTime},
		{"1.2.3-dev.999999", "1.2.3-dev.99999", 1},
		{"1.2.3-dev.20261223", "1.2.3", -1},
	} {
		for _, prefix := range []string{"", "app@"} {
			a, b := prefix+c.a, prefix+c.b
			for i, seen := range []map[string]time.Time{{a: late, b: early}, {a: early, b: late}} {
				want := c.want
				if want == byTime {
					want = 1 - 2*i
				}
				if got := CompareReleases(a, b, seen); got != want {
					t.Errorf("CompareReleases(%q, %q) = %d, want %d", a, b, got, want)
				}
				if got := Newest([]string{b, a}, seen); (got == a) != (want > 0) {
					t.Errorf("newest of %q and %q = %q", a, b, got)
				}
			}
			if NeedsFirstSeen(a, b) != (c.want == byTime) || HigherVersion(a, b) != (c.want > 0) {
				t.Errorf("%q, %q: needs times %t, higher %t", a, b, NeedsFirstSeen(a, b), HigherVersion(a, b))
			}
		}
	}
	for _, c := range []struct {
		release, fix string
		want         bool
	}{
		{"1.2.3-rc.1", "1.2.3", false}, {"1.2.3-rc.1", "1.2.3-3f2a9c1", true}, {"1.2.3-rc.1", "1.2.4-3f2a9c1", false}, {"1.2.3-rc.1", "1.2.3-rc.2", false},
		{"1.2.3-3f2a9c1", "1.2.3", true}, {"1.2.4", "1.2.3", true}, {"1.2.3", "1.2.4", false}, {"v1.2.3", "1.2.3", false}, {"1.2.3+1", "1.2.3+2", false},
	} {
		if got := MaybeNewer(c.release, c.fix); got != c.want {
			t.Errorf("MaybeNewer(%q, %q) = %t", c.release, c.fix, got)
		}
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.2", "1.2.0", true}, {"1.2.3+build5", "1.2.3", true}, {"v1.2.3", "1.2.3", true}, {"1.2.3-rc.1+5", "1.2.3-rc.1", true}, {"app@1.2", "app@1.2", true},
		{"1.2.3-3f2a9c1", "1.2.3", false}, {"app@1.2.3+1", "app@1.2.3+2", false}, {"app@1.2.3", "1.2.3", false},
	} {
		if got := SameVersion(c.a, c.b); got != c.want {
			t.Errorf("SameVersion(%q, %q) = %t", c.a, c.b, got)
		}
		if got, known := CompareToFix(c.a, c.b, map[string]time.Time{c.a: early, c.b: late}); (got == 0) != c.want || !known {
			t.Errorf("CompareToFix(%q, %q) = %d, %t", c.a, c.b, got, known)
		}
	}
}

// Releases that versions order have no cycles, whatever follows the numbers.
func TestVersionsHaveNoCycles(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pick := func(list ...string) string { return list[rand.IntN(len(list))] }
	name := func(prefix string) string {
		n := prefix + pick("1.2", "1.2.3", "1.2.3", "1.2.3.0", "1.2.3.4", "1.2.4") +
			pick("", "", "-rc", "-rc1", "-rc.1", "-RC.1", "-rc.2", "-rc.1-5-g3f2a9c1", "-beta.2", "-beta-2", "-canary.7.3f2a9c1", "-dev", "-dev.7654321", "-dev.b81e004", "-dev.20261223", "-dev.5.1234567", "-dev-999999", "-3f2a9c1", "-b81e004", "-1234567",
				"-5-g3f2a9c1", "-10-gb81e004", "-7", "-hotfix", "-"+strings.Repeat("c", 58)+pick("a", "b"), "-rc.99999999999999999999") + pick("", "", "+1", "+2")
		if prefix == "" {
			n = pick("", "v") + n
		}
		return n
	}
	for range 200_000 {
		prefix := pick("", "app@")
		names := []string{name(prefix), name(prefix), name(prefix)}
		if !OneOrder(names) {
			t.Fatalf("%q are not of one order", names)
		}
		seen := map[string]time.Time{}
		for _, n := range WithOldNames(names) {
			if d := rand.IntN(4); d > 0 {
				seen[n] = at.AddDate(0, 0, d)
			}
		}
		a, b, c := names[0], names[1], names[2]
		ab, bc, ac := CompareReleases(a, b, seen), CompareReleases(b, c, seen), CompareReleases(a, c, seen)
		if ab != -CompareReleases(b, a, seen) || (ab == 0) != (a == b) || ab >= 0 && bc >= 0 && ac != max(ab, bc) {
			t.Fatalf("%q, %q, %q: %d, %d, %d with %v", a, b, c, ab, bc, ac, seen)
		}
		want := SortNewestFirst(names, seen)
		rand.Shuffle(3, func(i, j int) { names[i], names[j] = names[j], names[i] })
		if got := SortNewestFirst(names, seen); !slices.Equal(got, want) {
			t.Fatalf("%q and %q", got, want)
		}
	}
}
