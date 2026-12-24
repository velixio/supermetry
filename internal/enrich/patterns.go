package enrich

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
)

// patternSet finds the first of many case-insensitive patterns that matches a user agent.
//
// Nearly all of the patterns are plain text, some of it only at the beginning or the end.
// All these texts are looked for in one pass: a table tells for each three bytes of the
// user agent which texts have them, at which place. The other patterns are regular
// expressions, and one runs only if a text is there that every match of it contains.
type patternSet struct {
	names  []string
	texts  []patternText
	stored string // the texts, in lower case, one after the other
	// first is by the hash of three bytes the number of a text, from 1, or 0; more follow
	// through patternText.next.
	first       [1 << patternBits]uint16
	expressions []*regexp.Regexp
	// always are the patterns without such a text. The list has none today.
	always []uint16
}

const patternBits = 12

type patternText struct {
	name uint16 // the pattern, by its place in names
	next uint16
	from uint32 // in stored
	size uint16
	at   uint16 // where in the text the three bytes of the table are
	// expression is the number, from 1, of the one to run if the text is found, or 0 if the
	// text is all of the pattern.
	expression uint16
	begin, end bool // the text has to be there
}

func patternHash(a, b, c byte) uint32 {
	return (uint32(a) | uint32(b)<<8 | uint32(c)<<16) * 0x9E3779B1 >> (32 - patternBits)
}

func newPatternSet(patterns []string) (*patternSet, error) {
	const most = 1<<16 - 2
	s := &patternSet{names: patterns}
	var stored strings.Builder
	add := func(name int, text string, expression int, begin, end bool) {
		s.texts = append(s.texts, patternText{
			name: uint16(name), from: uint32(stored.Len()), size: uint16(len(text)),
			expression: uint16(expression), begin: begin, end: end,
		})
		stored.WriteString(text)
	}
	for i, pattern := range patterns {
		source := `(?i)(?:` + pattern + `)`
		tree, err := syntax.Parse(source, syntax.Perl)
		if err != nil {
			return nil, fmt.Errorf("compile crawler list: %w", err)
		}
		if len(pattern) > most {
			return nil, fmt.Errorf("compile crawler list: pattern %d is too long", i)
		}
		if text, begin, end, ok := plainPattern(tree); ok && len(text) >= 3 {
			add(i, text, 0, begin, end)
			continue
		}
		expression, err := regexp.Compile(source)
		if err != nil {
			return nil, fmt.Errorf("compile crawler list: %w", err)
		}
		s.expressions = append(s.expressions, expression)
		needed := neededTexts(tree)
		if shortest(needed) < 3 {
			s.always = append(s.always, uint16(i), uint16(len(s.expressions)))
			continue
		}
		for _, text := range needed {
			add(i, text, len(s.expressions), false, false)
		}
	}
	if len(patterns) > most || len(s.texts) > most {
		return nil, fmt.Errorf("compile crawler list: %d patterns are too many", len(patterns))
	}
	s.stored = strings.Clone(stored.String())
	s.texts = append(make([]patternText, 0, len(s.texts)), s.texts...)
	s.index()
	return s, nil
}

// index enters each text with those three of its bytes that the fewest texts have.
func (s *patternSet) index() {
	users := map[string]int{}
	for i := range s.texts {
		text := s.text(&s.texts[i])
		for at := range len(text) - 2 {
			users[text[at:at+3]]++
		}
	}
	for i := range s.texts {
		entry := &s.texts[i]
		text := s.text(entry)
		best := 0
		for at := range len(text) - 2 {
			if users[text[at:at+3]] < users[text[best:best+3]] {
				best = at
			}
		}
		entry.at = uint16(best)
		first := &s.first[patternHash(text[best], text[best+1], text[best+2])]
		entry.next, *first = *first, uint16(i+1)
	}
}

func (s *patternSet) text(entry *patternText) string {
	return s.stored[entry.from : entry.from+uint32(entry.size)]
}

// find returns the place of the first pattern in the list that matches, or -1. folded is
// ua after foldUA.
func (s *patternSet) find(ua string, folded []byte) int {
	found := len(s.names)
	var tried uint64 // expressions that did not match; from the 65th on, one can run again
	for i := 0; i+3 <= len(folded); i++ {
		for number := s.first[patternHash(folded[i], folded[i+1], folded[i+2])]; number != 0; {
			entry := &s.texts[number-1]
			number = entry.next
			from := i - int(entry.at)
			to := from + int(entry.size)
			if int(entry.name) >= found || from < 0 || to > len(folded) ||
				entry.begin && from != 0 || entry.end && to != len(folded) ||
				string(folded[from:to]) != s.text(entry) {
				continue
			}
			if entry.expression != 0 {
				bit := uint64(1) << (entry.expression - 1)
				if tried&bit != 0 {
					continue
				}
				if tried |= bit; !s.expressions[entry.expression-1].MatchString(ua) {
					continue
				}
			}
			found = int(entry.name)
		}
	}
	for i := 0; i < len(s.always); i += 2 {
		if name := int(s.always[i]); name < found && s.expressions[s.always[i+1]-1].MatchString(ua) {
			found = name
		}
	}
	if found == len(s.names) {
		return -1
	}
	return found
}

// foldUA appends ua in lower case, as (?i) compares the letters a to z: that also takes
// the long s for an s and the Kelvin sign for a k. All else stays, because the texts of a
// patternSet are ASCII.
func foldUA(to []byte, ua string) []byte {
	for i := 0; i < len(ua); i++ {
		c := ua[i]
		switch {
		case 'A' <= c && c <= 'Z':
			c += 'a' - 'A'
		case c == 0xC5 && strings.HasPrefix(ua[i:], "\u017f"):
			c = 's'
			i++
		case c == 0xE2 && strings.HasPrefix(ua[i:], "\u212a"):
			c = 'k'
			i += 2
		}
		to = append(to, c)
	}
	return to
}

// plainPattern returns the text if the pattern is nothing else, perhaps bound to the
// beginning or the end.
func plainPattern(tree *syntax.Regexp) (text string, begin, end, ok bool) {
	parts := []*syntax.Regexp{tree}
	if tree.Op == syntax.OpConcat {
		parts = tree.Sub
	}
	if parts[0].Op == syntax.OpBeginText {
		begin, parts = true, parts[1:]
	}
	if len(parts) > 0 && parts[len(parts)-1].Op == syntax.OpEndText {
		end, parts = true, parts[:len(parts)-1]
	}
	for _, part := range parts {
		more, isText := literalText(part)
		if !isText || part.Flags&syntax.FoldCase == 0 {
			return "", false, false, false
		}
		text += more
	}
	return text, begin, end, text != ""
}

// literalText returns the text of a literal in lower case. Only ASCII counts.
func literalText(tree *syntax.Regexp) (string, bool) {
	if tree.Op != syntax.OpLiteral {
		return "", false
	}
	text := string(tree.Rune)
	for i := range len(text) {
		if text[i] >= 0x80 {
			return "", false
		}
	}
	return strings.ToLower(text), true
}

// neededTexts returns texts of which every match contains at least one, in any case of the
// letters, or nil if it knows none. Among several such choices it takes the one whose
// shortest text is the longest.
func neededTexts(tree *syntax.Regexp) []string {
	switch tree.Op {
	case syntax.OpLiteral:
		if text, ok := literalText(tree); ok {
			return []string{text}
		}
	case syntax.OpCapture, syntax.OpPlus:
		return neededTexts(tree.Sub[0])
	case syntax.OpRepeat:
		if tree.Min > 0 {
			return neededTexts(tree.Sub[0])
		}
	case syntax.OpAlternate:
		var all []string
		for _, sub := range tree.Sub {
			needed := neededTexts(sub)
			if needed == nil {
				return nil
			}
			all = append(all, needed...)
		}
		return all
	case syntax.OpConcat:
		var best []string
		for _, sub := range tree.Sub {
			if needed := neededTexts(sub); shortest(needed) > shortest(best) {
				best = needed
			}
		}
		return best
	}
	return nil
}

func shortest(texts []string) int {
	if len(texts) == 0 {
		return 0
	}
	size := len(texts[0])
	for _, text := range texts {
		size = min(size, len(text))
	}
	return size
}
