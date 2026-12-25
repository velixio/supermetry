package replay

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"slices"
)

// gzipStart is how every part of a recording begins.
var gzipStart = []byte{0x1f, 0x8b, 0x08}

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

// NewConcatReader reads the parts of a recording one after the other. It leaves out a part
// that is not complete, because the server ended while it wrote it, and goes on with the
// next one. An error of the storage is not the end of the recording: the reader returns it.
func NewConcatReader(r io.Reader) io.Reader {
	return &concatReader{source: partSource{r: r}}
}

type concatReader struct {
	source partSource
	gzip   gzip.Reader
	part   bytes.Buffer // what is left of the current part
	done   bool
	packed int64 // of all parts until now, and unpacked
	plain  int64
	tries  int // that found no complete part, and what they unpacked
	wasted int64
}

func (r *concatReader) Read(p []byte) (int, error) {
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
func (r *concatReader) nextPart() {
	r.source.begin()
	r.part.Reset()
	size, err := r.unpack()
	if err == nil {
		r.packed += int64(r.source.at)
		r.plain += size
		if r.plain > freeBytes+maxRatio*r.packed {
			r.part.Reset()
			r.done = true
		}
		return
	}
	r.part.Reset()
	r.tries++
	r.wasted += size
	r.done = errors.Is(err, errPartTooLarge) || r.tries > maxBrokenParts || r.wasted > maxBrokenBytes || !r.source.next()
}

// unpack puts the whole next part into r.part, or returns an error if it is not complete.
func (r *concatReader) unpack() (int64, error) {
	if err := r.gzip.Reset(&r.source); err != nil {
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
	r    io.Reader
	kept []byte
	at   int   // what comes next in kept
	err  error // of the storage, other than the end
}

func (s *partSource) begin() {
	s.kept, s.at = s.kept[s.at:], 0
}

// next goes to where a part can begin after the beginning of this one.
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
			s.kept, from = s.kept[max(from, len(s.kept)-len(gzipStart)+1):], 0
		}
		if s.fill() != nil {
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
