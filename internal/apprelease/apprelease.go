// Package apprelease orders the release strings an app reports.
package apprelease

import (
	"cmp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxLength is the longest release name in bytes, in uploads, events, filters and
// the API alike. A name that one of them cuts no longer matches the others.
const MaxLength = 200

// oldLength is where events, sessions and spans cut a release name up to
// version 0.1.38. The cut names are still stored.
const oldLength = 64

// oldName returns the name that older versions stored for a release.
func oldName(release string) string {
	if len(release) <= oldLength {
		return release
	}
	cut := oldLength
	for cut > 0 && !utf8.RuneStart(release[cut]) {
		cut--
	}
	return release[:cut]
}

// WithOldNames returns releases and the names that older versions stored for
// them: a comparison by time needs the first seen times of both.
func WithOldNames(releases []string) []string {
	out := slices.Clone(releases)
	for _, r := range releases {
		if old := oldName(r); old != r {
			out = append(out, old)
		}
	}
	return out
}

// StartedAt dates a release back to when its old name was first seen. Otherwise
// every old build with a long name would count as new after the update. A release
// that has only been seen with its old name gets that time too.
func StartedAt(release string, firstSeen map[string]time.Time) time.Time {
	seen, ok := firstSeen[release]
	if old, stored := firstSeen[oldName(release)]; stored && (!ok || old.Before(seen)) {
		return old
	}
	return seen
}

// OldNameOf returns the shorter of the two names if older versions stored it for
// the other one, and "" otherwise.
func OldNameOf(a, b string) string {
	switch {
	case a != b && oldName(a) == b:
		return b
	case a != b && oldName(b) == a:
		return a
	}
	return ""
}

// CompareToFix is CompareReleases for the release of an event and the one its
// issue was resolved in. An old name counts as the same release as the long name,
// and so do two names of SameVersion.
// known is false if two long names have the same old name and older versions stored
// it, so that nothing tells which came first.
func CompareToFix(release, fix string, firstSeen map[string]time.Time) (c int, known bool) {
	if OldNameOf(release, fix) != "" || SameVersion(release, fix) {
		return 0, true
	}
	c, old := CompareReleases(release, fix, firstSeen), oldName(fix)
	if !NeedsFirstSeen(release, fix) || oldName(release) != old {
		return c, true
	}
	_, stored := firstSeen[old]
	return c, !stored
}

type version struct {
	core [4]uint64
	pre  string // the text after "-"
	// word and nums order pre-releases. The word is one of preWords, or "" if pre is
	// something else, mostly a commit or the distance to a tag, which has no order.
	word string
	nums []uint64
}

// preWords are the names of pre-releases.
var preWords = []string{"alpha", "beta", "canary", "dev", "next", "pre", "preview", "rc", "snapshot"}

// shortHash is how long git makes a short commit hash at least.
const shortHash = 7

// preRelease reads a word of preWords and the numbers after it: rc, rc1, rc.1,
// preview.3.24172. What follows them, such as a commit, does not count. A number with
// as many digits as a short commit hash can be one, so it does not count either.
func preRelease(pre string) (word string, nums []uint64) {
	pre = strings.ToLower(pre)
	end := strings.IndexFunc(pre, func(r rune) bool { return r < 'a' || r > 'z' })
	if end < 0 {
		end = len(pre)
	}
	word = pre[:end]
	if !slices.Contains(preWords, word) {
		return "", nil
	}
	for _, id := range strings.FieldsFunc(pre[end:], func(r rune) bool { return r == '.' || r == '-' }) {
		n, err := strconv.ParseUint(id, 10, 64)
		if err != nil || len(id) >= shortHash {
			break
		}
		nums = append(nums, n)
	}
	return word, nums
}

// parse reads a semantic version with an optional leading "v", up to four
// numeric core parts (.NET apps have four) and an optional pre-release. Missing
// parts are 0. Build metadata is ignored.
func parse(s string) (version, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	var v version
	core, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil || p == "" {
			return v, false
		}
		v.core[i] = n
	}
	if hasPre {
		if slices.Contains(strings.Split(pre, "."), "") {
			return v, false
		}
		v.pre = pre
		v.word, v.nums = preRelease(pre)
	}
	return v, true
}

// compare orders by the numbers. For the same numbers, pre-releases come before
// everything else and in the order of their words and numbers. 0 means that the
// versions do not tell more.
func (a version) compare(b version) int {
	if c := slices.Compare(a.core[:], b.core[:]); c != 0 {
		return c
	}
	switch {
	case a.word != "" && b.word != "":
		return cmp.Or(strings.Compare(a.word, b.word), slices.Compare(a.nums, b.nums))
	case a.word != "":
		return -1
	case b.word != "":
		return 1
	}
	return 0
}

// parsePackage reads package@version, the name that Sentry SDKs recommend. The
// version needs a dot, so that a commit hash of digits only is none. A name that is
// as long as the old names can be cut inside its version: 1.2.1 of 1.2.10.
func parsePackage(s string) (string, version, bool) {
	i := strings.LastIndexByte(s, '@')
	if i < 1 || len(s) == oldLength {
		return "", version{}, false
	}
	core, _, _ := strings.Cut(s[i+1:], "+")
	core, _, _ = strings.Cut(core, "-")
	v, ok := parse(s[i+1:])
	return s[:i], v, ok && strings.Contains(core, ".")
}

// versionsOf returns the versions in a and b if both are plain ones or both are of
// one package.
func versionsOf(a, b string) (va, vb version, ok bool) {
	if va, ok := parse(a); ok {
		if vb, ok := parse(b); ok {
			return va, vb, true
		}
	}
	pa, va, aok := parsePackage(a)
	pb, vb, bok := parsePackage(b)
	return va, vb, aok && bok && pa == pb
}

// compareVersions compares two plain versions or two versions of one package. ok
// is false if that does not order them: a and b are something else, or two builds
// with the same numbers, such as 1.2.3 and 1.2.3-3f2a9c1.
func compareVersions(a, b string) (c int, ok bool) {
	if a == b {
		return 0, true
	}
	if va, vb, ok := versionsOf(a, b); ok {
		c = va.compare(vb)
	}
	return c, c != 0
}

// SameVersion reports whether a and b are one release: the same name, or plain
// versions that differ only in a "v", in zeros at the end or in the build metadata.
func SameVersion(a, b string) bool {
	if a == b {
		return true
	}
	va, aok := parse(a)
	vb, bok := parse(b)
	return aok && bok && va.core == vb.core && va.pre == vb.pre
}

// CompareReleases returns 1, 0 or -1 as a sorts after, with or before b.
// Plain semantic versions, and versions of the same package (package@version),
// compare as versions: by their numbers, then pre-releases such as rc.1 before the
// rest. Any other pair, also two builds with the same numbers, compares by the time
// each release was first seen (an unknown release counts as never seen, so it sorts
// oldest); ties fall back to string order so the result is deterministic. firstSeen
// needs the names of WithOldNames.
func CompareReleases(a, b string, firstSeen map[string]time.Time) int {
	if c, ok := compareVersions(a, b); ok {
		return c
	}
	return compareSeen(a, b, firstSeen)
}

// CameAfter reports whether release is known to be later than newest, the newest
// release of the project when an issue was resolved in its next one. If versions order
// all releases of the project (oneOrder), the higher version is the later one. If not,
// newest is the one first seen last, which can be a late patch of an older line. So
// a higher version alone does not make release later: it must have come later too.
func CameAfter(release, newest string, firstSeen map[string]time.Time, oneOrder bool) bool {
	c, known := CompareToFix(release, newest, firstSeen)
	return known && c > 0 && (oneOrder || compareSeen(release, newest, firstSeen) > 0)
}

// NeedsFirstSeen reports whether CompareToFix orders release and fix by time.
func NeedsFirstSeen(release, fix string) bool {
	_, ok := compareVersions(release, fix)
	return !ok && !SameVersion(release, fix) && OldNameOf(release, fix) == ""
}

// MaybeNewer reports whether release can be newer than fix by what the names tell.
// A pre-release after a build that names a commit, 1.2.3-rc.1 after 1.2.3-3f2a9c1,
// can be, although it sorts before that: such builds come before the release too.
func MaybeNewer(release, fix string) bool {
	if HigherVersion(release, fix) || NeedsFirstSeen(release, fix) {
		return true
	}
	r, f, ok := versionsOf(release, fix)
	return ok && r.core == f.core && r.word != "" && f.word == "" && f.pre != "" && OldNameOf(release, fix) == ""
}

// HigherVersion reports whether the names alone tell that release is newer than fix.
// For these CameAfter needs to know all releases of the project.
func HigherVersion(release, fix string) bool {
	c, ok := compareVersions(release, fix)
	return ok && c > 0 && OldNameOf(release, fix) == ""
}

// OneOrder reports whether versions order all of the releases: each is a plain
// version, or all are versions of one package.
func OneOrder(releases []string) bool {
	return allSemver(releases) || onePackage(releases)
}

// compareSeen compares the same three values for every pair, so it has no cycles:
// when the releases started, when they were first seen with their full names, and
// the names. The second one orders builds that have one old name.
func compareSeen(a, b string, firstSeen map[string]time.Time) int {
	if c := StartedAt(a, firstSeen).Compare(StartedAt(b, firstSeen)); c != 0 {
		return c
	}
	if c := firstSeen[a].Compare(firstSeen[b]); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func allSemver(releases []string) bool {
	for _, r := range releases {
		if _, ok := parse(r); !ok {
			return false
		}
	}
	return true
}

// onePackage reports whether all releases are versions of the same package.
func onePackage(releases []string) bool {
	first := ""
	for i, r := range releases {
		name, _, ok := parsePackage(r)
		if !ok || i > 0 && name != first {
			return false
		}
		first = name
	}
	return true
}

// SortNewestFirst orders a release set newest first. One mode applies to the
// whole set (versions when every release is a plain version or all are versions
// of one package, first-seen otherwise), so the order stays transitive.
func SortNewestFirst(releases []string, firstSeen map[string]time.Time) []string {
	out := append([]string(nil), releases...)
	versions := OneOrder(out)
	sort.SliceStable(out, func(i, j int) bool {
		if versions {
			return CompareReleases(out[i], out[j], firstSeen) > 0
		}
		return compareSeen(out[i], out[j], firstSeen) > 0
	})
	return out
}

// Newest returns the newest release of the set, or "" when it is empty.
func Newest(releases []string, firstSeen map[string]time.Time) string {
	if len(releases) == 0 {
		return ""
	}
	return SortNewestFirst(releases, firstSeen)[0]
}
