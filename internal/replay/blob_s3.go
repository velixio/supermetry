package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// closeUploads is how many recordings are uploaded at once when the server stops.
const closeUploads = 8

type S3Store struct {
	client *minio.Client
	bucket string
	prefix string
	spills *spillSet
	// noConditions is set when the storage refuses uploads with a condition.
	noConditions atomic.Bool
}

func NewS3Store(cfg S3Settings, spillDir string) (*S3Store, error) {
	if cfg.Endpoint == "" || cfg.Bucket == "" || cfg.Region == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("incomplete replay S3 settings")
	}
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return nil, errors.New("invalid replay S3 endpoint")
	}
	if endpoint.Path != "" && endpoint.Path != "/" {
		return nil, errors.New("replay S3 endpoint must not contain a path")
	}
	spills, err := newSpillSet(spillDir)
	if err != nil {
		return nil, err
	}
	client, err := minio.New(endpoint.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure:       endpoint.Scheme == "https",
		Region:       cfg.Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return nil, fmt.Errorf("create replay S3 client: %w", err)
	}
	return &S3Store{
		client: client, bucket: cfg.Bucket,
		prefix: strings.Trim(cfg.Prefix, "/"), spills: spills,
	}, nil
}

func (s *S3Store) Append(ctx context.Context, key string, r io.Reader) (int64, error) {
	return s.spills.append(ctx, key, r)
}

func (s *S3Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if _, err := validateBlobPath(key); err != nil {
		return nil, err
	}
	if spill, ok, err := s.spills.open(key); err != nil {
		return nil, err
	} else if ok {
		return s.openWithSpill(ctx, key, spill)
	}
	objectKey := s.objectKey(key)
	if !validObjectKey(objectKey) {
		return nil, fmt.Errorf("open replay S3 object: %w", fs.ErrNotExist)
	}
	if _, err := s.client.StatObject(ctx, s.bucket, objectKey, minio.StatObjectOptions{}); err != nil {
		if !isS3Missing(err) {
			return nil, fmt.Errorf("stat replay S3 object: %w", err)
		}
		// The answer to a HEAD request has no text. That to a GET request says whether only
		// the file is missing.
		if body, _, found, err := s.getObject(ctx, key); err != nil {
			return nil, err
		} else if found { // it came just now
			return body, nil
		}
		return nil, fmt.Errorf("open replay S3 object: %w", fs.ErrNotExist)
	}
	object, err := s.client.GetObject(ctx, s.bucket, objectKey, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("open replay S3 object: %w", err)
	}
	return object, nil
}

func (s *S3Store) PutIfAbsent(ctx context.Context, key string, r io.Reader) (bool, error) {
	if _, err := validateBlobPath(key); err != nil {
		return false, err
	}
	body, err := io.ReadAll(contextReader{ctx: ctx, reader: r})
	if err != nil {
		return false, fmt.Errorf("read replay S3 object: %w", err)
	}
	opts := minio.PutObjectOptions{DisableMultipart: true, DisableContentSha256: true}
	opts.SetMatchETagExcept("*")
	_, err = s.client.PutObject(ctx, s.bucket, s.objectKey(key), bytes.NewReader(body), int64(len(body)), opts)
	if err != nil {
		response := minio.ToErrorResponse(err)
		if response.StatusCode == 412 || response.Code == "PreconditionFailed" {
			return false, nil
		}
		return false, fmt.Errorf("put replay S3 object: %w", err)
	}
	return true, nil
}

// putMarker needs no condition, because the name is random. Some storages refuse
// conditional uploads.
func (s *S3Store) putMarker(ctx context.Context, key, text string) error {
	opts := minio.PutObjectOptions{DisableMultipart: true, DisableContentSha256: true}
	_, err := s.client.PutObject(ctx, s.bucket, s.objectKey(key), strings.NewReader(text), int64(len(text)), opts)
	return err
}

func (s *S3Store) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	clean, err := validateBlobPath(prefix)
	if err != nil {
		return 0, err
	}
	prefix = strings.TrimSuffix(filepath.ToSlash(clean), "/") + "/"
	freed, err := s.spills.removePrefix(prefix)
	if err != nil {
		return freed, err
	}
	objectPrefix := s.objectKey(prefix)
	for object := range s.client.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: objectPrefix, Recursive: true}) {
		if object.Err != nil {
			return freed, fmt.Errorf("list replay S3 objects: %w", kindError{object.Err})
		}
		if err := s.client.RemoveObject(ctx, s.bucket, object.Key, minio.RemoveObjectOptions{}); err != nil {
			return freed, fmt.Errorf("delete replay S3 object: %w", kindError{err})
		}
		freed += object.Size
	}
	return freed, ctx.Err() // a listing that is cancelled ends without an error
}

func (s *S3Store) Delete(ctx context.Context, key string) (int64, error) {
	if _, err := validateBlobPath(key); err != nil {
		return 0, err
	}
	freed, err := s.spills.removeKey(key)
	if err != nil {
		return 0, err
	}
	objectKey := s.objectKey(key)
	if !validObjectKey(objectKey) {
		return freed, nil
	}
	info, err := s.client.StatObject(ctx, s.bucket, objectKey, minio.StatObjectOptions{})
	if isS3Missing(err) {
		return freed, nil
	}
	if err != nil {
		return freed, fmt.Errorf("stat replay S3 object: %w", err)
	}
	if err := s.client.RemoveObject(ctx, s.bucket, objectKey, minio.RemoveObjectOptions{}); err != nil {
		return freed, fmt.Errorf("delete replay S3 object: %w", err)
	}
	return freed + info.Size, nil
}

// Size returns how much Open would return now: the stored parts and what the spill
// adds to them.
func (s *S3Store) Size(ctx context.Context, key string) (int64, error) {
	if _, err := validateBlobPath(key); err != nil {
		return 0, err
	}
	spill, ok, err := s.spills.open(key)
	if err != nil {
		return 0, err
	}
	if ok {
		defer spill.Close()
		return s.sizeWithSpill(ctx, key, spill)
	}
	info, err := s.client.StatObject(ctx, s.bucket, s.objectKey(key), minio.StatObjectOptions{})
	if isS3Missing(err) {
		return 0, fmt.Errorf("stat replay S3 object: %w", fs.ErrNotExist)
	}
	if err != nil {
		return 0, fmt.Errorf("stat replay S3 object: %w", err)
	}
	return info.Size, nil
}

func (s *S3Store) List(ctx context.Context, prefix string) ([]BlobInfo, error) {
	var blobs []BlobInfo
	if err := s.Walk(ctx, prefix, func(blob BlobInfo) error {
		blobs = append(blobs, blob)
		return nil
	}); err != nil {
		return nil, err
	}
	return blobs, nil
}

// Walk visits a recording that goes on after an upload once, with the size of the
// stored parts and the spill together.
func (s *S3Store) Walk(ctx context.Context, prefix string, visit func(BlobInfo) error) error {
	clean, err := validateBlobPath(prefix)
	if err != nil {
		return err
	}
	prefix = strings.TrimSuffix(filepath.ToSlash(clean), "/") + "/"
	// First the spills: one that is uploaded during the listing is not missed.
	spills, err := s.spillInfos(ctx, prefix)
	if err != nil {
		return err
	}
	objectPrefix := s.objectKey(prefix)
	// Not ListObjects: its goroutine can stay behind when visit ends the walk early.
	for object := range s.client.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: objectPrefix, Recursive: true}) {
		if object.Err != nil {
			return fmt.Errorf("walk replay S3 objects: %w", kindError{object.Err})
		}
		key := object.Key
		if s.prefix != "" {
			key = strings.TrimPrefix(key, s.prefix+"/")
		}
		if strings.HasSuffix(key, "/") {
			continue // some tools make an empty object for a folder
		}
		blob := BlobInfo{Key: key, Size: object.Size, Modified: object.LastModified}
		if spill, ok := spills[key]; ok {
			delete(spills, key)
			// Otherwise the spill was uploaded since and is in the object.
			if now, _ := s.spills.get(key); now == spill.file {
				blob.Size += spill.info.Size
				if spill.info.Modified.After(blob.Modified) {
					blob.Modified = spill.info.Modified
				}
			}
		}
		if err := visit(blob); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	for _, spill := range spills {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(spill.info); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// everything names all objects under the prefix, whoever has put them there, and the recordings
// that wait for their upload.
func (s *S3Store) everything(ctx context.Context, visit func(name string) error) error {
	for _, key := range s.spills.keys() {
		if err := visit(key); err != nil {
			return err
		}
	}
	folder := s.objectKey("")
	for object := range s.client.ListObjectsIter(ctx, s.bucket, minio.ListObjectsOptions{Prefix: folder, Recursive: true}) {
		if object.Err != nil {
			return kindError{object.Err}
		}
		if err := visit(strings.TrimPrefix(object.Key, folder)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type spillInfo struct {
	file *spillFile
	info BlobInfo
}

func (s *S3Store) spillInfos(ctx context.Context, prefix string) (map[string]spillInfo, error) {
	infos := make(map[string]spillInfo)
	for _, key := range s.spills.keys() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		file, ok := s.spills.get(key)
		if !ok {
			continue
		}
		file.mu.Lock()
		stat, err := os.Stat(file.path)
		file.mu.Unlock()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("stat replay spill: %w", waitingError(err))
		}
		infos[key] = spillInfo{file: file, info: BlobInfo{Key: key, Size: stat.Size(), Modified: stat.ModTime()}}
	}
	return infos, nil
}

func (s *S3Store) CloseSession(ctx context.Context, key string) error {
	if _, err := validateBlobPath(key); err != nil {
		return err
	}
	spill, ok := s.spills.get(key)
	if !ok {
		return nil
	}
	spill.mu.Lock()
	defer spill.mu.Unlock()
	return s.closeSpill(ctx, spill)
}

// CloseIdleSessions seals and uploads spill files whose last write predates
// idleBefore. The spill lock makes the age check atomic with sealing.
func (s *S3Store) CloseIdleSessions(ctx context.Context, idleBefore time.Time) error {
	var result error
	for _, key := range s.spills.keys() {
		spill, ok := s.spills.get(key)
		if !ok {
			continue
		}
		spill.mu.Lock()
		info, err := os.Stat(spill.path)
		if errors.Is(err, os.ErrNotExist) || err == nil && info.ModTime().After(idleBefore) {
			spill.mu.Unlock()
			continue
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("stat replay spill: %w", waitingError(err)))
			spill.mu.Unlock()
			continue
		}
		result = errors.Join(result, s.closeSpill(ctx, spill))
		spill.mu.Unlock()
	}
	return result
}

// closeSpill uploads the spill and removes it. If that fails, the spill stays and
// takes more parts until the next try. The caller holds the lock of the spill.
func (s *S3Store) closeSpill(ctx context.Context, spill *spillFile) error {
	spill.sealed = true
	err := s.uploadSpill(ctx, spill)
	if err == nil {
		err = s.spills.remove(spill)
	}
	spill.sealed, spill.uploaded = err == nil, err == nil
	return err
}

// uploadWaiting uploads all spills of the folder, also those that came after the start.
// Only for a storage that no server uses any more.
func (s *S3Store) uploadWaiting(ctx context.Context) error {
	if err := s.spills.scan(); err != nil {
		return err
	}
	return s.CloseIdleSessions(ctx, time.Now().Add(24*time.Hour))
}

// Close uploads all spills, several at once, until ctx ends. The others stay on the
// disk for the next start.
func (s *S3Store) Close(ctx context.Context) error {
	s.spills.markClosed()
	var (
		result error
		mu     sync.Mutex
		wg     sync.WaitGroup
	)
	places := make(chan struct{}, closeUploads)
	keys := s.spills.keys()
	for i, key := range keys {
		places <- struct{}{}
		if err := ctx.Err(); err != nil {
			mu.Lock()
			result = errors.Join(result, fmt.Errorf("%d recordings are uploaded after the next start: %w", len(keys)-i, err))
			mu.Unlock()
			break
		}
		wg.Add(1)
		go func() {
			defer func() { <-places; wg.Done() }()
			if err := s.CloseSession(ctx, key); err != nil {
				mu.Lock()
				result = errors.Join(result, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return result
}

func (s *S3Store) objectKey(key string) string {
	if s.prefix == "" {
		return key
	}
	return s.prefix + "/" + key
}

// validObjectKey is false for the names that no S3 storage can have. The client refuses
// them too, with an error that has no code.
func validObjectKey(key string) bool { return len(key) <= 1024 && utf8.ValidString(key) }

// isS3Missing is false when the bucket is missing: then nobody knows about the file.
func isS3Missing(err error) bool {
	if err == nil {
		return false
	}
	response := minio.ToErrorResponse(err)
	return response.Code != "NoSuchBucket" && (response.StatusCode == 404 || response.Code == "NoSuchKey" || response.Code == "NotFound")
}

type sizedFile struct {
	*os.File
	size int64
}

func ioFileWithSize(name string) (*sizedFile, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open replay spill: %w", waitingError(err))
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("stat replay spill: %w", waitingError(err))
	}
	return &sizedFile{File: file, size: info.Size()}, nil
}
