// Package memtest measures in tests how much memory a value keeps once the
// request it was read from is gone.
package memtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
)

const items = 2

// Kept returns the bytes that one result of parse keeps in memory: what is freed
// once the results are dropped. Each call must read its own copy of the input.
// Not for parallel tests, and not with the race detector, which needs memory of
// its own.
//
// The runtime and other goroutines also take and free memory now and then, for
// example for a new thread, and one measurement can contain that. What a result
// keeps is there each time, so Kept measures until two results in a row agree.
// Noise is far below 64 KB for each result, so one measurement of that size counts
// at once: a reader may keep its input only now and then.
func Kept(parse func() any) int {
	return agreed(func() int { return keptOnce(parse) })
}

const (
	tolerance = 1 << 10
	attempts  = 10
	large     = 64 << 10 // far above the noise
)

// agreed returns the first large value, or the smaller of the first two values in a
// row that differ by no more than the tolerance, or the median of all attempts.
func agreed(measure func() int) int {
	var values []int
	for len(values) < attempts {
		next := measure()
		if next >= large {
			return next
		}
		if len(values) == 0 {
			values = append(values, next)
			continue
		}
		last := values[len(values)-1]
		if max(last, next)-min(last, next) <= tolerance {
			return min(last, next)
		}
		values = append(values, next)
	}
	slices.Sort(values)
	return values[len(values)/2]
}

func keptOnce(parse func() any) int {
	kept := make([]any, items)
	for i := range kept {
		kept[i] = parse()
	}
	with := heap()
	clear(kept)
	without := heap()
	runtime.KeepAlive(kept)
	return int(int64(with)-int64(without)) / items
}

func heap() uint64 {
	runtime.GC()
	runtime.GC() // the second empties what sync.Pool had left
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// Shape makes a text of about n bytes around an ordinary value.
type Shape struct {
	Name string
	Make func(v string, n int) string
}

// Shapes are long texts of which a reader keeps a short part in different ways.
var Shapes = []Shape{
	{"long tail", func(v string, n int) string { return v + strings.Repeat("a", n) }},
	{"many words", func(v string, n int) string { return v + strings.Repeat(" ab", n/3) }},
	{"padded", func(v string, n int) string { return strings.Repeat(" ", n) + v + " " }},
	{"second line", func(v string, n int) string { return v + "\n" + strings.Repeat("a", n) }},
	{"blank lines", func(v string, n int) string { return v + strings.Repeat("\n", n) }},
	{"query", func(v string, n int) string { return "https://example.com/" + v + "?" + strings.Repeat("a", n) }},
	{"host only", func(v string, n int) string { return "https://example.com/" + strings.Repeat("a", n) }},
	{"path without scheme", func(v string, n int) string { return "/" + v + "?" + strings.Repeat("a", n) }},
	{"last segment", func(v string, n int) string { return strings.Repeat("dir/", n/4) + v }},
	{"credentials", func(v string, n int) string { return "https://" + strings.Repeat("a", n) + "@example.com/" + v }},
	{"zero bytes", func(v string, n int) string { return v + strings.Repeat("\x00", n) }},
	{"control characters", func(v string, n int) string { return v + strings.Repeat("\x01", n) }},
}

// JSON calls check with variants of a JSON document. In each, one string (in all
// Shapes), number or key (in the first Shapes) is a text of about n bytes.
func JSON(doc []byte, n int, check func(name string, variant []byte)) error {
	var root any
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return err
	}
	var failed error
	emit := func(name string) {
		out, err := json.Marshal(root)
		if err != nil {
			failed = err
			return
		}
		check(name, out)
	}
	var walk func(at string, v any, set func(any))
	walk = func(at string, v any, set func(any)) {
		switch x := v.(type) {
		case string:
			for _, s := range Shapes {
				set(s.Make(x, n))
				emit(at + ", " + s.Name)
			}
			set(x)
		case json.Number:
			zeros := "0"
			if !strings.ContainsAny(x.String(), ".eE") {
				zeros = ".0"
			}
			set(json.Number(x.String() + zeros + strings.Repeat("0", n)))
			emit(at + ", number")
			set(x)
		case []any:
			for i := range x {
				walk(fmt.Sprintf("%s[%d]", at, i), x[i], func(v any) { x[i] = v })
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				v := x[k]
				walk(at+"."+k, v, func(v any) { x[k] = v })
				delete(x, k)
				for _, s := range Shapes[:3] {
					long := s.Make(k, n)
					x[long] = v
					emit(at + "." + k + " (key), " + s.Name)
					delete(x, long)
				}
				x[k] = v
			}
		}
	}
	walk("", root, func(v any) { root = v })
	return failed
}
