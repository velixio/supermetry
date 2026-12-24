package enrich

import (
	"strings"
	"testing"
)

// The cache is bounded by the number of its entries, so each must be small.
func TestUACacheSkipsVeryLongTexts(t *testing.T) {
	const ua = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
	e := &Enricher{ua: newUACache(10)}
	long := ua + strings.Repeat(" x", uaCacheText)
	if got, want := e.Client(long), e.Client(ua); got.Browser != want.Browser || got.OS != want.OS {
		t.Errorf("a long text is read as %+v, want %+v", got, want)
	}
	if _, ok := e.ua.get(long); ok {
		t.Error("a very long text is cached")
	}
	if _, ok := e.ua.get(ua); !ok {
		t.Error("an ordinary text is not cached")
	}
}
