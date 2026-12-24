// Package textcut shortens text without keeping the long original in memory.
// A substring shares the memory of the text it was cut from, so a short part
// of a request that waits in a queue or a cache would hold all of it.
package textcut

import "strings"

// Own returns part, which was made from whole, as text of its own. It copies
// only when part is shorter.
func Own(part, whole string) string {
	if len(part) < len(whole) {
		return strings.Clone(part)
	}
	return part
}

// TrimSpace is strings.TrimSpace, with a copy when something was trimmed.
func TrimSpace(s string) string { return Own(strings.TrimSpace(s), s) }

// ToValidUTF8 is strings.ToValidUTF8, with a copy when the result is shorter:
// its buffer is as large as s.
func ToValidUTF8(s, replacement string) string {
	return Own(strings.ToValidUTF8(s, replacement), s)
}
