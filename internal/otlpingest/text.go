package otlpingest

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	textattrs "supermetry/internal/otlpingest/attrs"
)

// The texts of a request become valid UTF-8 without NULs here, as PostgreSQL stores them,
// before anything looks at them. A decoder for protobuf calls repair on the body and
// cleanTexts on the result, and one for JSON only cleanTexts, because encoding/json puts
// U+FFFD in the place of invalid UTF-8 itself.

const (
	// replacement stands for a byte that is not UTF-8. It must not end a part of a URL, like
	// "?", or belong to a word, like "_": the rules that remove personal data would not
	// recognise the text around it. Two "-" begin a comment in SQL.
	replacement = '~'

	keyValueName = "opentelemetry.proto.common.v1.KeyValue"
)

// repair puts the replacement in the place of every byte that is not UTF-8 in the text
// fields of a message, in b itself: it keeps the length, so the lengths of the messages
// around it stay right. The key of an attribute with such a byte becomes all NUL instead, so
// that cleanTexts drops the attribute: nobody knows what it was. It reports whether a text
// has a NUL.
func (s *protoShape) repair(b []byte, depth int) (nul bool, err error) {
	if depth > maxNesting {
		return false, fmt.Errorf("%w: protobuf", ErrMalformed)
	}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return false, fmt.Errorf("%w: protobuf", ErrMalformed)
		}
		size := protowire.ConsumeFieldValue(num, typ, b[n:])
		if size < 0 {
			return false, fmt.Errorf("%w: protobuf", ErrMalformed)
		}
		value := b[n : n+size]
		b = b[n+size:]
		f := s.field(num)
		if typ != protowire.BytesType || !f.utf8 && f.child == nil {
			continue
		}
		value, _ = protowire.ConsumeBytes(value)
		if f.child != nil {
			has, err := f.child.repair(value, depth+1)
			if err != nil {
				return false, err
			}
			nul = nul || has
			continue
		}
		nul = nul || bytes.IndexByte(value, 0) >= 0
		if utf8.Valid(value) {
			continue
		}
		if f.key {
			clear(value)
			nul = true
			continue
		}
		for i := 0; i < len(value); {
			r, n := utf8.DecodeRune(value[i:])
			if r == utf8.RuneError && n == 1 {
				value[i] = replacement
			}
			i += n
		}
	}
	return nul, nil
}

// cleanJSONTexts is cleanTexts for the messages of a JSON body. There a key with U+FFFD can
// have had a byte that is not UTF-8, or half of a surrogate pair, so its attribute is dropped.
func cleanJSONTexts[M proto.Message](messages []M, body []byte) {
	if needsCleaning(body) {
		for _, m := range messages {
			cleanMessage(m.ProtoReflect(), true)
		}
	}
}

// needsCleaning reports whether a text of a JSON body can have a NUL or U+FFFD. It is also
// true for whole surrogate pairs and a few other escapes, which only costs time.
func needsCleaning(body []byte) bool {
	if !utf8.Valid(body) || bytes.Contains(body, []byte("\ufffd")) {
		return true
	}
	for {
		_, rest, found := bytes.Cut(body, []byte(`\u`))
		if !found {
			return false
		}
		if len(rest) > 0 && strings.IndexByte("dDfF", rest[0]) >= 0 || bytes.HasPrefix(rest, []byte("0000")) {
			return true
		}
		body = rest
	}
}

// cleanTexts removes the NULs from all texts of decoded messages if one of them has any.
// That is rare, so it may use reflection, which misses no field.
func cleanTexts[M proto.Message](messages []M, nul bool) {
	if nul {
		for _, m := range messages {
			cleanMessage(m.ProtoReflect(), false)
		}
	}
}

// dropsKey reports whether the attribute with a key is dropped. In protobuf, U+FFFD is what
// the sender wrote.
func dropsKey(key string, json bool) bool {
	return key != "" && strings.Trim(key, "\x00") == "" || json && strings.ContainsRune(key, utf8.RuneError)
}

func cleanMessage(m protoreflect.Message, json bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch text := fd.Kind() == protoreflect.StringKind; {
		case !text && fd.Kind() != protoreflect.MessageKind:
		case fd.IsList():
			list := m.Mutable(fd).List()
			if !text && fd.Message().FullName() == keyValueName {
				key, kept := fd.Message().Fields().ByName("key"), 0
				for i := range list.Len() {
					if v := list.Get(i); !dropsKey(v.Message().Get(key).String(), json) {
						list.Set(kept, v)
						kept++
					}
				}
				list.Truncate(kept)
			}
			for i := range list.Len() {
				if !text {
					cleanMessage(list.Get(i).Message(), json)
				} else if s := list.Get(i).String(); hasNUL(s) {
					list.Set(i, protoreflect.ValueOfString(textattrs.CleanText(s)))
				}
			}
		case !text:
			cleanMessage(m.Mutable(fd).Message(), json)
		case hasNUL(v.String()):
			m.Set(fd, protoreflect.ValueOfString(textattrs.CleanText(v.String())))
		}
		return true
	})
}

func hasNUL(s string) bool { return strings.IndexByte(s, 0) >= 0 }
