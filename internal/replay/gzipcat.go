package replay

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

// gzipStart is how every part of a recording begins.
var gzipStart = []byte{0x1f, 0x8b, 0x08}

// noData is what a file system can leave at the end of a file when the machine stops.
var noData = make([]byte, 16)

// A recording is read up to these limits and ends there. They keep the work in proportion to
// what is stored, whatever a visitor has sent. Together with maxChunkBytes and maxPartBytes
// they have much room above what the recorder makes: a server leaves one part that is not
// complete when it is killed, and recordings of real pages shrink to a tenth.
const (
	maxBrokenParts = 20               // tries that found no complete part
	maxBrokenBytes = 2 * maxPartBytes // what these tries unpacked
	freeBytes      = 4 * maxPartBytes // a recording may always unpack to this,
	maxRatio       = 100              // and to this many times its size in addition
)

var (
	errPartTooLarge = errors.New("a part of a recording is too large")
	errPartTooLong  = errors.New("a part of a recording is longer than an upload")
)

// NewConcatReader reads the parts of a recording one after the other. Of a part that is not
// complete, because the server ended while it wrote it, it gives the events that are whole,
// and goes on with the next part. An error of the storage is not the end of the recording:
// the reader returns it.
func NewConcatReader(r io.Reader) *ConcatReader {
	return &ConcatReader{source: partSource{r: r}}
}

// ConcatReader reads a recording.
type ConcatReader struct {
	source  partSource
	gzip    gzip.Reader
	part    bytes.Buffer // what is left of the current part
	done    bool
	packed  int64 // of all parts until now, and unpacked
	plain   int64
	tries   int // that found no complete part, and what they unpacked
	wasted  int64
	damaged bool // the last part was not complete
	skipped Skipped

	complete int64 // the bytes until the end of the last complete part
}

// Skipped says what a ConcatReader has not found complete until now.
type Skipped struct {
	Places int   // in the recording where a part is not complete
	Bytes  int64 // in the file at these places
	Events int   // that were read there all the same
	// Limit: the recording is longer, but it was not read to the end, because that would be
	// more work than a recording of its size needs.
	Limit bool
}

// Any reports whether something is missing.
func (s Skipped) Any() bool { return s.Places > 0 || s.Limit }

// Skipped is complete after the end of the recording.
func (r *ConcatReader) Skipped() Skipped { return r.skipped }

func (r *ConcatReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for r.part.Len() == 0 {
		if r.source.err != nil {
			return 0, r.source.err
		}
		if r.done {
			return 0, io.EOF
		}
		r.nextPart()
	}
	return r.part.Read(p)
}

// nextPart tries to unpack a part from here, and looks for the next one if that fails.
func (r *ConcatReader) nextPart() {
	r.source.begin()
	r.part.Reset()
	size, err := r.unpack(&r.source)
	if err == nil {
		r.damaged, r.complete = false, r.source.passed+int64(r.source.at)
		r.packed += int64(r.source.at)
		r.plain += size
		if r.plain > freeBytes+maxRatio*r.packed {
			r.part.Reset()
			r.done, r.skipped.Limit = true, true
		}
		return
	}
	if len(r.source.kept) == 0 { // the end
		r.part.Reset()
		r.done = true
		return
	}
	if !r.damaged {
		r.damaged = true
		r.skipped.Places++
	}
	r.tries++
	r.wasted += size
	if errors.Is(err, errPartTooLarge) || r.tries > maxBrokenParts || r.wasted > maxBrokenBytes {
		r.part.Reset()
		r.done, r.skipped.Limit = true, true
		return
	}
	r.keepWholeEvents()
	begin := r.source.passed
	r.done = !r.source.next()
	r.skipped.Bytes += r.source.passed + int64(r.source.at) - begin
}

// keepWholeEvents leaves only the events in r.part that were written before the part was cut
// off. The gzip reader does not see where that is: it takes what comes next for more of this
// one, and could make another event of it.
func (r *ConcatReader) keepWholeEvents() {
	end, known := r.source.cutAt()
	if r.source.err != nil {
		r.part.Reset()
		return
	}
	if known {
		r.part.Reset()
		_, _ = r.unpack(bytes.NewReader(r.source.kept[:end])) // no more than what was counted
	}
	events, size := wholeEvents(r.part.Bytes())
	if !known && events > 0 { // the last one may be made of what does not belong to this part
		events--
		size = bytes.LastIndexByte(r.part.Bytes()[:size-1], '\n') + 1
	}
	r.part.Truncate(size)
	r.skipped.Events += events
}

// wholeEvents returns how many events are at the beginning of the text, one in a line, and
// their size. A line that is something else is the end, because the player refuses a recording
// with one.
func wholeEvents(text []byte) (events, size int) {
	for {
		length := bytes.IndexByte(text[size:], '\n')
		if length < 1 {
			return events, size
		}
		if line := text[size : size+length]; line[0] != '{' || !json.Valid(line) {
			return events, size
		}
		events++
		size += length + 1
	}
}

// unpack puts the whole next part into r.part, or returns an error if it is not complete.
// Then r.part has what could be unpacked.
func (r *ConcatReader) unpack(from flate.Reader) (int64, error) {
	if err := r.gzip.Reset(from); err != nil {
		return 0, err
	}
	r.gzip.Multistream(false)
	size, err := r.part.ReadFrom(io.LimitReader(&r.gzip, maxPartBytes+1))
	if size > maxPartBytes {
		return size, errPartTooLarge
	}
	return size, err
}

// partSource keeps what was read since the beginning of the part, so that the next part
// can be looked for in it. It has ReadByte, so gzip reads no further than its part, and it
// ends where no part can be longer.
type partSource struct {
	r      io.Reader
	passed int64 // the bytes before kept
	kept   []byte
	at     int   // what comes next in kept
	err    error // of the storage, other than the end
}

func (s *partSource) begin() { s.pass(s.at) }

func (s *partSource) pass(n int) {
	s.passed += int64(n)
	s.kept, s.at = s.kept[n:], 0
}

// cutAt looks for the end of a part that is not complete in what was read of it: another part
// begins there, or there is no data, or the recording ends. Less than that can be there too:
// the first one or two bytes of a part that was cut off as well, or some bytes without data.
// They do not belong to this one, and could make another event of its last one.
func (s *partSource) cutAt() (at int, found bool) {
	end := s.at + len(noData) - 1 // it can have been read only in part
	for len(s.kept) < end && s.fill() == nil {
	}
	at, found = min(end, len(s.kept)), len(s.kept) < end
	for _, sign := range [][]byte{gzipStart, noData} {
		if i := bytes.Index(s.kept[1:at], sign); i >= 0 {
			at, found = i+1, true
		}
	}
	for found && at > 1 {
		rest := bytes.TrimRight(s.kept[:at], "\x00")
		rest = bytes.TrimSuffix(bytes.TrimSuffix(rest, gzipStart[:2]), gzipStart[:1])
		if len(rest) == at {
			break
		}
		at = max(len(rest), 1)
	}
	return at, found
}

// next goes to where a part can begin after the beginning of this one, or to the end.
func (s *partSource) next() bool {
	if len(s.kept) == 0 { // the end
		return false
	}
	from := 1
	for {
		if from < len(s.kept) {
			if i := bytes.Index(s.kept[from:], gzipStart); i >= 0 {
				s.at = from + i
				return true
			}
			// the beginning can be cut in two
			s.pass(max(from, len(s.kept)-len(gzipStart)+1))
			from = 0
		}
		if s.fill() != nil {
			s.at = len(s.kept)
			return false
		}
	}
}

// fill reads more.
func (s *partSource) fill() error {
	if s.err != nil {
		return s.err
	}
	s.kept = slices.Grow(s.kept, 4<<10)
	for range 100 {
		n, err := s.r.Read(s.kept[len(s.kept):cap(s.kept)])
		if n > 0 {
			s.kept = s.kept[:len(s.kept)+n]
			return nil
		}
		if errors.Is(err, io.EOF) {
			return io.EOF
		}
		if err != nil {
			s.err = err
			return err
		}
	}
	s.err = io.ErrNoProgress
	return s.err
}

func (s *partSource) ReadByte() (byte, error) {
	if s.at >= maxChunkBytes {
		return 0, errPartTooLong
	}
	if s.at == len(s.kept) {
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
	s.at++
	return s.kept[s.at-1], nil
}

func (s *partSource) Read(p []byte) (int, error) {
	p = p[:min(len(p), maxChunkBytes-s.at)]
	if len(p) == 0 {
		return 0, errPartTooLong
	}
	if s.at == len(s.kept) {
		if err := s.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.kept[s.at:])
	s.at += n
	return n, nil
}
