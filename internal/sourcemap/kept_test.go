package sourcemap

import (
	"encoding/json"
	"strings"
	"testing"

	"supermetry/internal/memtest"
)

// An event keeps some lines around a position, not the source file.
func TestSourceContextDoesNotKeepTheFile(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	raw, err := json.Marshal(map[string]any{
		"version": 3, "sources": []string{"a.js"}, "names": []string{}, "mappings": "AAAA",
		"sourcesContent": []string{"one\r\ntwo\nthree\n" + strings.Repeat("// more\n", 128<<10)},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := func() any {
		m, err := ParseMap(raw)
		if err != nil {
			t.Fatal(err)
		}
		pre, cur, post := m.SourceContext("a.js", 2, 1)
		if len(pre) != 1 || pre[0] != "one" || cur != "two" || len(post) != 1 || post[0] != "three" {
			t.Fatalf("got %q %q %q", pre, cur, post)
		}
		return []any{pre, cur, post}
	}
	if kept := memtest.Kept(lines); kept > 32<<10 {
		t.Errorf("%d KB kept for three lines", kept>>10)
	}
}
