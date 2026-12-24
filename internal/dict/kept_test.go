package dict

import (
	"strings"
	"testing"

	"supermetry/internal/memtest"
)

// A stored value is often a part of a request, and stays as long as the process.
func TestStoredValuesDoNotKeepTheRequest(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	if kept := memtest.Kept(func() any {
		d := New(nil)
		d.store(Path, 1, strings.Repeat("/a", 128<<10)[:2], nil)
		return d
	}); kept > 32<<10 {
		t.Errorf("%d KB kept for one path", kept>>10)
	}
}
