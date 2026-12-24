package sentryingest

import (
	"reflect"
	"testing"

	"supermetry/internal/spans"
)

// checkCut fails unless b holds the wanted spans and nothing behind its end,
// where the queue would keep it in memory.
func checkCut(t *testing.T, b []spans.Span, want ...string) {
	t.Helper()
	var names []string
	for _, s := range b {
		names = append(names, s.Name)
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("spans %q, want %q", names, want)
	}
	for i, s := range b[len(b):cap(b)] {
		if !reflect.DeepEqual(s, spans.Span{}) {
			t.Errorf("span %q is left %d behind the end", s.Name, i+1)
		}
	}
}

func TestDroppedSpansAreNotKept(t *testing.T) {
	item := func(id, name string) string { return v2Item(id, txRoot, false, name, 0, 0.01, "{}") }
	a, b := item("1111111111111111", "a"), item("2222222222222222", "b")
	c, d := item("3333333333333333", "c"), item("4444444444444444", "d")
	send := func(t *testing.T, e *env, items ...string) {
		t.Helper()
		if w := e.do(post(fdPath, fdQuery, itemEnv("", v2ItemEnv(v2Container(items...))), nil)); w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	}
	t.Run("budget", func(t *testing.T) {
		e, sink := newSpanEnv(t, 2)
		send(t, e, a, b, c, d)
		if len(sink.batches) != 1 {
			t.Fatalf("%d batches, want 1", len(sink.batches))
		}
		checkCut(t, sink.batches[0], "a", "b")
	})
	t.Run("duplicates", func(t *testing.T) {
		e, sink := newSpanEnv(t, 1000)
		send(t, e, a, c)
		send(t, e, a, b, c, d)
		if len(sink.batches) != 2 {
			t.Fatalf("%d batches, want 2", len(sink.batches))
		}
		checkCut(t, sink.batches[1], "b", "d")
	})
}
