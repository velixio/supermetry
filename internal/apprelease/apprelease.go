// Package apprelease orders the release strings an app reports.
package apprelease

import (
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
// issue was resolved in. An old name counts as the same release as the long name.
// known is false if two long names have the same old name and older versions stored
// it, so that nothing tells which came first.
func CompareToFix(release, fix string, firstSeen map[string]time.Time) (c int, known bool) {
	if OldNameOf(release, fix) != "" {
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
	pre  []string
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
		if pre == "" {
			return v, false
		}
		v.pre = strings.Split(pre, ".")
		for _, id := range v.pre {
			if id == "" {
				return v, false
			}
		}
	}
	return v, true
}

func compareSemver(a, b version) int {
	for i := range a.core {
		if a.core[i] != b.core[i] {
			if a.core[i] > b.core[i] {
				return 1
			}
			return -1
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return 0
	case len(a.pre) == 0:
		return 1 // a release sorts above its own pre-releases
	case len(b.pre) == 0:
		return -1
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		if c := comparePreID(a.pre[i], b.pre[i]); c != 0 {
			return c
		}
	}
	return cmpInt(len(a.pre), len(b.pre))
}

func comparePreID(a, b string) int {
	an, aerr := strconv.ParseUint(a, 10, 64)
	bn, berr := strconv.ParseUint(b, 10, 64)
	switch {
	case aerr == nil && berr == nil:
		if an != bn {
			if an > bn {
				return 1
			}
			return -1
		}
		return 0
	case aerr == nil:
		return -1 // numeric identifiers sort below alphanumeric ones
	case berr == nil:
		return 1
	}
	return strings.Compare(a, b)
}

func cmpInt(a, b int) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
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

// compareVersions compares two plain versions or two versions of one package. ok
// is false if a and b are something else, or two builds of one package's version.
func compareVersions(a, b string) (c int, ok bool) {
	if va, ok := parse(a); ok {
		if vb, ok := parse(b); ok {
			return compareSemver(va, vb), true
		}
	}
	pa, va, aok := parsePackage(a)
	pb, vb, bok := parsePackage(b)
	if !aok || !bok || pa != pb {
		return 0, false
	}
	c = compareSemver(va, vb)
	return c, c != 0 || a == b
}

// CompareReleases returns 1, 0 or -1 as a sorts after, with or before b.
// Plain semantic versions, and versions of the same package (package@version),
// compare as versions. Any other pair, also two builds of the same version of a
// package, compares by the time each release was first seen (an unknown release
// counts as never seen, so it sorts oldest); ties fall back to string order so
// the result is deterministic. firstSeen needs the names of WithOldNames.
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
	return release != fix && !ok && OldNameOf(release, fix) == ""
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
	plain := allSemver(out)
	versions := plain || onePackage(out)
	sort.SliceStable(out, func(i, j int) bool {
		if versions {
			if c, _ := compareVersions(out[i], out[j]); c != 0 {
				return c > 0
			}
		}
		if plain {
			return strings.Compare(out[i], out[j]) > 0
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
