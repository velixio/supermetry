package appattach

import (
	"bytes"
	"strings"
	"testing"

	"supermetry/internal/memtest"
)

// The name and type of a file must not hold the item header they came from.
func TestNamesDoNotKeepTheHeader(t *testing.T) {
	if memtest.Race {
		t.Skip("the race detector needs memory of its own")
	}
	parse := func(in Input) func() any {
		return func() any {
			in.Name, in.ContentType, in.AttachmentType = strings.Clone(in.Name), strings.Clone(in.ContentType), strings.Clone(in.AttachmentType)
			return Prepare([]Input{in}, func(s string) string { return s })
		}
	}
	for _, s := range memtest.Shapes {
		long := func(v string) string { return s.Make(v, 256<<10) }
		for field, in := range map[string]Input{
			"name":            {Name: long("a.txt"), ContentType: "text/plain", Payload: []byte("x")},
			"content type":    {Name: "a.txt", ContentType: long("text/plain"), Payload: []byte("x")},
			"attachment type": {Name: "a.txt", ContentType: "text/plain", AttachmentType: long("t"), Payload: bytes.Clone([]byte("x"))},
		} {
			if kept := memtest.Kept(parse(in)); kept > 32<<10 {
				t.Errorf("%s, %s: %d KB kept", field, s.Name, kept>>10)
			}
		}
	}
}
