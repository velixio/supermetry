package replay

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const spillSuffix = ".spill"

var (
	errSpillClosed  = errors.New("replay spill store is closed")
	errSpillRemoved = errors.New("replay spill is closing")
)

type spillSet struct {
	dir string

	mu     sync.Mutex
	files  map[string]*spillFile
	closed bool
	// appending counts the parts that are being added or wait for the lock of a file.
	appending map[*spillFile]int
}

func (s *spillSet) list(prefix string) ([]BlobInfo, error) {
	var blobs []BlobInfo
	for _, key := range s.keys() {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		file, ok := s.get(key)
		if !ok {
			continue
		}
		file.mu.Lock()
		info, err := os.Stat(file.path)
		file.mu.Unlock()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("stat replay spill: %w", err)
		}
		blobs = append(blobs, BlobInfo{Key: key, Size: info.Size(), Modified: info.ModTime()})
	}
	return blobs, nil
}

type spillFile struct {
	key    string
	path   string
	mu     sync.Mutex
	sealed bool
	// uploaded is set when the file is in the storage and removed here.
	uploaded bool
	// removed is set, under the lock of the set, when the recording is removed.
	removed bool
}

func newSpillSet(dir string) (*spillSet, error) {
	if dir == "" {
		return nil, errors.New("replay spill directory is empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve replay spill directory: %w", err)
	}
	if err := os.MkdirAll(abs, blobDirMode); err != nil {
		return nil, fmt.Errorf("create replay spill directory: %w", err)
	}

	set := &spillSet{dir: abs, files: make(map[string]*spillFile), appending: make(map[*spillFile]int)}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("scan replay spill directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), spillSuffix) {
			continue
		}
		encoded := strings.TrimSuffix(entry.Name(), spillSuffix)
		decoded, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			continue
		}
		key := string(decoded)
		if _, err := validateBlobPath(key); err != nil {
			continue
		}
		set.files[key] = &spillFile{key: key, path: filepath.Join(abs, entry.Name())}
	}
	return set, nil
}

func (s *spillSet) append(ctx context.Context, key string, r io.Reader) (int64, error) {
	if _, err := validateBlobPath(key); err != nil {
		return 0, err
	}
	file, err := s.beginAppend(key, nil)
	if err != nil {
		return 0, err
	}
	defer func() { s.endAppend(file) }()
	file.mu.Lock()
	for file.uploaded { // while this waited for the lock: the part begins a new file
		file.mu.Unlock()
		next, err := s.beginAppend(key, file)
		if err != nil {
			return 0, err
		}
		s.endAppend(file)
		file = next
		file.mu.Lock()
	}
	defer file.mu.Unlock()
	if file.sealed {
		return 0, errSpillRemoved
	}

	handle, err := os.OpenFile(file.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, blobFileMode)
	if err != nil {
		return 0, fmt.Errorf("open replay spill: %w", err)
	}
	written, copyErr := io.Copy(handle, contextReader{ctx: ctx, reader: r})
	closeErr := handle.Close()
	if copyErr != nil {
		return written, fmt.Errorf("append replay spill: %w", copyErr)
	}
	if closeErr != nil {
		return written, fmt.Errorf("close replay spill: %w", closeErr)
	}
	return written, nil
}

func (s *spillSet) open(key string) (*os.File, bool, error) {
	s.mu.Lock()
	file, ok := s.files[key]
	s.mu.Unlock()
	if !ok {
		return nil, false, nil
	}
	file.mu.Lock()
	defer file.mu.Unlock()
	handle, err := os.Open(file.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("open replay spill: %w", err)
	}
	return handle, true, nil
}

func (s *spillSet) get(key string) (*spillFile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	file, ok := s.files[key]
	return file, ok
}

func (s *spillSet) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.files))
	for key := range s.files {
		keys = append(keys, key)
	}
	return keys
}

func (s *spillSet) markClosed() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *spillSet) remove(file *spillFile) error {
	if err := os.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove replay spill: %w", err)
	}
	s.mu.Lock()
	if s.files[file.key] == file {
		delete(s.files, file.key)
	}
	s.mu.Unlock()
	return nil
}

// refuseWaiting refuses the parts that wait for a file of these recordings.
func (s *spillSet) refuseWaiting(match func(key string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for file := range s.appending {
		if match(file.key) {
			file.removed = true
		}
	}
}

func (s *spillSet) removePrefix(prefix string) (int64, error) {
	s.refuseWaiting(func(key string) bool { return strings.HasPrefix(key, prefix) })
	var freed int64
	for _, key := range s.keys() {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		file, ok := s.get(key)
		if !ok {
			continue
		}
		file.mu.Lock()
		file.sealed, file.uploaded = true, false
		info, err := os.Stat(file.path)
		if err == nil {
			freed += info.Size()
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			file.mu.Unlock()
			return freed, fmt.Errorf("stat replay spill: %w", err)
		}
		err = s.remove(file)
		file.mu.Unlock()
		if err != nil {
			return freed, err
		}
	}
	return freed, nil
}

func (s *spillSet) removeKey(key string) (int64, error) {
	s.refuseWaiting(func(waiting string) bool { return waiting == key })
	file, ok := s.get(key)
	if !ok {
		return 0, nil
	}
	file.mu.Lock()
	defer file.mu.Unlock()
	file.sealed, file.uploaded = true, false
	var size int64
	info, err := os.Stat(file.path)
	if err == nil {
		size = info.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("stat replay spill: %w", err)
	}
	if err := s.remove(file); err != nil {
		return 0, err
	}
	return size, nil
}

// beginAppend returns the file for a part, until endAppend. uploaded is the file that
// the part has waited for, if any.
func (s *spillSet) beginAppend(key string, uploaded *spillFile) (*spillFile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errSpillClosed
	}
	if uploaded != nil && uploaded.removed {
		return nil, errSpillRemoved
	}
	if file := s.files[key]; file != nil {
		s.appending[file]++
		return file, nil
	}
	name := base64.RawURLEncoding.EncodeToString([]byte(key)) + spillSuffix
	file := &spillFile{key: key, path: filepath.Join(s.dir, name)}
	s.files[key] = file
	s.appending[file]++
	return file, nil
}

func (s *spillSet) endAppend(file *spillFile) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appending[file]--; s.appending[file] == 0 {
		delete(s.appending, file)
	}
}
