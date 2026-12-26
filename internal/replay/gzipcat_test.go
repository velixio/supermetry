package replay

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadConcatenatedToleratesTruncatedTail(t *testing.T) {
	first := gzipMember(t, "a")
	second := gzipMember(t, "b")
	last := gzipMember(t, "c")
	input := append(append(append([]byte{}, first...), second...), last[:len(last)/2]...)

	got, err := io.ReadAll(NewConcatReader(bytes.NewReader(input)))
	if err != nil {
		t.Fatalf("ReadAll() error = %v, want nil", err)
	}
	if string(got) != "ab" {
		t.Fatalf("ReadAll() = %q, want ab", got)
	}
}

// readable returns the lines that are whole at the beginning of a part that was cut off.
func readable(t *testing.T, cut []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(cut))
	if err != nil {
		return ""
	}
	text, _ := io.ReadAll(zr)
	return string(text[:bytes.LastIndexByte(text, '\n')+1])
}

func TestTheRecordingGoesOnAfterAPartThatIsNotComplete(t *testing.T) {
	line := func(n string) string { return `{"n":"` + n + `"}` + "\n" }
	one, two, three := gzipBody(t, []byte(line("one"))), gzipBody(t, []byte(strings.Repeat(line("two"), 50))), gzipBody(t, []byte(line("three")))
	begins := gzipBody(t, []byte(line("x")))[:3]
	for name, test := range map[string]struct {
		parts [][]byte
		want  string
	}{
		"nothing":                        {nil, ""},
		"all complete":                   {[][]byte{one, three}, "one three"},
		"cut off in the middle":          {[][]byte{one, two[:len(two)/2], three}, "one three"},
		"cut off after one byte":         {[][]byte{one, two[:1], three}, "one three"},
		"cut off after three bytes":      {[][]byte{one, two[:3], three}, "one three"},
		"cut off before the last byte":   {[][]byte{one, two[:len(two)-1], three}, "one three"},
		"the first part cut off":         {[][]byte{two[:len(two)/2], one, three}, "one three"},
		"zeros after a part cut off":     {[][]byte{two[:len(two)/2], make([]byte, 100_000), three}, "three"},
		"two parts cut off":              {[][]byte{one, two[:20], two[:30], three}, "one three"},
		"the last part cut off":          {[][]byte{one, three, two[:len(two)/2]}, "one three"},
		"zeros":                          {[][]byte{one, make([]byte, 100_000), three}, "one three"},
		"zeros at the end":               {[][]byte{one, three, make([]byte, 100_000)}, "one three"},
		"too many beginnings of a part":  {[][]byte{one, bytes.Repeat(begins, 1000), three}, "one"},
		"the beginning of a part inside": {[][]byte{one, bytes.Repeat(begins, 10), three}, "one three"},
	} {
		t.Run(name, func(t *testing.T) {
			want := ""
			for _, n := range strings.Fields(test.want) {
				want += line(n)
			}
			whole := bytes.Join(test.parts, nil)
			switch name {
			case "cut off before the last byte": // all its events are there
				want = line("one") + strings.Repeat(line("two"), 50) + line("three")
			case "two parts cut off":
				want = line("one") + readable(t, two[:20]) + readable(t, two[:30]) + line("three")
			}
			for reader, r := range map[string]io.Reader{"at once": bytes.NewReader(whole), "byte by byte": iotest.OneByteReader(bytes.NewReader(whole))} {
				if got, err := io.ReadAll(NewConcatReader(r)); err != nil || string(got) != want {
					t.Errorf("%s: read %q, %v; want %q", reader, got, err, want)
				}
			}
		})
	}
}

// A server that is killed leaves a part that is not complete. What a new one adds can be read.
func TestPartsAfterAKilledServerCanBeRead(t *testing.T) {
	ctx := context.Background()
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const key = "replay/1/2026-10-08/5.gz"
	torn := gzipBody(t, bytes.Repeat([]byte("{\"n\":2}\n"), 50))
	for _, part := range [][]byte{gzipBody(t, []byte("{\"n\":1}\n")), torn[:len(torn)/2], gzipBody(t, []byte("{\"_cssRef\":\""+strings.Repeat("ab", 32)+"\"}\n"))} {
		if _, err := store.Append(ctx, key, bytes.NewReader(part)); err != nil {
			t.Fatal(err)
		}
	}
	file, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	got, err := io.ReadAll(NewConcatReader(file))
	if err != nil || strings.Count(string(got), "\n") != 2 {
		t.Fatalf("read %q, %v", got, err)
	}
	// The style sheets of the later parts stay too.
	used := map[string]struct{}{}
	skipped, err := collectReplayCSSReferences(ctx, store, key, used)
	if err != nil || len(used) != 1 {
		t.Fatalf("style sheets in use = %v, %v", used, err)
	}
	if skipped != (Skipped{Places: 1, Bytes: int64(len(torn) / 2)}) {
		t.Fatalf("skipped = %+v", skipped)
	}
}

// Wherever the server was when it was killed: the whole events before that are shown, in the
// playback and in the search for style sheets, and so is everything that came later.
func TestAPartCutOffAnywhere(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	sheet := func(n int) string { return fmt.Sprintf("%064x", n) }
	events := func(from, to int) string {
		var text strings.Builder
		for i := from; i < to; i++ {
			fmt.Fprintf(&text, "{\"n\":%d,\"r\":%d,\"_cssRef\":%q}\n", i, r.Uint64(), sheet(i))
		}
		return text.String()
	}
	first, later := events(0, 200), events(200, 210)
	torn, next := gzipBody(t, []byte(first)), gzipBody(t, []byte(later))
	some := false
	for size := 1; size < len(torn); size++ {
		if size > 40 && size < len(torn)-40 && size%37 != 0 {
			continue
		}
		want := readable(t, torn[:size])
		if !strings.HasPrefix(first, want) {
			t.Fatal("the test is wrong")
		}
		shown := strings.Count(want, "\n")
		some = some || shown > 0 && shown < 200
		for name, parts := range map[string][][]byte{
			"at the beginning": {torn[:size], next}, "in the middle": {next, torn[:size], next}, "at the end": {next, torn[:size]},
		} {
			text := map[string]string{"at the beginning": want + later, "in the middle": later + want + later, "at the end": later + want}[name]
			reader := NewConcatReader(bytes.NewReader(bytes.Join(parts, nil)))
			got, err := io.ReadAll(reader)
			if err != nil || string(got) != text {
				t.Fatalf("cut after %d of %d bytes, %s: read %d events, %v; want %d", size, len(torn), name, bytes.Count(got, []byte("\n")), err, strings.Count(text, "\n"))
			}
			if skipped := reader.Skipped(); skipped != (Skipped{Places: 1, Bytes: int64(size), Events: shown}) {
				t.Fatalf("cut after %d bytes, %s: skipped = %+v, want %d events", size, name, skipped, shown)
			}
			used := map[string]struct{}{}
			if err := collectCSSReferences(NewConcatReader(bytes.NewReader(bytes.Join(parts, nil))), used); err != nil || len(used) != shown+10 {
				t.Fatalf("cut after %d bytes, %s: %d style sheets in use, %v; want %d", size, name, len(used), err, shown+10)
			}
		}
	}
	if !some {
		t.Error("no cut left some of the events")
	}
	complete := NewConcatReader(bytes.NewReader(append(next, torn...)))
	if _, err := io.Copy(io.Discard, complete); err != nil || complete.Skipped().Any() {
		t.Errorf("a complete recording: %+v, %v", complete.Skipped(), err)
	}
}

// What follows the last whole event is not shown, because the player refuses the recording.
func TestOnlyWholeEventsOfACutPart(t *testing.T) {
	for text, want := range map[string]int{
		"":                                     0,
		"{\"n\":1}":                            0,
		"{\"n\":1}\n":                          1,
		"{\"n\":1}\n{\"n\":2":                  1,
		"{\"n\":1}\n{\"n\":\x00}\n{\"n\":3}\n": 1,
		"{\"n\":1}\n\n{\"n\":3}\n":             1,
		"17\n":                                 0,
		"garbage\n{\"n\":1}\n":                 0,
	} {
		if events, size := wholeEvents([]byte(text)); events != want || size != want*len("{\"n\":1}\n") {
			t.Errorf("%q: %d events in %d bytes, want %d", text, events, size, want)
		}
	}
}

// crafted returns bytes with n places that look like the beginning of a part. Each of them
// leads to the same data, which unpacks to size bytes and has a wrong checksum.
func crafted(t *testing.T, n int, size int64) []byte {
	t.Helper()
	const step = 15
	var data bytes.Buffer
	fw, err := flate.NewWriter(&data, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(fw, zeros{}, size); err != nil {
		t.Fatal(err)
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	var out []byte
	for i := range n {
		out = append(out, 0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff, 0) // 0 begins a block that is stored as it is
		skip := uint16((n - 1 - i) * step)
		out = binary.LittleEndian.AppendUint16(out, skip)
		out = binary.LittleEndian.AppendUint16(out, ^skip)
	}
	return append(append(out, data.Bytes()...), 1, 2, 3, 4, 5, 6, 7, 8)
}

func TestTheWorkForARecordingIsLimited(t *testing.T) {
	first := gzipBody(t, []byte("{\"n\":1}\n"))
	many := bytes.Repeat(packedZeros(t, maxPartBytes), 40)
	for name, test := range map[string]struct {
		body []byte
		most int64 // that is read from the recording
	}{
		"many beginnings":                       {crafted(t, 4000, 1<<10), 0},
		"one that unpacks to much":              {crafted(t, 1, 10*maxPartBytes), 0},
		"many that unpack to much":              {crafted(t, 4000, 10*maxPartBytes), 0},
		"many that unpack to a little less":     {crafted(t, 4000, maxPartBytes-1), 0},
		"a complete part that unpacks to much":  {packedZeros(t, 10*maxPartBytes), 0},
		"many complete parts that shrink a lot": {many, freeBytes + maxRatio*int64(len(many))},
	} {
		t.Run(name, func(t *testing.T) {
			reader := NewConcatReader(io.MultiReader(bytes.NewReader(first), bytes.NewReader(test.body)))
			got, err := io.Copy(io.Discard, reader)
			if err != nil || got < int64(len("{\"n\":1}\n")) || got > test.most+int64(len(first)) {
				t.Errorf("read %d bytes, %v; want the first part and at most %d", got, err, test.most)
			}
			if !reader.Skipped().Limit && name != "many beginnings" && name != "one that unpacks to much" {
				t.Errorf("skipped = %+v, want the limit", reader.Skipped())
			}
			if reader.tries > maxBrokenParts+1 || reader.wasted > maxBrokenBytes+maxPartBytes+1 {
				t.Errorf("%d tries unpacked %d bytes", reader.tries, reader.wasted)
			}
			// The search for style sheets reads it the same way.
			if err := collectCSSReferences(NewConcatReader(bytes.NewReader(test.body)), map[string]struct{}{}); err != nil {
				t.Error(err)
			}
		})
	}
}

// Input without output: nothing is unpacked, but a part cannot be longer than an upload.
func TestAPartEndsWhereNoUploadIsLonger(t *testing.T) {
	endless := append([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff}, bytes.Repeat([]byte{0, 0, 0, 0xff, 0xff}, 1<<20)...)
	reader := NewConcatReader(bytes.NewReader(endless))
	reader.source.begin()
	if _, err := reader.unpack(&reader.source); !errors.Is(err, errPartTooLong) || reader.source.at > maxChunkBytes || len(reader.source.kept) > 2*maxChunkBytes {
		t.Fatalf("read %d bytes, kept %d, %v", reader.source.at, len(reader.source.kept), err)
	}
	// The longest upload is read.
	noise := make([]byte, maxChunkBytes)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range noise {
		noise[i] = byte(r.IntN(256))
	}
	size := maxChunkBytes - 100
	for size < maxChunkBytes && len(gzipBody(t, noise[:size])) < maxChunkBytes {
		size++
	}
	longest := gzipBody(t, noise[:size])
	if len(longest) != maxChunkBytes {
		t.Fatalf("the part has %d bytes, want %d", len(longest), maxChunkBytes)
	}
	if got, err := io.Copy(io.Discard, NewConcatReader(bytes.NewReader(append(longest, longest...)))); err != nil || got < 2*(maxChunkBytes-1000) {
		t.Fatalf("read %d bytes of the longest parts, %v", got, err)
	}
}

func TestFilesWithPartsThatAreNotComplete(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for round := range 1000 {
		var file []byte
		var want strings.Builder
		for i := range 1 + r.IntN(8) {
			text := strings.Repeat(fmt.Sprintf("{\"n\":%d,\"r\":%d}\n", i, r.Uint64()), 1+r.IntN(40))
			part := gzipBody(t, []byte(text))
			switch r.IntN(4) {
			case 0:
				// Its last bytes can look like what does not belong to it, so they are left out.
				cut := bytes.TrimRight(part[:r.IntN(len(part))], "\x00\x1f\x8b")
				file = append(append(file, cut...), noData...)
				want.WriteString(readable(t, cut))
			case 1:
				file = append(append(file, make([]byte, r.IntN(9000))...), part...)
				want.WriteString(text)
			default:
				file = append(file, part...)
				want.WriteString(text)
			}
		}
		got, err := io.ReadAll(NewConcatReader(bytes.NewReader(file)))
		if err != nil || string(got) != want.String() {
			t.Fatalf("round %d: %d bytes, want %d, %v", round, len(got), want.Len(), err)
		}
	}
}

func TestStyleSheetsAreFoundWhereverTheyAre(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	for _, before := range []int{0, 1, 256<<10 - 300, 256<<10 - 80, 256<<10 - 40, 256<<10 - 1, 256 << 10, 700_000} {
		for _, text := range []string{`"_cssRef":"` + hash + `"`, `"_cssRef" : "` + hash + `"`} {
			for name, r := range map[string]io.Reader{"at once": strings.NewReader(strings.Repeat("x", before) + text + "}"), "in small pieces": iotest.HalfReader(strings.NewReader(strings.Repeat("x", before) + text))} {
				found := map[string]struct{}{}
				if err := collectCSSReferences(r, found); err != nil || len(found) != 1 {
					t.Errorf("%d bytes before it, %s: %v, %v", before, name, found, err)
				}
			}
		}
	}
	found := map[string]struct{}{}
	if err := collectCSSReferences(strings.NewReader(`"_cssRef":"`+hash[1:]+`" "cssRef":"`+hash+`"`), found); err != nil || len(found) != 0 {
		t.Errorf("found %v, %v", found, err)
	}
}

// A storage that fails in the middle is not the end of the recording.
func TestAnErrorOfTheStorageIsNotTheEnd(t *testing.T) {
	away := errors.New("the storage is away")
	whole := append(gzipBody(t, []byte("{\"n\":1}\n")), gzipBody(t, []byte("{\"n\":2}\n"))...)
	for size := range whole {
		for _, broken := range []error{away, io.ErrUnexpectedEOF} {
			got, err := io.ReadAll(NewConcatReader(io.MultiReader(bytes.NewReader(whole[:size]), iotest.ErrReader(broken))))
			if !errors.Is(err, broken) || !strings.HasPrefix("{\"n\":1}\n{\"n\":2}\n", string(got)) {
				t.Fatalf("after %d bytes: read %q, %v; want the error %v", size, got, err, broken)
			}
		}
	}
}

// Behind the cut there can be the first bytes of another part that was cut off too, or a few
// bytes without data. With them, the last event could become another one.
func TestNoEventIsMadeOfWhatFollowsACut(t *testing.T) {
	next := packedPart(`{"type":3,"id":"next"}` + "\n")
	events := func(n int) string {
		var text strings.Builder
		for i := range n {
			fmt.Fprintf(&text, `{"type":3,"data":{"source":1,"x":%d,"id":%d},"timestamp":%d}`+"\n", i*977%2000, i*31%500, 1798245066251+i*7919)
		}
		return text.String()
	}
	for name, tail := range map[string][]byte{
		"nothing": nil, "one byte of a part": gzipStart[:1], "two bytes of a part": gzipStart[:2],
		"one zero": make([]byte, 1), "15 zeros": make([]byte, 15), "zeros and a byte of a part": {0, 0, 0, 0x1f},
		"two cut parts": {0x1f, 0x1f, 0x8b}, "a byte of a part and zeros": append([]byte{0x1f}, make([]byte, 9)...),
	} {
		for _, last := range []bool{true, false} {
			shown := 0
			for n := 1; n <= 12; n++ {
				text := events(n)
				var packed bytes.Buffer
				zw := gzip.NewWriter(&packed)
				_, _ = io.WriteString(zw, text)
				_ = zw.Close()
				for cut := 1; cut < packed.Len(); cut++ {
					file := append(bytes.Clone(packed.Bytes()[:cut]), tail...)
					if !last {
						file = append(file, next...)
					}
					got, err := io.ReadAll(NewConcatReader(bytes.NewReader(file)))
					if err != nil {
						t.Fatal(err)
					}
					if !last {
						whole, err := io.ReadAll(NewConcatReader(bytes.NewReader(next)))
						if err != nil || !bytes.HasSuffix(got, whole) {
							t.Fatalf("%s, cut at %d: the next part is missing, %v", name, cut, err)
						}
						got = got[:len(got)-len(whole)]
					}
					if !strings.HasPrefix(text, string(got)) {
						t.Fatalf("%s, last %v, %d events cut at %d: nobody sent %q", name, last, n, cut, got)
					}
					shown += bytes.Count(got, []byte("\n"))
				}
			}
			if shown == 0 {
				t.Errorf("%s: no event at all", name)
			}
		}
	}
}

// The limit is for what cannot be read. Two large parts that were cut off are not that.
func TestTwoLargeCutPartsDoNotEndTheRecording(t *testing.T) {
	var large bytes.Buffer
	zw := gzip.NewWriter(&large)
	for size := 0; size < 12<<20; {
		n, _ := fmt.Fprintf(zw, `{"type":3,"pad":"%s","n":%d}`+"\n", strings.Repeat("a", 1000), size)
		size += n
	}
	_ = zw.Close()
	cut := large.Bytes()[:large.Len()-20]
	next := packedPart(`{"type":3,"id":"next"}` + "\n")
	reader := NewConcatReader(bytes.NewReader(slices.Concat(cut, cut, next)))
	size, err := io.Copy(io.Discard, reader)
	if skipped := reader.Skipped(); err != nil || skipped.Limit || skipped.Places != 1 || size < 23<<20 || reader.complete == 0 {
		t.Errorf("read %d bytes, %+v, %v", size, skipped, err)
	}
}

func packedPart(text string) []byte {
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	_, _ = io.WriteString(zw, text)
	_ = zw.Close()
	return packed.Bytes()
}
