package sentryingest

import (
	"regexp"
	"strings"

	"supermetry/internal/appingest"
	"supermetry/internal/scrub"
	"supermetry/internal/textcut"
)

// Short names for the scrubber, which this package calls in many places.

type textKind = scrub.Kind

const (
	textProse    = scrub.Prose
	textCode     = scrub.Code
	textFrame    = scrub.Frame
	textPath     = scrub.Path
	textGrouping = scrub.Grouping
)

func scrubText(s string, kind textKind) string { return scrub.Text(s, kind) }

func cutUTF8(s string, limit int) string { return scrub.CutUTF8(s, limit) }

func clip(s string, limit int) string { return scrub.Clip(s, limit) }

func scrubClip(s string, limit int) string { return scrub.ClipProse(s, limit) }

func scrubClipKind(s string, limit int, kind textKind) string { return scrub.ClipKind(s, limit, kind) }

// ScrubText removes personal data and secrets from free text: JWTs, bearer
// tokens, "password=..." pairs, well-known API key shapes, emails, UUIDs, IPs,
// card numbers (Luhn-valid), home-directory names, long token-like strings and
// long digit runs. The values of secret-looking names are masked in quotes and
// in JSON, YAML, environment and query style too (see maskSecrets). Input beyond
// 64 KiB is cut first. Versions that look like an email or IP address stay where
// that is certain, see versions.go of package scrub.
func ScrubText(s string) string { return textcut.Own(scrub.Text(s, scrub.Prose), s) }

// GroupingText is the text a message or an exception value groups by. Grouping
// keys are computed from what the scrubber made before it knew maskSecrets and versions, so
// that existing issues keep their events. The result must only be hashed, never
// stored or logged.
func GroupingText(s string) string { return textcut.Own(scrub.Text(s, scrub.Grouping), s) }

// GroupsAsShown reports, cheaply, that GroupingText and ScrubText are the same
// for s.
func GroupsAsShown(s string) bool { return scrub.GroupsAsShown(s) }

// maxStackText is more than the 4 KiB that ScrubFrames keeps.
const maxStackText = 12 << 10

// stackFrame matches the lines of a stack trace that name a function or a place.
// The others can carry the error's message.
var stackFrame = regexp.MustCompile(`^(?:\s|#\d+\s|\d+:\s|at\s|File "|goroutine \d|[\w./\\<>$~@-]+:\d+(?::\d+)?(?::in .*['` + "`" + `])?\s*$|[^\s()]+\(.*\)\s*$|[^\s@]*@\S+:\d+:\d+\s*$)`)

// ScrubStackText scrubs a stack trace sent as one text. Paths are shortened
// first: a placeholder inside a path would end it.
func ScrubStackText(s string) string {
	lines := strings.Split(cutUTF8(s, maxStackText), "\n")
	if len(s) > maxStackText {
		lines = lines[:len(lines)-1] // cut in the middle: a part of a secret may not look like one
	}
	kind := textProse
	source := scrub.SourceLines{Clip: func(l string) string { return scrubText(l, kind) }}
	for i, l := range lines {
		kind = textProse
		if stackFrame.MatchString(l) {
			kind = textFrame
		}
		lines[i] = source.Scrub(appingest.ScrubFrames(l))
	}
	return textcut.Own(appingest.ScrubFrames(strings.Join(lines, "\n")), s)
}
