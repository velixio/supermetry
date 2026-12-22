package appproduct

import (
	"strings"
	"unicode/utf8"
)

// maxUserIDBytes bounds the user id that is hashed.
const maxUserIDBytes = 128

// UserID is the form of an end user's id that is hashed: without NUL and
// invalid UTF-8, and cut to 128 bytes at a character. Everything that stores,
// looks up or erases by a user's hash must use it, or the hashes differ.
func UserID(id string) string {
	id = WholeUserID(id)
	if len(id) <= maxUserIDBytes {
		return id
	}
	n := maxUserIDBytes
	for n > 0 && !utf8.RuneStart(id[n]) {
		n--
	}
	return id[:n]
}

// WholeUserID is UserID without the cut: the form logs were once hashed in.
func WholeUserID(id string) string {
	return strings.ToValidUTF8(strings.ReplaceAll(id, "\x00", ""), "")
}
