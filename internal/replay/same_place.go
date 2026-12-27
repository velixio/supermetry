package replay

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// SamePlace reports whether two storages are the same place, or one is inside the
// other, whatever their credentials. A move between them could delete the only copy.
// It returns an error if it cannot tell.
func SamePlace(a, b StorageSettings) (bool, error) {
	if a.Backend.V != b.Backend.V {
		return false, nil
	}
	if a.Backend.V == "s3" {
		left, err := s3Host(a.S3.V.Endpoint)
		if err != nil {
			return false, err
		}
		right, err := s3Host(b.S3.V.Endpoint)
		if err != nil {
			return false, err
		}
		return left == right && a.S3.V.Bucket == b.S3.V.Bucket &&
			inside(s3Root(a.S3.V.Prefix), s3Root(b.S3.V.Prefix), "/"), nil
	}
	left, leftInfo, err := realPath(a.Dir.V)
	if err != nil {
		return false, err
	}
	right, rightInfo, err := realPath(b.Dir.V)
	if err != nil {
		return false, err
	}
	return inside(left, right, string(filepath.Separator)) ||
		leftInfo != nil && rightInfo != nil && os.SameFile(leftInfo, rightInfo), nil
}

// SameAsNew is SamePlace for the two storages of a move. If the new one is the reason that it
// cannot tell, the error says so.
func SameAsNew(from, to StorageSettings) (bool, error) {
	same, err := SamePlace(from, to)
	if err == nil {
		return same, nil
	}
	var toErr error
	if to.Backend.V == "s3" {
		_, toErr = s3Host(to.S3.V.Endpoint)
	} else {
		_, _, toErr = realPath(to.Dir.V)
	}
	if toErr != nil {
		return false, &placeError{newPlace, toErr}
	}
	return false, err
}

// IsPlace reports whether two storages are exactly the same place. It returns an error
// if it cannot tell.
func IsPlace(a, b StorageSettings) (bool, error) {
	if samePlaceAs(a, b) {
		return true, nil
	}
	same, err := SamePlace(a, b)
	if err != nil || !same {
		return false, err
	}
	if a.Backend.V == "s3" {
		return s3Root(a.S3.V.Prefix) == s3Root(b.S3.V.Prefix), nil
	}
	left, leftInfo, err := realPath(a.Dir.V)
	if err != nil {
		return false, err
	}
	right, rightInfo, err := realPath(b.Dir.V)
	if err != nil {
		return false, err
	}
	return left == right || leftInfo != nil && rightInfo != nil && os.SameFile(leftInfo, rightInfo), nil
}

// samePlaceAs compares two places by their names alone. It asks no disk, so it is for the
// places where a disk that does not answer must hold nothing up. It is false for a folder with
// two names: a storage too many on the list of those that are left does no harm.
func samePlaceAs(a, b StorageSettings) bool {
	if a.Backend.V != b.Backend.V {
		return false
	}
	if a.Backend.V == "s3" {
		left, leftErr := s3Host(a.S3.V.Endpoint)
		right, rightErr := s3Host(b.S3.V.Endpoint)
		return leftErr == nil && rightErr == nil && left == right && sameBucket(a, b)
	}
	left, leftErr := filepath.Abs(a.Dir.V)
	right, rightErr := filepath.Abs(b.Dir.V)
	return leftErr == nil && rightErr == nil && left == right
}

// sameBucket leaves out the address: one storage can have several.
func sameBucket(a, b StorageSettings) bool {
	return a.Backend.V == "s3" && b.Backend.V == "s3" && a.S3.V.Bucket == b.S3.V.Bucket && s3Root(a.S3.V.Prefix) == s3Root(b.S3.V.Prefix)
}

// inside reports whether the paths are the same or one contains the other.
func inside(a, b, separator string) bool {
	a, b = strings.TrimSuffix(a, separator)+separator, strings.TrimSuffix(b, separator)+separator
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// s3Root is where the recordings are in the bucket. Two prefixes in one bucket are
// different places unless one of these contains the other.
func s3Root(prefix string) string {
	return strings.TrimPrefix(strings.Trim(prefix, "/")+"/replay", "/")
}

// s3Host leaves out the scheme: http and https reach the same storage.
func s3Host(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Hostname() == "" {
		return "", errors.New("invalid replay S3 endpoint")
	}
	host, port := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), "."), parsed.Port()
	scheme := strings.ToLower(parsed.Scheme)
	if port == "" || port == "80" && scheme == "http" || port == "443" && scheme == "https" {
		return host, nil
	}
	return net.JoinHostPort(host, port), nil
}

// placeWait is how long a disk may take to resolve a path. The call to one that is away, such
// as a network disk without its server, never ends. Only HangPaths changes it.
var placeWait = 5 * time.Second

// A path that did not answer is asked again after placeRetry: the disk can be mounted anew while
// the old call still hangs. Each call that hangs costs one goroutine, so no more than
// hangingCalls of a path do at the same time.
const hangingCalls = 4

var placeRetry = 5 * time.Minute // only tests change it

type hangingPath struct {
	calls int
	until time.Time
}

var hangingPaths = struct {
	sync.Mutex
	paths map[string]*hangingPath
}{paths: map[string]*hangingPath{}}

// resolvePath is only changed by HangPaths.
var resolvePath = resolveExisting

// HangPaths is for tests. Until free is called, a look at a folder hangs if hangs says so, as
// that at a network disk without its server; the server waits for the given time.
func HangPaths(wait time.Duration, hangs func(absolute string) bool) (free func()) {
	freed, usual, usualWait := make(chan struct{}), resolvePath, placeWait
	placeWait = wait
	resolvePath = func(absolute string) (string, os.FileInfo, error) {
		if hangs(absolute) {
			<-freed
		}
		return usual(absolute)
	}
	return func() {
		close(freed)
		resolvePath, placeWait = usual, usualWait
	}
}

// realPath resolves the symlinks of the part of the path that exists. The info is nil
// if the folder does not exist yet.
func realPath(path string) (string, os.FileInfo, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve the replay folder: %w", err)
	}
	away := fmt.Errorf("resolve the replay folder: %w", context.DeadlineExceeded)
	hangingPaths.Lock()
	hanging := hangingPaths.paths[absolute]
	refused := hanging != nil && (hanging.calls >= hangingCalls || time.Now().Before(hanging.until))
	hangingPaths.Unlock()
	if refused {
		return "", nil, away
	}
	type answer struct {
		resolved string
		info     os.FileInfo
		err      error
	}
	var (
		answers = make(chan answer, 1)
		late    *hangingPath // under the lock of hangingPaths
		ended   bool
		resolve = resolvePath
	)
	go func() {
		resolved, info, err := resolve(absolute)
		hangingPaths.Lock()
		defer hangingPaths.Unlock()
		ended = true
		if late != nil {
			late.calls--
			late.until = time.Time{}
			if late.calls == 0 && hangingPaths.paths[absolute] == late {
				delete(hangingPaths.paths, absolute)
			}
		}
		answers <- answer{resolved, info, err}
	}()
	timer := time.NewTimer(placeWait)
	defer timer.Stop()
	select {
	case got := <-answers:
		return got.resolved, got.info, got.err
	case <-timer.C:
	}
	hangingPaths.Lock()
	defer hangingPaths.Unlock()
	if ended {
		got := <-answers
		return got.resolved, got.info, got.err
	}
	if late = hangingPaths.paths[absolute]; late == nil {
		late = &hangingPath{}
		hangingPaths.paths[absolute] = late
	}
	late.calls++
	late.until = time.Now().Add(placeRetry)
	return "", nil, away
}

func resolveExisting(absolute string) (string, os.FileInfo, error) {
	rest := ""
	for dir := absolute; ; dir = filepath.Dir(dir) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			info, err := os.Stat(resolved)
			if err != nil {
				return "", nil, fmt.Errorf("resolve the replay folder: %w", err)
			}
			if rest != "" {
				info = nil
			}
			return filepath.Join(resolved, rest), info, nil
		}
		// A link that exists but leads nowhere can lead to the other folder later.
		if _, linkErr := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) || !errors.Is(linkErr, fs.ErrNotExist) || dir == filepath.Dir(dir) {
			return "", nil, fmt.Errorf("resolve the replay folder: %w", err)
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
