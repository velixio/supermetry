// Package apprelease orders the release strings an app reports.
package apprelease

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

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
// version needs a dot, so that a commit hash of digits only is none.
func parsePackage(s string) (string, version, bool) {
	i := strings.LastIndexByte(s, '@')
	if i < 1 {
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
// the result is deterministic.
func CompareReleases(a, b string, firstSeen map[string]time.Time) int {
	if c, ok := compareVersions(a, b); ok {
		return c
	}
	return compareSeen(a, b, firstSeen)
}

// CameAfter reports whether release is later than newest, the newest release of
// the project when an issue was resolved in its next one. If versions order all
// releases of the project (oneOrder), the higher version is the later one. If not,
// newest is the one first seen last, which can be a late patch of an older line. So
// a higher version alone does not make release later: it must have come later too.
func CameAfter(release, newest string, firstSeen map[string]time.Time, oneOrder bool) bool {
	return CompareReleases(release, newest, firstSeen) > 0 && (oneOrder || compareSeen(release, newest, firstSeen) > 0)
}

// NeedsFirstSeen reports whether CompareReleases reads firstSeen for a and b.
func NeedsFirstSeen(a, b string) bool {
	_, ok := compareVersions(a, b)
	return a != b && !ok
}

// HigherVersion reports whether the names alone tell that a is newer than b. For
// these CameAfter needs to know all releases of the project.
func HigherVersion(a, b string) bool {
	c, ok := compareVersions(a, b)
	return ok && c > 0
}

// OneOrder reports whether versions order all of the releases: each is a plain
// version, or all are versions of one package.
func OneOrder(releases []string) bool {
	return allSemver(releases) || onePackage(releases)
}

func compareSeen(a, b string, firstSeen map[string]time.Time) int {
	ta, tb := firstSeen[a], firstSeen[b]
	switch {
	case ta.After(tb):
		return 1
	case ta.Before(tb):
		return -1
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
