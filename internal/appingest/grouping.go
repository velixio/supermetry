package appingest

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"

	"supermetry/internal/apprules"
)

// Grouping versions. Version 1 is Fingerprint (the app-events wire format);
// version 2 is the default key of Sentry events. Version 3 adds two things to
// version 2: the source location of an anonymous function, and stacks the SDK
// sent under "threads". An event that has neither keeps its version 2 key, so
// both versions are current. An event with a version 3 key also carries its
// version 2 key as an alias, and the writer leaves it on the issue that already
// has that key. Never change what version 2 computes: existing issues are found
// by it.
const (
	GroupingVersionV1       int16 = 1
	GroupingVersion         int16 = 2
	GroupingVersionV3       int16 = 3
	groupingInAppFrameLimit       = 10
	groupingChainLimit            = 5
)

var (
	digitRun    = regexp.MustCompile(`\d+`)
	spaceRun    = regexp.MustCompile(`\s+`)
	defaultPart = map[string]struct{}{"{{ default }}": {}, "{{default}}": {}}
)

// Grouping is the result of grouping one event.
type Grouping struct {
	Fingerprint string
	Version     int16
	Aliases     []string // for Event.GroupingAliases
}

// GroupingKey computes the issue fingerprint of a scrubbed event.
//
// Default grouping hashes, per exception in the chain, the type and the
// innermost in-app frames (module or file, and function; never line numbers).
// When no frame is in-app all frames count. If the innermost of those frames is
// an anonymous function, its source line stands for the name (see
// anonymousLocation). An exception without frames, or an event without
// exceptions, groups by kind, type and a template of the scrubbed text (digits
// replaced), so "Order 12 failed" and "Order 9 failed" meet. A message with a
// stack groups by its text and the frame that sent it, or by its text and all
// the frames above when it is a crash (a Go panic with a string). An SDK
// fingerprint replaces the default; the element "{{ default }}" stands for it,
// so ["{{ default }}", "tenant-x"] splits by tenant. body must already be
// scrubbed (the normaliser does that).
func GroupingKey(ev Event, body Body, sdkFingerprint []string) (string, int16) {
	return GroupingKeyRules(ev, body, sdkFingerprint, nil)
}

// GroupingKeyRules is GroupingKey with the project's grouping rules; see Group.
func GroupingKeyRules(ev Event, body Body, sdkFingerprint []string, rules *apprules.Set) (string, int16) {
	g := Group(ev, body, sdkFingerprint, rules)
	return g.Fingerprint, g.Version
}

// Group computes the key with the project's grouping rules, and its aliases: the first matching rule replaces the computed key (and any SDK
// fingerprint) with "{{rule}}:<fingerprint>", where a "{{ default }}" token in
// the fingerprint stands for the default grouping text, so it keeps the default
// key and appends. rules may be nil.
func Group(ev Event, body Body, sdkFingerprint []string, rules *apprules.Set) Grouping {
	old := groupingHash(GroupingVersion, groupingParts(ev, withoutThreadStacks(body), sdkFingerprint, rules, defaultGrouping))
	located := false
	parts := groupingParts(ev, body, sdkFingerprint, rules, func(ev Event, body Body) string {
		text, v3 := defaultGroupingV3(ev, body)
		located = located || v3
		return text
	})
	g := Grouping{Version: GroupingVersion}
	if located {
		g.Version = GroupingVersionV3
	}
	g.Fingerprint = groupingHash(g.Version, parts)
	if g.Fingerprint != old {
		g.Aliases = []string{old}
	}
	return g
}

func groupingHash(version int16, parts []string) string {
	sum := sha256.Sum256([]byte("v" + strconv.Itoa(int(version)) + "\x00" + strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func groupingParts(ev Event, body Body, sdkFingerprint []string, rules *apprules.Set, defaultText func(Event, Body) string) []string {
	if fp, ok := matchGroupingRule(ev, body, rules); ok {
		if strings.Contains(fp, "{{") {
			def := defaultText(ev, body)
			for token := range defaultPart {
				fp = strings.ReplaceAll(fp, token, def)
			}
		}
		return []string{"{{rule}}:" + fp}
	}
	if len(sdkFingerprint) == 0 {
		return []string{defaultText(ev, body)}
	}
	var parts []string
	for _, p := range sdkFingerprint {
		if _, ok := defaultPart[strings.TrimSpace(p)]; ok {
			p = defaultText(ev, body)
		}
		parts = append(parts, "c:"+p)
	}
	return parts
}

// withoutThreadStacks is the body as version 2 saw it.
func withoutThreadStacks(body Body) Body {
	var out []Exception
	for i, ex := range body.Exceptions {
		if ex.Thread != nil && out == nil {
			out = append(make([]Exception, 0, len(body.Exceptions)), body.Exceptions[:i]...)
		}
		if ex.Thread == nil {
			if out != nil {
				out = append(out, ex)
			}
			continue
		}
		if !ex.ForMessage {
			ex.Frames = nil
			out = append(out, ex)
		}
	}
	if out != nil {
		body.Exceptions = out
	}
	return body
}

func groupingChain(body Body) []Exception {
	if n := len(body.Exceptions); n > groupingChainLimit {
		return body.Exceptions[n-groupingChainLimit:]
	}
	return body.Exceptions
}

// defaultGrouping is the version 2 text.
func defaultGrouping(ev Event, body Body) string {
	var b strings.Builder
	b.WriteString("d:" + ev.Kind)
	for _, ex := range groupingChain(body) {
		b.WriteString("\x01" + ex.Type)
		frames := groupingFrames(ex.Frames)
		if len(frames) == 0 {
			b.WriteString("\x02" + template(ex.Value))
			continue
		}
		for _, f := range frames {
			b.WriteString("\x03" + frameKey(f))
		}
	}
	if len(body.Exceptions) == 0 {
		b.WriteString("\x04" + template(body.Message))
	}
	return b.String()
}

// defaultGroupingV3 is the version 3 text. v3 is false when the event has
// nothing version 3 treats differently; the text is then the version 2 text.
func defaultGroupingV3(ev Event, body Body) (text string, v3 bool) {
	var b strings.Builder
	b.WriteString("d:" + ev.Kind)
	for _, ex := range groupingChain(body) {
		b.WriteString("\x01" + ex.Type)
		frames := groupingFrames(ex.Frames)
		if ex.ForMessage {
			v3 = true
			b.WriteString("\x04" + template(body.Message))
			if ev.Kind != "crash" && len(frames) > 1 {
				frames = frames[:1] // the callers of a shared logging function do not split its message
			}
		} else if ex.Thread != nil {
			v3 = true
		}
		if len(frames) == 0 {
			b.WriteString("\x02" + template(ex.Value))
			continue
		}
		for i, f := range frames {
			if i == 0 && anonymousForGrouping(f) {
				v3 = true
				b.WriteString("\x05" + anonymousLocation(f, firstOf(ex.Value, body.Message)))
				continue
			}
			b.WriteString("\x03" + frameKey(f))
		}
	}
	if len(body.Exceptions) == 0 {
		b.WriteString("\x04" + template(body.Message))
	}
	return b.String(), v3
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// groupingFrames returns the innermost in-app frames (all frames when none is
// in-app), innermost first. SDKs send the oldest call first.
func groupingFrames(frames []Frame) []Frame {
	var pick []Frame
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].InApp {
			pick = append(pick, frames[i])
		}
	}
	if len(pick) == 0 {
		for i := len(frames) - 1; i >= 0; i-- {
			pick = append(pick, frames[i])
		}
	}
	if len(pick) > groupingInAppFrameLimit {
		pick = pick[:groupingInAppFrameLimit]
	}
	return pick
}

func frameKey(f Frame) string {
	where := f.Module
	if where == "" {
		where = f.Filename
	}
	if where == "" {
		where = f.Package
	}
	return where + "|" + f.Function
}

// template normalises scrubbed text for stackless grouping.
func template(s string) string {
	s = digitRun.ReplaceAllString(s, "#")
	return strings.TrimSpace(spaceRun.ReplaceAllString(s, " "))
}
