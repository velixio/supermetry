package appproduct

import (
	"strings"
	"testing"
)

func TestUserID(t *testing.T) {
	long := strings.Repeat("a", 127)
	for name, c := range map[string][2]string{
		"short":              {"user-1", "user-1"},
		"exactly the limit":  {long + "b", long + "b"},
		"one over":           {long + "bc", long + "b"},
		"character at limit": {long + "é", long},
		"NUL and bad UTF-8":  {"a\x00b\xffc", "abc"},
		"NUL before the cut": {"\x00" + long + "bc", long + "b"},
		"empty":              {"", ""},
	} {
		if got := UserID(c[0]); got != c[1] {
			t.Errorf("%s: got %q, want %q", name, got, c[1])
		}
		if got := UserID(UserID(c[0])); got != c[1] {
			t.Errorf("%s: not stable: %q", name, got)
		}
	}
}
