package replay

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

// errOtherFile: the new storage has another file with that name. One of the two can be damaged,
// so the old one stays.
var errOtherFile = errors.New("the new storage has another file with this name")

// sameBytes compares two streams to their ends.
func sameBytes(a, b io.Reader) (bool, error) {
	left, right := make([]byte, 32<<10), make([]byte, 32<<10)
	for {
		n, err := fill(a, left)
		if err != nil {
			return false, err
		}
		m, err := fill(b, right)
		if err != nil {
			return false, err
		}
		if !bytes.Equal(left[:n], right[:m]) {
			return false, nil
		}
		if n < len(left) {
			return true, nil
		}
	}
}

// fill reads until the buffer is full or the stream ends. Unlike io.ReadFull, it does not mix up
// the end with the io.ErrUnexpectedEOF of a stream that is cut off, for example in the checksum
// of a gzip file or in an answer of S3.
func fill(r io.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// both opens the two files, and closes them after compare.
func both(a, b openFunc, compare func(a, b io.Reader) (bool, error)) (same bool, err error) {
	left, err := a()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, left.Close()) }()
	right, err := b()
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, right.Close()) }()
	return compare(left, right)
}

// sameUnpacked compares what is in two gzip files, because a server can compress a file
// differently from the one before. Anything that cannot be unpacked is not the same, and so is
// what unpacks to more than a recording of the size of the old file may.
func sameUnpacked(a, b openFunc, size int64) (bool, error) {
	return both(a, b, func(a, b io.Reader) (bool, error) {
		// The gzip reader does not tell an error of the storage from a damaged file.
		first, second := &stickyReader{r: a}, &stickyReader{r: b}
		limit := freeBytes + maxRatio*size
		same, err := func() (bool, error) {
			left, err := gzip.NewReader(first)
			if err != nil {
				return false, nil
			}
			right, err := gzip.NewReader(second)
			if err != nil {
				return false, nil
			}
			rest := &io.LimitedReader{R: left, N: limit + 1}
			same, err := sameBytes(rest, io.LimitReader(right, limit+1))
			return same && err == nil && rest.N > 0, nil
		}()
		return same, errors.Join(err, first.err, second.err)
	})
}

// stickyReader keeps the error of a storage.
type stickyReader struct {
	r   io.Reader
	err error
}

func (s *stickyReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

// onlyOldChunkIsWhole reports whether the name of an uploaded chunk, which is the SHA-1 of its
// content, fits the old file and not the new one. Then the new one is damaged.
func onlyOldChunkIsWhole(key string, to, from openFunc) (bool, error) {
	name, isChunk := strings.CutPrefix(key, "chunks/")
	if !isChunk {
		return false, nil
	}
	fits := func(open openFunc) (bool, error) {
		reader, err := open()
		if err != nil {
			return false, err
		}
		sum := sha1.New()
		_, err = io.Copy(sum, reader)
		return hex.EncodeToString(sum.Sum(nil)) == name, errors.Join(err, reader.Close())
	}
	if fine, err := fits(to); err != nil || fine {
		return false, err
	}
	return fits(from)
}

// readBack makes sure that the new storage gives the file back, before the only other copy is
// deleted.
func readBack(ctx context.Context, to BlobStore, key string, source openFunc, size int64, mode takeMode, had taken) error {
	target := func() (io.ReadCloser, error) {
		reader, err := to.Open(ctx, key)
		if err != nil {
			return nil, err
		}
		return readCloser{contextReader{ctx: ctx, reader: reader}, reader}, nil
	}
	old := exactly(source, size)
	same, err := both(target, old, func(target, source io.Reader) (bool, error) {
		if mode == takeKeep {
			return sameBytes(target, source)
		}
		found, _, err := compareBlobs(target, source) // a recording can have more by now
		return found == sourceInTarget, err
	})
	if err != nil || same {
		return err
	}
	if !had.before {
		return errNotReadBack
	}
	if same, err = sameUnpacked(target, old, size); err != nil || same {
		return err
	}
	return errOtherFile
}

type readCloser struct {
	io.Reader
	io.Closer
}

// exactly opens the first size bytes of a file.
func exactly(open openFunc, size int64) openFunc {
	return func() (io.ReadCloser, error) {
		reader, err := open()
		if err != nil {
			return nil, err
		}
		return readCloser{&exactReader{Reader: reader, left: size}, reader}, nil
	}
}
