package otlpingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// A request is weighed before it is parsed: a scan of the body adds up what
// its parsed form will occupy, message by message, from the sizes of the Go
// types it is parsed into. An element of two bytes can become a struct of
// hundreds, so the size of the body says little. The scan itself needs no memory
// but for escaped or long keys in JSON, and stops at the limit. Texts count as
// they are: conversion works on their first 64 KiB, or part by part.

// maxNesting bounds messages inside messages. Values nested deeper than this
// are refused by other protobuf implementations too.
const maxNesting = 100

// maxSegments bounds the packed lists in one element of a list, its single
// messages included: the decoder merges those when they occur again. Encoders
// write one list for each field, which is four at most. The decoder copies the
// whole list for every further one.
const maxSegments = 16

var errTooHeavy = errors.New("request too large once parsed")

// Conversion costs that come on top of the parsed form.
const (
	// recordCost is for one span, log record or data point after conversion:
	// its struct, held twice while the slice grows, its attribute map and its
	// texts.
	recordCost = 1500
	// attributeCost is for one attribute of a log record or data point, which
	// keep a map of them. Spans keep few, which are part of recordCost. What
	// JSON is decoded into is larger, but gone before that map is made.
	attributeCost = 64
	// nestedCost is for one element of an array or map value, which is turned
	// into Go values, cleaned and encoded.
	nestedCost = 300
	// pointerCost is a pointer in a slice, which has room for up to twice the
	// number, or a quarter more than what is still in the old one.
	pointerCost = 20
)

// block returns an upper bound of the allocation that holds n bytes: the
// allocator rounds up by at most an eighth, and to multiples of 16 bytes.
func block(n int64) int64 {
	if n <= 128 {
		return max((n+15)&^15, 16)
	}
	return n + n/8 + 16
}

// exact returns the allocation that holds a type of n bytes. Types over 512
// bytes have a header of 8 bytes.
func exact(n uintptr) int64 {
	return int64(cap(append([]byte(nil), make([]byte, n+8*min(n/513, 1))...)))
}

func structSize(v any) int64 { return exact(reflect.TypeOf(v).Elem().Size()) }

// oneofSize is the wrapper of a field in a oneof, at most a slice header.
const oneofSize = 24

// scale counts down what a request may still weigh.
type scale struct{ left int64 }

func (s *scale) add(n int64) error {
	if s.left -= n; s.left < 0 {
		return errTooHeavy
	}
	return nil
}

// ---- protobuf ----

type protoKind uint8

const (
	protoUnknown protoKind = iota // kept as it is
	protoScalar
	protoText
	protoMessage
	protoList // of scalars
)

type protoField struct {
	kind  protoKind
	wire  protowire.Type // of the field, or of one element of a list
	cost  int64          // for one occurrence
	list  bool           // a message that repeats
	utf8  bool           // a text, not bytes
	key   bool           // the key of an attribute
	child *protoShape
}

// protoShape describes the fields of a message by number.
type protoShape struct {
	fields [32]protoField
	root   bool // unknown fields are not kept
}

func (s *protoShape) field(num protowire.Number) protoField {
	if int(num) < len(s.fields) {
		return s.fields[num]
	}
	return protoField{}
}

var (
	traceShape   = rootShape(&tracepb.ResourceSpans{})
	logShape     = rootShape(&logspb.ResourceLogs{})
	metricsShape = rootShape(&metricspb.ResourceMetrics{})
)

// rootShape is an export request: field 1 repeats the given message.
func rootShape(m proto.Message) *protoShape {
	s := &protoShape{root: true}
	desc := m.ProtoReflect().Type()
	s.fields[1] = protoField{kind: protoMessage, wire: protowire.BytesType, cost: messageSize(desc) + pointerCost, list: true, child: shapeOf(desc, map[protoreflect.FullName]*protoShape{})}
	return s
}

func messageSize(t protoreflect.MessageType) int64 { return structSize(t.Zero().Interface()) }

func shapeOf(t protoreflect.MessageType, seen map[protoreflect.FullName]*protoShape) *protoShape {
	desc := t.Descriptor()
	if s := seen[desc.FullName()]; s != nil {
		return s
	}
	s := &protoShape{}
	seen[desc.FullName()] = s
	for i := range desc.Fields().Len() {
		fd := desc.Fields().Get(i)
		f := protoField{kind: protoScalar, wire: wireType(fd.Kind())}
		inOneof := fd.ContainingOneof() != nil // needs a wrapper or a pointer
		switch {
		case fd.Kind() == protoreflect.MessageKind:
			f.kind = protoMessage
			var child protoreflect.MessageType
			if fd.IsList() {
				child = t.New().NewField(fd).List().NewElement().Message().Type()
				f.cost, f.list = pointerCost, true
			} else {
				child = t.New().NewField(fd).Message().Type()
			}
			f.cost += messageSize(child)
			switch child.New().Interface().(type) {
			case *tracepb.Span, *logspb.LogRecord, *metricspb.NumberDataPoint, *metricspb.HistogramDataPoint:
				f.cost += recordCost
			case *commonpb.KeyValue:
				switch t.New().Interface().(type) {
				case *logspb.LogRecord, *metricspb.NumberDataPoint, *metricspb.HistogramDataPoint:
					f.cost += attributeCost
				}
			}
			switch t.New().Interface().(type) {
			case *commonpb.ArrayValue, *commonpb.KeyValueList:
				f.cost += nestedCost
			}
			f.child = shapeOf(child, seen)
		case fd.Kind() == protoreflect.StringKind, fd.Kind() == protoreflect.BytesKind:
			f.kind, f.utf8 = protoText, fd.Kind() == protoreflect.StringKind
			f.key = desc.FullName() == keyValueName && fd.Name() == "key"
			if fd.IsList() {
				f.cost = 3 * 24
			}
		case fd.IsList():
			f.kind = protoList
		}
		if inOneof {
			f.cost += oneofSize
		}
		s.fields[fd.Number()] = f
	}
	return s
}

func wireType(k protoreflect.Kind) protowire.Type {
	switch k {
	case protoreflect.MessageKind, protoreflect.StringKind, protoreflect.BytesKind:
		return protowire.BytesType
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		return protowire.Fixed64Type
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		return protowire.Fixed32Type
	}
	return protowire.VarintType
}

func (s *protoShape) weigh(b []byte, depth int, segments *int, w *scale) error {
	if depth > maxNesting {
		return ErrMalformed
	}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return ErrMalformed
		}
		f := s.field(num)
		size := protowire.ConsumeFieldValue(num, typ, b[n:])
		if size < 0 {
			return ErrMalformed
		}
		value := b[n : n+size]
		b = b[n+size:]
		if typ == protowire.BytesType {
			value, _ = protowire.ConsumeBytes(value)
		}
		cost := f.cost
		switch {
		case f.kind == protoList && typ == protowire.BytesType:
			if *segments++; *segments > maxSegments {
				return ErrMalformed
			}
			// Numbers of 8 bytes, held three times while the slice grows.
			count := len(value) / 4
			if f.wire == protowire.VarintType {
				count = 0
				for _, c := range value {
					if c < 0x80 {
						count++
					}
				}
			} else if f.wire == protowire.Fixed64Type {
				count = len(value) / 8
			}
			cost = 24*int64(count) + 16
		case f.kind == protoUnknown || typ != f.wire:
			if cost = 3 * int64(n+size); s.root {
				cost = 0
			}
		case f.kind == protoList:
			cost = 24
		case f.kind == protoText:
			cost += block(int64(len(value)))
			if f.utf8 && bytes.IndexByte(value, 0) >= 0 { // copied when it is cleaned
				cost += block(int64(len(value)))
			}
		}
		if err := w.add(cost); err != nil {
			return err
		}
		if f.kind == protoMessage && typ == protowire.BytesType {
			seen := segments
			if f.list {
				seen = new(int)
			}
			if err := f.child.weigh(value, depth+1, seen, w); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- JSON ----

type jsonKind uint8

const (
	jsonSkip   jsonKind = iota // read into nothing, or into the struct itself
	jsonText                   // string
	jsonNumber                 // a type with its own UnmarshalJSON, which copies the text
	jsonRaw                    // json.RawMessage
	jsonObject
	jsonArray
	jsonPointer
)

type jsonShape struct {
	kind   jsonKind
	cost   int64      // of an array element, or of what a pointer points at
	extra  int64      // of an array element after conversion to protobuf
	elem   *jsonShape // of an array or a pointer
	names  []string
	fields map[string]*jsonShape
}

var (
	traceJSON   = jsonShapeOf(reflect.TypeFor[jsonRequest](), false, map[reflect.Type]*jsonShape{})
	logJSON     = jsonShapeOf(reflect.TypeFor[jsonLogsRequest](), false, map[reflect.Type]*jsonShape{})
	metricsJSON = jsonShapeOf(reflect.TypeFor[jsonMetricsRequest](), false, map[reflect.Type]*jsonShape{})
)

// jsonExtra is what becomes of one array element: the protobuf messages made
// from it, and their converted form.
func jsonExtra(t reflect.Type, nested bool) int64 {
	value := structSize(&commonpb.AnyValue{}) + oneofSize
	n := int64(0)
	switch t {
	case reflect.TypeFor[jsonSpan]():
		n = structSize(&tracepb.Span{}) + structSize(&tracepb.Status{}) + 3*block(32) + recordCost
	case reflect.TypeFor[jsonEvent]():
		n = structSize(&tracepb.Span_Event{})
	case reflect.TypeFor[jsonLogRecord]():
		n = structSize(&logspb.LogRecord{}) + value + 2*block(32) + recordCost
	case reflect.TypeFor[jsonNumberPoint]():
		n = structSize(&metricspb.NumberDataPoint{}) + oneofSize + recordCost
	case reflect.TypeFor[jsonHistogramPoint]():
		n = structSize(&metricspb.HistogramDataPoint{}) + 3*block(8) + recordCost
	case reflect.TypeFor[jsonMetric]():
		n = structSize(&metricspb.Metric{}) + structSize(&metricspb.Histogram{}) + oneofSize
	case reflect.TypeFor[jsonKV]():
		return structSize(&commonpb.KeyValue{}) + value + 8 // the slice is made at its final size
	case reflect.TypeFor[jsonLogKV]():
		n = structSize(&commonpb.KeyValue{}) + value
	case reflect.TypeFor[jsonLogAny]():
		n = value
	case reflect.TypeFor[flexUint](), reflect.TypeFor[flexFloat](), reflect.TypeFor[struct{}]():
	default: // a resource or a scope
		n = structSize(&tracepb.ResourceSpans{}) + structSize(&resourcepb.Resource{})
	}
	if nested {
		n += nestedCost
	}
	return n + pointerCost
}

func jsonShapeOf(t reflect.Type, nested bool, seen map[reflect.Type]*jsonShape) *jsonShape {
	if s := seen[t]; s != nil {
		return s
	}
	s := &jsonShape{}
	seen[t] = s
	switch {
	case t == reflect.TypeFor[json.RawMessage]():
		s.kind = jsonRaw
	case reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()):
		s.kind = jsonNumber
	case t.Kind() == reflect.String:
		s.kind = jsonText
	case t.Kind() == reflect.Pointer:
		s.kind, s.cost, s.elem = jsonPointer, exact(t.Elem().Size()), jsonShapeOf(t.Elem(), false, seen)
	case t.Kind() == reflect.Slice:
		s.kind, s.cost, s.extra = jsonArray, int64(t.Elem().Size()), jsonExtra(t.Elem(), nested)
		s.elem = jsonShapeOf(t.Elem(), false, seen)
	case t.Kind() == reflect.Struct:
		s.kind, s.fields = jsonObject, map[string]*jsonShape{}
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "values" { // elements of an array or map value
				s.fields[name] = jsonShapeOf(f.Type, true, map[reflect.Type]*jsonShape{t: s, f.Type.Elem(): seen[f.Type.Elem()], reflect.TypeFor[jsonLogAny](): seen[reflect.TypeFor[jsonLogAny]()]})
			} else {
				s.fields[name] = jsonShapeOf(f.Type, false, seen)
			}
			s.names = append(s.names, name)
		}
	}
	return s
}

// field finds the field for a key the way encoding/json does: the exact name,
// or one that differs in case.
func (s *jsonShape) field(key []byte) *jsonShape {
	if bytes.IndexByte(key, '\\') >= 0 {
		var plain string
		if json.Unmarshal(append(append([]byte{'"'}, key...), '"'), &plain) != nil {
			return nil
		}
		key = []byte(plain)
	}
	if f := s.fields[string(key)]; f != nil {
		return f
	}
	for _, name := range s.names {
		// Folding maps some two- and three-byte runes to one-byte letters.
		if len(key) >= len(name) && (len(key) == len(name) || !ascii(key)) && strings.EqualFold(string(key), name) {
			return s.fields[name]
		}
	}
	return nil
}

func ascii(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

type jsonScan struct {
	b []byte
	i int
	w scale
}

func (p *jsonScan) space() {
	for p.i < len(p.b) && (p.b[p.i] == ' ' || p.b[p.i] == '\n' || p.b[p.i] == '\t' || p.b[p.i] == '\r') {
		p.i++
	}
}

// next skips white space and returns the byte that follows, 0 at the end.
func (p *jsonScan) next() byte {
	p.space()
	if p.i < len(p.b) {
		return p.b[p.i]
	}
	return 0
}

// str returns the text between the quotes that start here.
func (p *jsonScan) str() (text []byte, escaped, ok bool) {
	start := p.i + 1
	for i := start; ; i++ {
		n := bytes.IndexByte(p.b[min(i, len(p.b)):], '"')
		if n < 0 {
			return nil, false, false
		}
		end := i + n
		i = end
		slashes := 0
		for end-slashes > start && p.b[end-slashes-1] == '\\' {
			slashes++
		}
		if slashes%2 == 0 {
			p.i = end + 1
			text = p.b[start:end]
			return text, bytes.IndexByte(text, '\\') >= 0, true
		}
	}
}

// shortText is what needs no weight when it is gone at once.
const shortText = 64

// decodedText returns what decoding a string takes.
func decodedText(text []byte, escaped bool) int64 {
	size := int64(len(text))
	if escaped {
		size *= 3 // decoded into a buffer, then copied
	}
	if !utf8.Valid(text) {
		size *= 9 // one byte can become a replacement character of three
	}
	return block(size)
}

// value weighs the value that starts here. A value of another type than the
// field has is skipped, like the decoder does before it reports the error.
func (p *jsonScan) value(s *jsonShape, depth int) error {
	if depth > maxNesting*2 { // an array or map value takes several levels
		return ErrMalformed
	}
	c := p.next()
	if s != nil && s.kind == jsonPointer {
		if c != 'n' { // null leaves the pointer empty
			if err := p.w.add(s.cost); err != nil {
				return err
			}
		}
		s = s.elem
	}
	start := p.i
	switch c {
	case 0:
		return ErrMalformed
	case '"':
		text, escaped, ok := p.str()
		if !ok {
			return ErrMalformed
		}
		if s == nil {
			return nil
		}
		size := int64(len(text))
		switch s.kind {
		case jsonText:
			return p.w.add(decodedText(text, escaped))
		case jsonNumber:
			if size > shortText {
				return p.w.add(block(8 * size)) // the error quotes it
			}
			return nil
		}
	case '{':
		fields := s != nil && s.kind == jsonObject
		p.i++
		if p.next() == '}' {
			p.i++
			break
		}
		for {
			if p.next() != '"' {
				return ErrMalformed
			}
			key, escaped, ok := p.str()
			if !ok || p.next() != ':' {
				return ErrMalformed
			}
			p.i++
			var f *jsonShape
			if fields {
				if f = s.fields[string(key)]; f == nil && len(key) > shortText { // decoded, and folded to look for it
					if err := p.w.add(3 * decodedText(key, escaped)); err != nil {
						return err
					}
				}
				if f == nil {
					f = s.field(key)
				}
			}
			if err := p.value(f, depth+1); err != nil {
				return err
			}
			c := p.next()
			p.i++
			if c == '}' {
				break
			}
			if c != ',' {
				return ErrMalformed
			}
		}
	case '[':
		var elem *jsonShape
		array := s != nil && s.kind == jsonArray
		if array {
			elem = s.elem
		}
		p.i++
		if p.next() == ']' {
			p.i++
			break
		}
		for n := 0; ; n++ {
			if array {
				// A slice doubles its room when it is full, later it grows by a
				// quarter. While a long one grows, the old one is still there; a
				// short one is not worth counting.
				cost := s.extra
				switch {
				case n >= 1024:
					cost += 3 * s.cost
				case n&(n-1) == 0:
					cost += block(int64(max(n, 1)) * s.cost)
				}
				if err := p.w.add(cost); err != nil {
					return err
				}
			}
			if err := p.value(elem, depth+1); err != nil {
				return err
			}
			c := p.next()
			p.i++
			if c == ']' {
				break
			}
			if c != ',' {
				return ErrMalformed
			}
		}
	default: // a number, true, false or null
		for p.i < len(p.b) && strings.IndexByte(" \t\r\n,:]}[{\"", p.b[p.i]) < 0 {
			p.i++
		}
		if p.i == start {
			return ErrMalformed
		}
		if s != nil && s.kind == jsonNumber {
			if size := int64(p.i - start); size > shortText {
				return p.w.add(block(8 * size))
			}
			return nil
		}
	}
	if s != nil && (s.kind == jsonRaw || s.kind == jsonNumber) {
		return p.w.add(block(8 * int64(p.i-start)))
	}
	return nil
}

// weigh returns what a body will occupy once it is parsed and converted, or
// errTooHeavy when that is over limit. ErrMalformed is for a body that cannot
// be parsed; a body that passes may still fail to parse.
func weigh(kind routeKind, contentType string, body []byte, limit int64) (int64, error) {
	if contentType == ctJSON {
		p := jsonScan{b: body, w: scale{limit}}
		err := p.value([]*jsonShape{routeTraces: traceJSON, routeMetrics: metricsJSON, routeLogs: logJSON}[kind], 0)
		if err == nil && p.next() != 0 {
			err = ErrMalformed
		}
		return limit - p.w.left, err
	}
	w := scale{limit}
	err := []*protoShape{routeTraces: traceShape, routeMetrics: metricsShape, routeLogs: logShape}[kind].weigh(body, 0, new(int), &w)
	return limit - w.left, err
}
