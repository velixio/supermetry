package replay

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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
	if _, toErr := SamePlace(to, to); toErr != nil {
		return false, &placeError{newPlace, toErr}
	}
	return false, err
}

// IsPlace reports whether two storages are exactly the same place. It returns an error
// if it cannot tell.
func IsPlace(a, b StorageSettings) (bool, error) {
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

// realPath resolves the symlinks of the part of the path that exists. The info is nil
// if the folder does not exist yet.
func realPath(path string) (string, os.FileInfo, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", nil, fmt.Errorf("resolve the replay folder: %w", err)
	}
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
