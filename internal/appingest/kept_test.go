package appingest

import (
	"bytes"
	"testing"

	"supermetry/internal/memtest"
)

// A waiting event must not hold the request it was read from.
func TestAnEventDoesNotKeepTheRequest(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	doc := []byte(`{"id":"e1","kind":"crash","ts":1700000000000,"level":"fatal","release":"1.0","build":"1","environment":"prod","platform":"macos","os_version":"14","arch":"arm64",
	  "device_class":"desktop","runtime":"node","error_type":"TypeError","exit_reason":"crashed","signal":"SIGSEGV","install_id":"i","session_id":"s",
	  "frames":"main (app.js:1)\nrun (lib.js:2)","fingerprint":"abc","tags":{"plan":"pro"}}`)
	parse := func(raw []byte) func() any {
		return func() any {
			m, err := decodeObject(bytes.Clone(raw))
			if err != nil {
				return nil
			}
			ev, err := ParseEvent(m)
			if err != nil {
				return nil
			}
			return ev
		}
	}
	diagnostic := func(v string) func() any {
		return func() any {
			return diagnosticTags(map[string]string{"plan": string([]byte(v)), "message": string([]byte(v))})
		}
	}
	if parse(doc)() == nil {
		t.Fatal("the ordinary event is refused")
	}
	const long, margin = 256 << 10, 8 << 10
	// The measurement is not exact, and can be below zero.
	ordinary := max(0, memtest.Kept(parse(doc)))
	if err := memtest.JSON(doc, long, func(name string, variant []byte) {
		if kept := memtest.Kept(parse(variant)); kept > ordinary+margin {
			t.Errorf("%s: %d KB kept, an ordinary one keeps %d KB", name, kept>>10, ordinary>>10)
		}
	}); err != nil {
		t.Fatal(err)
	}
	for _, s := range memtest.Shapes {
		if kept := memtest.Kept(diagnostic(s.Make("pro", long))); kept > margin {
			t.Errorf("tag of a web report, %s: %d KB kept", s.Name, kept>>10)
		}
	}
}
