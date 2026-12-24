package links

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"supermetry/internal/memtest"
)

// What the link cache and the recorder keep must not hold the request.
func TestRequestsLeaveNoLongTextBehind(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	const (
		requests = 4
		margin   = 32 << 10
	)
	long := strings.Repeat("a", 256<<10)
	for _, c := range []struct {
		name string
		get  func(f *fixture, i int, long string) int
		want int
	}{
		{"unknown link", func(f *fixture, i int, long string) int { return f.get(fmt.Sprintf("/l/unknown-%d?%s", i, long)).Code }, http.StatusNotFound},
		{"known link", func(f *fixture, i int, long string) int {
			f.put(Link{ID: int64(i + 1), SiteID: 1, Slug: fmt.Sprintf("known-%d", i), Destination: "https://a.example", Enabled: true})
			return f.get(fmt.Sprintf("/l/known-%d?%s", i, long)).Code
		}, http.StatusFound},
		{"referrer", func(f *fixture, i int, long string) int {
			f.put(Link{ID: 1, SiteID: 1, Slug: "known", Destination: "https://a.example", Enabled: true})
			code := f.get("/l/known", "Referer", fmt.Sprintf("https://site-%d.example/%s", i, long)).Code
			if clicks, _ := f.recorder.snapshot(); len(clicks) != i+1 {
				t.Fatalf("%d clicks wait, want %d", len(clicks), i+1)
			}
			return code
		}, http.StatusFound},
	} {
		t.Run(c.name, func(t *testing.T) {
			kept := func(long string) int {
				return memtest.Kept(func() any {
					f := newFixture(t)
					for i := range requests {
						if code := c.get(f, i, long); code != c.want {
							t.Fatalf("status %d, want %d", code, c.want)
						}
					}
					return f
				})
			}
			if ordinary, got := kept("a"), kept(long); got > ordinary+margin {
				t.Errorf("%d KB kept after %d requests, ordinary ones keep %d KB", got>>10, requests, ordinary>>10)
			}
		})
	}
}

func TestOverlongSlugIsNeitherLookedUpNorCached(t *testing.T) {
	f := newFixture(t)
	if code := f.get("/l/" + strings.Repeat("a", 65)).Code; code != http.StatusNotFound || *f.lookups != 0 || len(f.handler.cache) != 0 {
		t.Fatalf("status %d, %d lookups, %d cached", code, *f.lookups, len(f.handler.cache))
	}
}
