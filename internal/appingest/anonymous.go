package appingest

import (
	"regexp"
	"strings"
	"unicode"
)

const (
	maxLocationText = 200
	// A source line this long, or an error this far into a line, is generated
	// code: it changes with every build. The normaliser cuts lines at 200 bytes.
	generatedLineBytes = 190
	generatedColumn    = 250
)

var (
	// buildHash finds the content hash bundlers put into file names
	// (index-BcD3f9a1.js, main.4f2a9c1b.chunk.js).
	buildHash = regexp.MustCompile(`([-._])([A-Za-z0-9_]{8,})((?:\.chunk|\.bundle|\.min)?\.(?:[mc]?js|css)\b)`)
	hexRun    = regexp.MustCompile(`\b(?:0x)?[0-9a-fA-F]{6,}\b`)
)

// AnonymousFunction reports whether a frame's function has no name of its own:
// what browsers, Node, PHP and Python call an arrow function, a callback, a
// closure or evaluated code. An empty name is not anonymous, it is unknown.
func AnonymousFunction(f Frame) bool {
	name := strings.TrimPrefix(strings.TrimSpace(f.Function), "async ")
	if name == "" {
		return false
	}
	if strings.Contains(name, "{closure") || strings.HasPrefix(name, "?anon_") || strings.Trim(name, "</") == "" {
		return true
	}
	switch name[strings.LastIndexByte(name, '.')+1:] {
	case "?", "<anonymous>", "(anonymous)", "anonymous", "<lambda>":
		return true
	case "eval":
		return f.Colno > 0 // JavaScript frames have columns; elsewhere eval is an ordinary name
	}
	return false
}

// anonymousForGrouping adds what groups like an anonymous function: a nameless
// frame with a source position (a native frame without symbols has none) and
// the top level of a Python script.
func anonymousForGrouping(f Frame) bool {
	if f.InstructionAddr != "" || (f.Lineno <= 0 && f.groupLine() == "") {
		return false
	}
	return f.Function == "" || f.Function == "<module>" || AnonymousFunction(f)
}

// anonymousLocation identifies an anonymous function without a line number,
// which moves with every unrelated edit: by the text of its source line. In
// generated code without a source map the line text is missing or changes with
// every build, so there the error's text, without its variable parts, tells
// errors apart, and the file name loses its build hash.
func anonymousLocation(f Frame, errorText string) string {
	where := f.Module
	if line := sourceLine(f); line != "" {
		if where == "" {
			where = firstOf(f.Filename, f.Package)
		}
		return where + "|" + line
	}
	if where == "" {
		where = firstOf(stripBuildHash(f.Filename), f.Package)
	}
	text := hexRun.ReplaceAllStringFunc(stripBuildHash(cutBytes(errorText, 2*maxLocationText)), func(m string) string {
		if strings.ContainsAny(m, "0123456789") {
			return "#"
		}
		return m
	})
	return where + "|\x06" + cutBytes(template(text), maxLocationText)
}

// sourceLine is the frame's source line with its white space collapsed, or ""
// when it cannot identify a place in the source.
func sourceLine(f Frame) string {
	line := f.groupLine()
	if len(line) >= generatedLineBytes || f.Colno > generatedColumn || strings.Contains(line, "{snip}") {
		return ""
	}
	if f.AbsPath == "" && (strings.Contains(f.Filename, ".min.") || replaceBuildHash(f.Filename, 3, 3) != f.Filename) {
		return "" // AbsPath is set on frames a source map resolved
	}
	if strings.IndexFunc(line, unicode.IsLetter) < 0 {
		return ""
	}
	return strings.TrimSpace(spaceRun.ReplaceAllString(line, " "))
}

// stripBuildHash is lenient: it is only used where the file has no source line,
// so a missed hash would open an issue with every release.
func stripBuildHash(s string) string { return replaceBuildHash(s, 1, 4) }

// replaceBuildHash replaces the build hashes in file names with "#". A part is
// a hash when it is hexadecimal with a digit, or has at least marks digits and
// capitals after its first character and, when it is longer than the usual eight,
// one in every spread characters. Words have fewer: cart-component.js,
// app.MyUserAccountController.js.
func replaceBuildHash(s string, marks, spread int) string {
	return buildHash.ReplaceAllStringFunc(s, func(m string) string {
		sub := buildHash.FindStringSubmatch(m)
		n, digits := 0, 0
		for i, r := range sub[2] {
			if unicode.IsDigit(r) {
				digits++
			}
			if i > 0 && (unicode.IsDigit(r) || unicode.IsUpper(r)) {
				n++
			}
		}
		if n >= marks && (len(sub[2]) == 8 || n*spread >= len(sub[2])) || (digits > 0 && hexString.MatchString(sub[2])) {
			return sub[1] + "#" + sub[3]
		}
		return m
	})
}
