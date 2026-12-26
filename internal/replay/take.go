package replay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/minio/minio-go/v7"
)

// moveFolder has the markers of a move.
const moveFolder = "storage-move"

// takeMode says what to do with a file that both places have, if neither is the
// beginning of the other.
type takeMode int

const (
	// takeJoin puts the file before what the new place has, without the parts that both begin
	// with: a recording began in the old one. In rare cases, such as parts that a server stored
	// while it was still stopping, the order is the other one. That does no harm, because the
	// player sorts by time.
	takeJoin takeMode = iota
	takeKeep          // the name says what is in the file: the new one stays
)

// taker is a storage that can take a file from another one.
type taker interface {
	BlobStore
	// take stores the first size bytes of the source under the key. It returns no error
	// once the storage has them for good, and never replaces what it had already.
	take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error)
}

// taken tells what a storage had before.
type taken struct {
	before bool   // a whole file with this name, which takeKeep has left there
	sum    []byte // its SHA-256, if it is another one and had to be written again
}

type openFunc func() (io.ReadCloser, error)

type relation int

const (
	differ relation = iota
	sourceInTarget
	targetInSource // the target is cut off
)

// compareBlobs also returns how much of the beginning is the same in both, or a little less.
func compareBlobs(target, source io.Reader) (found relation, common int64, err error) {
	left, right := make([]byte, 32<<10), make([]byte, 32<<10)
	for {
		n, err := io.ReadFull(target, left)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return differ, 0, err
		}
		m, err := io.ReadFull(source, right)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return differ, 0, err
		}
		same := min(n, m)
		if !bytes.Equal(left[:same], right[:same]) {
			for i := range same {
				if left[i] != right[i] {
					return differ, common + int64(i), nil
				}
			}
		}
		common += int64(same)
		switch {
		case m < len(right) && m <= n:
			return sourceInTarget, common, nil
		case n < len(left):
			return targetInSource, common, nil
		}
	}
}

// sharedParts returns the size of the complete parts of a recording in its first bytes. Two
// files of one recording begin with the same parts if the server before this one added more
// to the old file after it was copied. Without this, their events would be there twice.
func sharedParts(recording io.Reader, common int64) (int64, error) {
	reader := NewConcatReader(io.LimitReader(recording, common))
	_, err := io.Copy(io.Discard, reader)
	return reader.complete, err
}

var (
	errSourceCut     = errors.New("the file in the old storage is shorter than before")
	errObjectChanges = errors.New("the object changed during every try")
	// errUnstorable: the new storage can never have a file with that name.
	errUnstorable   = errors.New("the storage cannot have a file with this name")
	errNoConditions = errors.New("the storage does not support conditional uploads")
)

// exactReader reads that many bytes, and fails if there are fewer.
type exactReader struct {
	io.Reader
	left int64
}

func (r *exactReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n, err := r.Reader.Read(p[:min(int64(len(p)), r.left)])
	if r.left -= int64(n); errors.Is(err, io.EOF) && r.left > 0 {
		err = errSourceCut
	} else if r.left == 0 {
		err = nil
	}
	return n, err
}

// lockForMove keeps out everything that changes a file. It waits without a place in
// the queue of the lock, so that recordings are never held up by a move that waits.
func (s *DiskStore) lockForMove(ctx context.Context) error {
	for !s.changes.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil
}

// take writes a file beside the target and gives it the name in one step, under the
// lock that Append needs too.
func (s *DiskStore) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error) {
	name, err := validateBlobPath(key)
	if err != nil {
		return taken{}, errors.Join(errUnstorable, err)
	}
	root, err := s.openRoot()
	if err != nil {
		return taken{}, err
	}
	defer root.Close()
	cut := false
	if mode == takeKeep {
		// The file can be large, but no part is ever added to it: no lock is needed.
		found, exists, err := keepNamed(root, name, source, size)
		if err != nil {
			return taken{}, unstorable(err)
		}
		if exists && found != targetInSource {
			return taken{before: true}, syncFolders(root, filepath.Dir(name))
		}
		cut = exists
	}
	file, incoming, err := createIncoming(root, name)
	if err != nil {
		return taken{}, unstorable(err)
	}
	defer func() {
		_ = file.Close()
		_ = root.Remove(incoming) // it has the final name after success
	}()
	reader, err := source()
	if err != nil {
		return taken{}, err
	}
	_, err = io.Copy(file, contextReader{ctx: ctx, reader: &exactReader{Reader: reader, left: size}})
	if err = errors.Join(err, reader.Close()); err != nil {
		return taken{}, err
	}
	if err := file.Sync(); err != nil {
		return taken{}, err
	}

	if mode == takeKeep {
		if err := file.Close(); err != nil {
			return taken{}, err
		}
		if cut {
			err = root.Rename(incoming, name)
		} else {
			var named bool
			if named, err = s.nameIfFree(ctx, root, incoming, name); err == nil && !named {
				return taken{}, errObjectChanges // uploaded meanwhile: the next run compares it
			}
		}
	} else {
		err = s.nameJoined(ctx, root, file, incoming, name, size)
	}
	if err != nil {
		return taken{}, unstorable(err)
	}
	// Without the lock, so that recordings are not held up. The caller deletes the source
	// only after this.
	return taken{}, syncFolders(root, filepath.Dir(name))
}

// keepNamed compares a file that the target has with the source. One that stays gets
// the time of now, so that no clean-up takes it for an old one: what needs it may come
// later in the move.
func keepNamed(root *os.Root, name string, source openFunc, size int64) (found relation, exists bool, err error) {
	target, err := root.OpenFile(name, os.O_RDWR, 0) // to write is needed for the sync on Windows
	if errors.Is(err, fs.ErrNotExist) {
		return differ, false, nil
	}
	if err != nil {
		return differ, false, err
	}
	defer target.Close()
	reader, err := source()
	if err != nil {
		return differ, false, sourceError{err}
	}
	found, _, err = compareBlobs(target, &exactReader{Reader: reader, left: size})
	if err = errors.Join(err, reader.Close()); err != nil {
		return differ, false, sourceError{err}
	}
	if found == targetInSource {
		return found, true, nil
	}
	now := time.Now()
	return found, true, errors.Join(root.Chtimes(name, now, now), target.Sync())
}

// sourceError is not about the name in the new storage.
type sourceError struct{ error }

func (e sourceError) Unwrap() error { return e.error }

// unstorable marks the errors of a name that the file system cannot have: too long, or
// a file is where a folder must be, or the other way round.
func unstorable(err error) error {
	if err == nil || errors.As(err, new(sourceError)) {
		return err
	}
	for _, reason := range []error{syscall.ENAMETOOLONG, syscall.ENOTDIR, syscall.EISDIR, fs.ErrExist} {
		if errors.Is(err, reason) {
			return errors.Join(errUnstorable, err)
		}
	}
	return err
}

// nameJoined adds what the target has to the finished file, and gives it the name of the
// target. Under the lock, no part can be added in between.
func (s *DiskStore) nameJoined(ctx context.Context, root *os.Root, file *os.File, incoming, name string, size int64) error {
	if err := s.lockForMove(ctx); err != nil {
		return err
	}
	defer s.changes.Unlock()
	target, err := root.OpenFile(name, os.O_RDWR, 0) // to write is needed for the sync on Windows
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		defer target.Close()
		found, common, err := compareBlobs(target, io.NewSectionReader(file, 0, size))
		if err != nil {
			return err
		}
		if found == sourceInTarget {
			return target.Sync() // a stop can have come between the name and the sync
		}
		if found == differ {
			shared, err := sharedParts(io.NewSectionReader(file, 0, size), common)
			if err != nil {
				return err
			}
			if _, err := target.Seek(shared, io.SeekStart); err != nil {
				return err
			}
			if _, err := io.Copy(file, contextReader{ctx: ctx, reader: target}); err != nil {
				return err
			}
			if err := file.Sync(); err != nil {
				return err
			}
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	return root.Rename(incoming, name)
}

// take uploads a file in one step, and only if the object is still the one that was
// read. The lock of the waiting part keeps out an upload of this server, for storages
// that do not support the condition.
func (s *S3Store) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (had taken, err error) {
	if _, err := validateBlobPath(key); err != nil {
		return taken{}, err
	}
	if !validObjectKey(s.objectKey(key)) {
		return taken{}, errUnstorable
	}
	if spill, ok := s.spills.get(key); ok {
		spill.mu.Lock()
		defer spill.mu.Unlock()
	}
	conditional := !s.noConditions.Load()
	for i := range uploadTries {
		found, done, err := s.tryTake(ctx, key, source, size, mode, conditional)
		if i > 0 && !had.before {
			found.before = false // it can be from the try before, whose answer was lost
		}
		had = found
		if errors.Is(err, errNoConditions) {
			conditional = false
			continue
		}
		if done || err != nil {
			return had, err
		}
	}
	return taken{}, errObjectChanges
}

func sizeOfShared(source openFunc, size, common int64) (shared int64, err error) {
	reader, err := source()
	if err != nil {
		return 0, err
	}
	shared, err = sharedParts(&exactReader{Reader: reader, left: size}, common)
	return shared, errors.Join(err, reader.Close())
}

func (s *S3Store) tryTake(ctx context.Context, key string, source openFunc, size int64, mode takeMode, conditional bool) (had taken, done bool, err error) {
	object, info, exists, err := s.getObject(ctx, key)
	if err != nil {
		return had, false, err
	}
	found, renew := targetInSource, false
	var shared int64 // parts that both begin with
	if exists {
		reader, err := source()
		if err != nil {
			return had, false, errors.Join(err, object.Close())
		}
		var common int64
		found, common, err = compareBlobs(object, &exactReader{Reader: reader, left: size})
		if err = errors.Join(err, reader.Close()); err != nil {
			return had, false, errors.Join(err, object.Close())
		}
		if err := object.Close(); err != nil {
			return had, false, fmt.Errorf("close replay S3 object: %w", err)
		}
		had.before = mode == takeKeep && found != targetInSource
		switch {
		case mode == takeKeep && found != targetInSource && isStyleSheet(key):
			// What the target has is uploaded again for the time of now, so that the clean-up
			// does not delete it before its recordings are here.
			renew = true
		case found == sourceInTarget, mode == takeKeep && found == differ:
			return had, true, nil
		case found == differ:
			if shared, err = sizeOfShared(source, size, common); err != nil {
				return had, false, err
			}
		}
	}

	var body io.Reader
	var total int64
	if !renew {
		reader, err := source()
		if err != nil {
			return had, false, err
		}
		defer reader.Close()
		body, total = &exactReader{Reader: reader, left: size}, size
	}
	opts := minio.PutObjectOptions{DisableMultipart: true, DisableContentSha256: true}
	if parts := formatParts(partsOf(info)); parts != "" {
		// Otherwise a part that waits here and is stored already would be added again.
		opts.UserMetadata = map[string]string{partsMetadata: parts}
	}
	if renew || exists && found == differ {
		later, now, still, err := s.getObject(ctx, key)
		if err != nil {
			return had, false, err
		}
		if !still {
			return had, false, nil
		}
		defer later.Close()
		if now.ETag != info.ETag {
			return had, false, nil
		}
		if renew {
			if found == differ { // so that it can be compared afterwards
				sum := sha256.New()
				if _, err := io.Copy(sum, later); err != nil {
					return had, false, fmt.Errorf("read replay S3 object: %w", err)
				}
				had.sum = sum.Sum(nil)
				again, same, still, err := s.getObject(ctx, key)
				if err != nil {
					return had, false, err
				}
				if !still {
					return had, false, nil
				}
				defer again.Close()
				if same.ETag != info.ETag {
					return had, false, nil
				}
				later = again
			}
			body, total = later, now.Size
		} else {
			if _, err := io.CopyN(io.Discard, later, shared); err != nil {
				return had, false, fmt.Errorf("read replay S3 object: %w", err)
			}
			body, total = io.MultiReader(body, later), size+now.Size-shared
		}
	}
	if conditional && exists {
		opts.SetMatchETag(strongETag(info.ETag))
	} else if conditional {
		opts.SetMatchETagExcept("*")
	}
	_, err = s.client.PutObject(ctx, s.bucket, s.objectKey(key), body, total, opts)
	if err == nil {
		if !conditional {
			s.noConditions.Store(true)
		}
		return had, true, nil
	}
	answer := minio.ToErrorResponse(err)
	switch {
	case answer.Code == "KeyTooLongError":
		return had, false, errors.Join(errUnstorable, err)
	case !conditional:
	case answer.StatusCode == http.StatusPreconditionFailed, answer.StatusCode == http.StatusConflict,
		exists && answer.StatusCode == http.StatusNotFound:
		return had, false, nil
	case answer.StatusCode == http.StatusNotImplemented, answer.Code == "NotImplemented",
		answer.Code == "InvalidRequest", answer.Code == "InvalidArgument":
		return had, false, errNoConditions
	}
	return had, false, fmt.Errorf("put replay S3 object: %w", err)
}
