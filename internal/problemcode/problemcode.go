// Package problemcode gives the error texts of the API stable codes, by which the
// dashboard shows them in the language of the user. A text can be changed without
// changing its code. Texts about malformed requests, which only the authors of API
// clients see, have none.
package problemcode

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Each entry of codes.json is a code and the texts that it stands for. A text can have
// values, as in "at most {count} pixels"; they are sent beside the code. {any} stands
// for what a person entered, and is not sent.
//
//go:embed codes.json
var source []byte

type pattern struct {
	code string
	text *regexp.Regexp
}

var (
	exact    = map[string]string{}
	patterns []pattern
	value    = regexp.MustCompile(`\\\{([a-z_]+)\\\}`)
	// The only values that are sent. None of them can hold what a person entered.
	values = map[string]string{"count": `[0-9]+`, "date": `[0-9]{4}-[0-9]{2}-[0-9]{2}`}
)

func init() {
	var entries [][]string
	if err := json.Unmarshal(source, &entries); err != nil {
		panic(fmt.Sprintf("problemcode: %v", err))
	}
	for _, entry := range entries {
		for _, text := range entry[1:] {
			if strings.Contains(text, "{") {
				expression := value.ReplaceAllStringFunc(regexp.QuoteMeta(text), func(found string) string {
					name := value.FindStringSubmatch(found)[1]
					if name == "any" {
						return `.*`
					}
					if values[name] == "" {
						panic("problemcode: unknown value " + name)
					}
					return `(?P<` + name + `>` + values[name] + `)`
				})
				patterns = append(patterns, pattern{entry[0], regexp.MustCompile(`^` + expression + `$`)})
				continue
			}
			exact[text] = entry[0]
		}
	}
}

// Of returns the code of an error text and the values in it, or "" if it has none.
func Of(text string) (code string, params map[string]string) {
	if code, ok := exact[text]; ok {
		return code, nil
	}
	for _, p := range patterns {
		match := p.text.FindStringSubmatch(text)
		if match == nil {
			continue
		}
		params = make(map[string]string, len(match)-1)
		for i, name := range p.text.SubexpNames()[1:] {
			params[name] = match[i+1]
		}
		return p.code, params
	}
	return "", nil
}
