package replay

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"
)

const (
	// partsMetadata names the uploads that an object consists of.
	partsMetadata = "Supermetry-Parts"
	// maxParts keeps partsMetadata well below the 2 KB that S3 allows.
	maxParts = 20
	// uploadTries is how often an upload starts again because the object has changed.
	uploadTries = 5
)

var (
	errStaleObject = errors.New("the storage says that the object has changed, but still returns the same one; does a cache or proxy stand before it?")
	errNoSize      = errors.New("read replay S3 object: the storage does not tell its size")
)

// strongETag returns the ETag as the storage compares it. A proxy that compresses
// makes it weak: W/"x", of which the client leaves W/"x.
func strongETag(etag string) string { return strings.Trim(strings.TrimPrefix(etag, "W/"), `"`) }

// storedPart is the beginning of a spill, up to size, that an object contains.
type storedPart struct {
	size int64
	sum  string
}

func partsOf(info minio.ObjectInfo) (parts []storedPart) {
	for name, value := range info.UserMetadata {
		if !strings.EqualFold(name, partsMetadata) {
			continue
		}
		for entry := range strings.SplitSeq(value, ",") {
			size, sum, _ := strings.Cut(entry, ":")
			if bytes, err := strconv.ParseInt(size, 10, 64); err == nil && bytes > 0 {
				parts = append(parts, storedPart{size: bytes, sum: sum})
			}
		}
	}
	return parts
}

func formatParts(parts []storedPart) string {
	entries := make([]string, 0, maxParts)
	for _, part := range parts[max(0, len(parts)-maxParts):] {
		entries = append(entries, strconv.FormatInt(part.size, 10)+":"+part.sum)
	}
	return strings.Join(entries, ",")
}

// matchParts reads a spill of that size. stored is how much of its beginning is in the
// parts already: the server can stop after an upload and before it removes the spill,
// and then more can be added to it. whole describes the complete spill.
func matchParts(spill io.Reader, size int64, parts []storedPart) (stored int64, whole storedPart, err error) {
	digest, read := sha256.New(), int64(0)
	sumOf := func(end int64) (string, error) {
		n, err := io.CopyN(digest, spill, end-read)
		read += n
		return hex.EncodeToString(digest.Sum(nil)[:16]), err
	}
	parts = slices.SortedFunc(slices.Values(parts), func(a, b storedPart) int { return cmp.Compare(a.size, b.size) })
	for _, part := range parts {
		if part.size > size {
			break
		}
		sum, err := sumOf(part.size)
		if err != nil {
			return 0, storedPart{}, fmt.Errorf("read replay spill: %w", waitingError(err))
		}
		if sum == part.sum {
			stored = part.size
		}
	}
	sum, err := sumOf(size)
	if err != nil {
		return 0, storedPart{}, fmt.Errorf("read replay spill: %w", waitingError(err))
	}
	return stored, storedPart{size: size, sum: sum}, nil
}

// getObject opens one version of an object. found is false if there is none.
func (s *S3Store) getObject(ctx context.Context, key string) (body io.ReadCloser, info minio.ObjectInfo, found bool, err error) {
	var opts minio.GetObjectOptions
	opts.Set("Cache-Control", "no-cache")
	body, info, _, err = minio.Core{Client: s.client}.GetObject(ctx, s.bucket, s.objectKey(key), opts)
	if isS3Missing(err) {
		return nil, minio.ObjectInfo{}, false, nil
	}
	if err != nil {
		return nil, minio.ObjectInfo{}, false, fmt.Errorf("read replay S3 object: %w", err)
	}
	if info.Size < 0 {
		_ = body.Close()
		return nil, minio.ObjectInfo{}, false, errNoSize
	}
	return body, info, true, nil
}

// openWithSpill reads what is in the storage already and then the spill, which it closes.
func (s *S3Store) openWithSpill(ctx context.Context, key string, spill *os.File) (io.ReadCloser, error) {
	object, info, found, err := s.getObject(ctx, key)
	if err != nil {
		_ = spill.Close()
		return nil, err
	}
	if !found {
		return spill, nil
	}
	fail := func(err error) (io.ReadCloser, error) {
		_ = object.Close()
		_ = spill.Close()
		return nil, err
	}
	stat, err := spill.Stat()
	if err != nil {
		return fail(fmt.Errorf("stat replay spill: %w", waitingError(err)))
	}
	stored, _, err := matchParts(io.NewSectionReader(spill, 0, stat.Size()), stat.Size(), partsOf(info))
	if err != nil {
		return fail(err)
	}
	return &joinedParts{
		Reader: io.MultiReader(object, io.NewSectionReader(spill, stored, stat.Size()-stored)),
		object: object, spill: spill,
	}, nil
}

func (s *S3Store) sizeWithSpill(ctx context.Context, key string, spill *os.File) (int64, error) {
	stat, err := spill.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat replay spill: %w", waitingError(err))
	}
	object, info, found, err := s.getObject(ctx, key)
	if err != nil {
		return 0, err
	}
	if !found {
		return stat.Size(), nil
	}
	defer object.Close()
	stored, _, err := matchParts(io.NewSectionReader(spill, 0, stat.Size()), stat.Size(), partsOf(info))
	if err != nil {
		return 0, err
	}
	return info.Size + stat.Size() - stored, nil
}

type joinedParts struct {
	io.Reader
	object io.Closer
	spill  io.Closer
}

func (p *joinedParts) Close() error { return errors.Join(p.object.Close(), p.spill.Close()) }

// uploadSpill adds the spill to the end of its object. The object is replaced in one
// step, and only if it is still the one that was read: another server can upload its
// own part of the same visit. The caller holds the lock of the spill.
func (s *S3Store) uploadSpill(ctx context.Context, spill *spillFile) error {
	file, err := ioFileWithSize(spill.path)
	if err != nil {
		return err
	}
	defer file.Close()
	var last refusal
	for range uploadTries {
		again, err := s.putAfterStored(ctx, spill.key, file, &last)
		if err != nil {
			return fmt.Errorf("upload replay spill: %w", kindError{err})
		}
		if !again {
			return nil
		}
	}
	return errors.New("upload replay spill: the object changed during every try")
}

// refusal is the answer of the storage to the last try of an upload with a condition.
type refusal struct {
	status int    // 0 before the first refusal
	etag   string // of the object that the condition named, empty for none
	// noConditions: the storage may not support conditions.
	noConditions bool
}

// putAfterStored returns again if it has to be called once more, with the object as it
// is then. The object passes through; it is never in memory as a whole.
func (s *S3Store) putAfterStored(ctx context.Context, key string, file *sizedFile, last *refusal) (again bool, err error) {
	object, info, found, err := s.getObject(ctx, key)
	if err != nil {
		return false, err
	}
	if found {
		defer object.Close()
	}
	etag := strongETag(info.ETag)
	if last.status == http.StatusPreconditionFailed && last.etag == etag {
		// This may be an old answer from a cache: without the condition, the upload
		// could replace parts that it does not show. The spill waits for the next try.
		return false, errStaleObject
	}
	parts := partsOf(info)
	stored, whole, err := matchParts(io.NewSectionReader(file, 0, file.size), file.size, parts)
	if err != nil {
		return false, err
	}
	if found && stored == file.size {
		return false, nil // an earlier try has uploaded it
	}
	var body io.Reader = io.NewSectionReader(file, stored, file.size-stored)
	if found {
		body = io.MultiReader(object, body)
	}
	opts := minio.PutObjectOptions{
		DisableMultipart: true, DisableContentSha256: true,
		UserMetadata: map[string]string{partsMetadata: formatParts(append(parts, whole))},
	}
	conditional := !last.noConditions && !s.noConditions.Load()
	if conditional && found {
		opts.SetMatchETag(etag)
	} else if conditional {
		opts.SetMatchETagExcept("*")
	}
	_, err = s.client.PutObject(ctx, s.bucket, s.objectKey(key), body, info.Size+file.size-stored, opts)
	if err == nil {
		// Without a condition, only two servers that upload the same recording at the
		// same moment can still replace each other's part.
		if last.noConditions && !s.noConditions.Swap(true) {
			slog.WarnContext(ctx, "the storage for recordings does not support conditional uploads", "status", last.status)
		}
		return false, nil
	}
	answer := minio.ToErrorResponse(err)
	switch {
	case !conditional:
		return false, err
	case answer.StatusCode == http.StatusPreconditionFailed, answer.StatusCode == http.StatusConflict,
		found && answer.StatusCode == http.StatusNotFound:
		*last = refusal{status: answer.StatusCode, etag: etag}
		return true, nil
	case answer.StatusCode == http.StatusNotImplemented, answer.Code == "NotImplemented",
		answer.Code == "InvalidRequest", answer.Code == "InvalidArgument":
		*last = refusal{status: answer.StatusCode, noConditions: true}
		return true, nil
	}
	return false, err
}
