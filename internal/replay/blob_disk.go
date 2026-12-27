package replay

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	blobFileMode = 0o640
	blobDirMode  = 0o750
)

type DiskStore struct {
	dir string
	// changes is held by everything that changes a file, and alone by a move that joins
	// two parts of a recording and by the replacement for a hard link.
	changes sync.RWMutex
}

func NewDiskStore(dir string) (*DiskStore, error) {
	if dir == "" {
		return nil, errors.New("replay disk directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve replay disk directory: %w", err)
	}
	if err := os.MkdirAll(abs, blobDirMode); err != nil {
		return nil, fmt.Errorf("create replay disk directory: %w", err)
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, fmt.Errorf("open replay disk directory: %w", err)
	}
	if err := root.Close(); err != nil {
		return nil, fmt.Errorf("close replay disk directory: %w", err)
	}
	return &DiskStore{dir: abs}, nil
}

func (s *DiskStore) Append(ctx context.Context, key string, r io.Reader) (int64, error) {
	name, err := validateBlobPath(key)
	if err != nil {
		return 0, err
	}
	root, err := s.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	s.changes.RLock()
	defer s.changes.RUnlock()
	if err := root.MkdirAll(filepath.Dir(name), blobDirMode); err != nil {
		return 0, fmt.Errorf("create replay blob parent: %w", err)
	}
	file, err := root.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, blobFileMode)
	if err != nil {
		return 0, fmt.Errorf("open replay blob for append: %w", kindError{err})
	}
	written, copyErr := io.Copy(file, contextReader{ctx: ctx, reader: r})
	closeErr := file.Close()
	if copyErr != nil {
		return written, fmt.Errorf("append replay blob: %w", copyErr)
	}
	if closeErr != nil {
		return written, fmt.Errorf("close replay blob: %w", closeErr)
	}
	return written, nil
}

func (s *DiskStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name, err := validateBlobPath(key)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	file, err := root.Open(name)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("open replay blob: %w", err)
	}
	return &rootedFile{File: file, root: root}, nil
}

// PutIfAbsent gives the file its name once all of it is on disk. Until then, a part that
// arrives for the same name begins a file of its own.
func (s *DiskStore) PutIfAbsent(ctx context.Context, key string, r io.Reader) (bool, error) {
	name, err := validateBlobPath(key)
	if err != nil {
		return false, err
	}
	root, err := s.openRoot()
	if err != nil {
		return false, err
	}
	defer root.Close()
	if _, err := root.Lstat(name); err == nil {
		return false, nil
	}
	file, incoming, err := createIncoming(root, name)
	if err != nil {
		return false, err
	}
	defer func() {
		_ = file.Close()
		_ = root.Remove(incoming)
	}()
	if _, err := io.Copy(file, contextReader{ctx: ctx, reader: r}); err != nil {
		return false, fmt.Errorf("write replay blob: %w", err)
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil { // a move deletes the other copy after this
		return false, fmt.Errorf("write replay blob: %w", err)
	}
	if created, err := s.nameIfFree(ctx, root, incoming, name); err != nil || !created {
		return false, err
	}
	return true, syncFolders(root, filepath.Dir(name))
}

// nameIfFree gives a finished file its name, unless there is a file with that name.
func (s *DiskStore) nameIfFree(ctx context.Context, root *os.Root, incoming, name string) (bool, error) {
	s.changes.RLock()
	err := root.Link(incoming, name)
	s.changes.RUnlock()
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case errors.Is(err, fs.ErrNotExist): // the folder was deleted meanwhile
		return false, fmt.Errorf("name replay blob: %w", err)
	}
	return s.renameIfFree(ctx, root, incoming, name) // some file systems have no hard links
}

func (s *DiskStore) renameIfFree(ctx context.Context, root *os.Root, incoming, name string) (bool, error) {
	if err := s.lockForMove(ctx); err != nil {
		return false, err
	}
	defer s.changes.Unlock()
	if _, err := root.Lstat(name); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("name replay blob: %w", err)
	}
	if err := root.Rename(incoming, name); err != nil {
		return false, fmt.Errorf("name replay blob: %w", err)
	}
	return true, nil
}

const (
	// incomingPrefix begins the name of a file that is being written.
	incomingPrefix = ".incoming-"
	// incomingAge is how long nothing was written to such a file before it is a leftover.
	incomingAge = 24 * time.Hour
)

// folderSyncError leaves out the answers of file systems that cannot sync a folder.
func folderSyncError(err error) error {
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	return err
}

// isIncoming is exact, because the files of an uploaded bundle keep their names.
func isIncoming(name string) bool {
	random, ok := strings.CutPrefix(name, incomingPrefix)
	return ok && len(random) == 26 && strings.Trim(random, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == ""
}

// createIncoming creates a file in the folder of the final one.
func createIncoming(root *os.Root, name string) (*os.File, string, error) {
	if err := root.MkdirAll(filepath.Dir(name), blobDirMode); err != nil {
		return nil, "", fmt.Errorf("create replay blob parent: %w", err)
	}
	incoming := filepath.Join(filepath.Dir(name), incomingPrefix+rand.Text())
	file, err := root.OpenFile(incoming, os.O_CREATE|os.O_EXCL|os.O_RDWR, blobFileMode)
	if err != nil {
		return nil, "", fmt.Errorf("create replay blob: %w", err)
	}
	return file, incoming, nil
}

// syncFolders keeps the name of a new file, and those of its folders, over a power cut.
func syncFolders(root *os.Root, name string) error {
	if runtime.GOOS == "windows" {
		return nil // folders cannot be synced there
	}
	for ; ; name = filepath.Dir(name) {
		folder, err := root.Open(name)
		if err != nil {
			return fmt.Errorf("sync replay folder: %w", err)
		}
		if err := errors.Join(folderSyncError(folder.Sync()), folder.Close()); err != nil {
			return fmt.Errorf("sync replay folder: %w", err)
		}
		if name == "." {
			return nil
		}
	}
}

func (s *DiskStore) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	name, err := validateBlobPath(prefix)
	if err != nil {
		return 0, err
	}
	root, err := s.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	s.changes.RLock()
	defer s.changes.RUnlock()
	var freed int64
	err = fs.WalkDir(root.FS(), filepath.ToSlash(name), func(path string, entry fs.DirEntry, walkErr error) error {
		if errors.Is(walkErr, fs.ErrNotExist) {
			return nil // removed meanwhile, or nothing is there
		}
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		freed += info.Size()
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("measure replay blob prefix: %w", kindError{err})
	}
	if err := root.RemoveAll(name); err != nil {
		return 0, fmt.Errorf("delete replay blob prefix: %w", kindError{err})
	}
	return freed, nil
}

func (s *DiskStore) Delete(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	name, err := validateBlobPath(key)
	if err != nil {
		return 0, err
	}
	root, err := s.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	s.changes.RLock()
	defer s.changes.RUnlock()
	info, err := root.Stat(name)
	if Missing(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("stat replay blob: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, errNotRegular
	}
	if err := root.Remove(name); err != nil {
		return 0, fmt.Errorf("delete replay blob: %w", kindError{err})
	}
	return info.Size(), nil
}

// Size returns the current size of a file.
func (s *DiskStore) Size(_ context.Context, key string) (int64, error) {
	name, err := validateBlobPath(key)
	if err != nil {
		return 0, err
	}
	root, err := s.openRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	info, err := root.Stat(name)
	if err != nil {
		return 0, fmt.Errorf("stat replay blob: %w", err)
	}
	return info.Size(), nil
}

func (s *DiskStore) List(ctx context.Context, prefix string) ([]BlobInfo, error) {
	var blobs []BlobInfo
	if err := s.Walk(ctx, prefix, func(blob BlobInfo) error {
		blobs = append(blobs, blob)
		return nil
	}); err != nil {
		return nil, err
	}
	return blobs, nil
}

// Walk shows only the kind of its own errors. Those of visit keep their text.
func (s *DiskStore) Walk(ctx context.Context, prefix string, visit func(BlobInfo) error) error {
	return s.walk(ctx, prefix, visit, func(_ string, err error) error { return err })
}

// listReadable lists the files without the folders that cannot be read, and names those.
func (s *DiskStore) listReadable(ctx context.Context, prefix string, skipped func(folder string, err error)) ([]BlobInfo, error) {
	var blobs []BlobInfo
	err := s.walk(ctx, prefix, func(blob BlobInfo) error {
		blobs = append(blobs, blob)
		return nil
	}, func(folder string, err error) error {
		skipped(filepath.ToSlash(folder), err)
		return nil
	})
	return blobs, err
}

// walk calls unreadable for a folder that cannot be read, or that does not tell the size of a
// file, and goes on if that returns nil.
func (s *DiskStore) walk(ctx context.Context, prefix string, visit func(BlobInfo) error, unreadable func(folder string, err error) error) error {
	name, err := validateBlobPath(prefix)
	if err != nil {
		return err
	}
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	var walkDir func(string) error
	walkDir = func(dirName string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, err := root.Open(dirName)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return unreadable(dirName, kindError{err})
		}
		defer dir.Close()
		for {
			entries, readErr := dir.ReadDir(64)
			if errors.Is(readErr, fs.ErrNotExist) {
				readErr = io.EOF // the folder was removed meanwhile
			}
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return unreadable(dirName, kindError{readErr})
			}
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				path := filepath.Join(dirName, entry.Name())
				if entry.IsDir() {
					if err := walkDir(path); err != nil {
						return err
					}
					continue
				}
				if !entry.Type().IsRegular() {
					continue
				}
				info, err := entry.Info()
				if isIncoming(entry.Name()) {
					// Not a file yet, and never one if the server stopped while it was written.
					if err == nil && time.Since(info.ModTime()) > incomingAge {
						_ = root.Remove(path)
					}
					continue
				}
				if errors.Is(err, fs.ErrNotExist) {
					continue // removed meanwhile
				}
				if err != nil {
					if err := unreadable(dirName, kindError{err}); err != nil {
						return err
					}
					continue
				}
				if err := visit(BlobInfo{Key: filepath.ToSlash(path), Size: info.Size(), Modified: info.ModTime()}); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
		}
	}
	err = walkDir(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("walk replay blobs: %w", err)
	}
	return nil
}

// RemoveLeftovers removes what a stop has left of files that were being written, from the
// folders that nothing else looks through.
func (s *DiskStore) RemoveLeftovers(ctx context.Context) error {
	for _, folder := range []string{"bundles", "difs", "difcache", "remote-symbols"} {
		if err := s.Walk(ctx, folder, func(BlobInfo) error { return nil }); err != nil {
			return err
		}
	}
	return nil
}

// everything names all files, links and other things that are no folder, whoever has put them
// there. Unlike Walk it takes nothing for missing.
func (s *DiskStore) everything(ctx context.Context, visit func(name string) error) error {
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err = errors.Join(err, ctx.Err()); err != nil || entry.IsDir() {
			return err
		}
		return visit(name)
	})
}

func (s *DiskStore) openRoot() (*os.Root, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		// Not with %w: without the folder it is not known whether it has a file.
		return nil, fmt.Errorf("open replay disk directory: %v", err)
	}
	return root, nil
}

func validateBlobPath(name string) (string, error) {
	if name == "" || filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return "", errBlobPath
	}
	native := filepath.FromSlash(name)
	for _, component := range strings.FieldsFunc(native, func(r rune) bool { return r == '/' || r == '\\' }) {
		if component == ".." {
			return "", errBlobPath
		}
	}
	clean := filepath.Clean(native)
	if clean == "." || !filepath.IsLocal(clean) {
		return "", errBlobPath
	}
	return clean, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

type rootedFile struct {
	*os.File
	root *os.Root
}

func (f *rootedFile) Close() error {
	return errors.Join(f.File.Close(), f.root.Close())
}
