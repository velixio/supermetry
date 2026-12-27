package replay

import (
	"compress/gzip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/minio/minio-go/v7"
)

func TestErrorKindHasOnlyTheKindOfTheError(t *testing.T) {
	const file = "replay/7/2026-10-08/100.gz"
	address := "https://s3.example.test/replays/" + file
	inURL := func(err error) error { return &url.Error{Op: "Head", URL: address, Err: err} }
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"file":               {&fs.PathError{Op: "unlinkat", Path: file, Err: syscall.EACCES}, syscall.EACCES.Error()},
		"answer":             {minio.ErrorResponse{StatusCode: 403, Code: "AccessDenied", Key: file, Message: file}, "the storage answered with status 403"},
		"connection refused": {inURL(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}), syscall.ECONNREFUSED.Error()},
		"URL twice":          {inURL(fmt.Errorf("connection closed by foreign host %s: %w", address, io.EOF)), "the connection to the storage failed"},
		"URL as text":        {inURL(errors.New("connection closed by foreign host " + address)), "the connection to the storage failed"},
		"unknown host":       {inURL(&net.DNSError{Err: "no such host", Name: "s3.example.test"}), "the connection to the storage failed"},
		"time":               {inURL(context.DeadlineExceeded), "the storage did not answer in time"},
		"stopped":            {inURL(context.Canceled), "stopped"},
		"not a file":         {errNotRegular, "replay blob is not a regular file"},
		"a link":             {&fs.PathError{Op: "openat", Path: file, Err: errors.New("path escapes from parent")}, "a link leads out of the folder"},
		"a listing":          {&xml.SyntaxError{Msg: file}, "the answer of the storage is damaged"},
		"damaged":            {gzip.ErrHeader, "the file is damaged"},
		"path":               {errBlobPath, "invalid replay blob path"},
		"old storage":        {&OldStorageError{cause: &fs.PathError{Op: "unlinkat", Path: file, Err: syscall.EACCES}}, OldStorageFailure + ": " + syscall.EACCES.Error() + " (" + oldStorageWayOut + ")"},
		"no marker":          {&OldStorageError{cause: errNoMarker}, OldStorageFailure + ": " + errNoMarker.Error() + " (" + oldStorageWayOut + ")"},
		"other":              {errors.New(file), "unknown error"},
	} {
		if got := ErrorKind(fmt.Errorf("stat replay S3 object: %w", test.err)); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
	cause := &fs.PathError{Op: "unlinkat", Path: file, Err: syscall.EACCES}
	if err := fmt.Errorf("delete: %w", kindError{cause}); err.Error() != "delete: "+syscall.EACCES.Error() || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("%q, want only the kind, and the same error", err)
	}
}

// errorIn fails if the error is missing or names the visit.
func errorIn(t *testing.T, name string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: no error", name)
	} else if text := err.Error(); text != want || strings.Contains(text, "123456789") {
		t.Errorf("%s: %q, want %q", name, text, want)
	}
}

func TestDiskErrorsOfAFolderDoNotNameTheVisit(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may enter every folder")
	}
	ctx := context.Background()
	dir := t.TempDir()
	store, err := NewDiskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(ctx, "replay/7/2026-10-08/123456789.gz", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	day := filepath.Join(dir, "replay/7/2026-10-08")
	t.Cleanup(func() { _ = os.Chmod(day, 0o700) })
	visit := func(BlobInfo) error { return nil }
	for name, mode := range map[string]os.FileMode{"no right to enter": 0o600, "no right at all": 0} {
		if err := os.Chmod(day, mode); err != nil {
			t.Fatal(err)
		}
		errorIn(t, name+", walk", store.Walk(ctx, "replay/7", visit), "walk replay blobs: permission denied")
		_, err := store.DeletePrefix(ctx, "replay/7")
		errorIn(t, name+", delete", err, "measure replay blob prefix: permission denied")
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: %v is no longer the same error", name, err)
		}
	}
	// The folder can be read, but nothing in it can be deleted.
	if err := os.Chmod(day, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err = store.DeletePrefix(ctx, "replay/7")
	errorIn(t, "no right to delete", err, "delete replay blob prefix: permission denied")
	own := errors.New("enough 1")
	if err := store.Walk(ctx, "replay/7", func(BlobInfo) error { return own }); !errors.Is(err, own) || err.Error() != "walk replay blobs: enough 1" {
		t.Errorf("error of the visit function = %v", err)
	}
}

func TestS3ErrorsOfAPrefixDoNotNameTheVisit(t *testing.T) {
	const key = "replay/7/2026-10-08/123456789.gz"
	listing := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && listing {
			_, _ = io.WriteString(w, `<ListBucketResult><Name>replays</Name><IsTruncated>false</IsTruncated><Contents><Key>`+key+`</Key><Size>1</Size><LastModified>2026-10-08T10:00:00Z</LastModified></Contents></ListBucketResult>`)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer server.Close()
	store, err := NewS3Store(S3Settings{Endpoint: server.URL, Bucket: "replays", Region: "us-east-1", AccessKey: "a", SecretKey: "b"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, err = store.DeletePrefix(ctx, "replay/7/2026-10-08")
	errorIn(t, "delete", err, "delete replay S3 object: the connection to the storage failed")
	own := errors.New("enough 1")
	if err := store.Walk(ctx, "replay/7", func(BlobInfo) error { return own }); err != own {
		t.Errorf("error of the visit function = %v", err)
	}
	listing = false
	_, err = store.DeletePrefix(ctx, "replay/7/2026-10-08")
	errorIn(t, "list to delete", err, "list replay S3 objects: the connection to the storage failed")
	errorIn(t, "walk", store.Walk(ctx, "replay/7/2026-10-08", func(BlobInfo) error { return nil }), "walk replay S3 objects: the connection to the storage failed")

	// A spill whose folder cannot be entered.
	if os.Geteuid() == 0 {
		return
	}
	if _, err := store.Append(ctx, key, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store.spills.dir, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(store.spills.dir, 0o700) //nolint:errcheck
	errorIn(t, "walk, spill", store.Walk(ctx, "replay/7", func(BlobInfo) error { return nil }), "stat replay spill: "+waitingPlace+": permission denied")
	_, err = store.DeletePrefix(ctx, "replay/7")
	errorIn(t, "delete, spill", err, "stat replay spill: "+waitingPlace+": permission denied")
	_, err = store.Delete(ctx, key)
	errorIn(t, "delete one, spill", err, "stat replay spill: "+waitingPlace+": permission denied")
	_, err = ioFileWithSize(filepath.Join(store.spills.dir, "123456789"))
	errorIn(t, "open, spill", err, "open replay spill: "+waitingPlace+": permission denied")
}

// Only the storage can say that it does not have a file. One that is away does not.
func TestMissing(t *testing.T) {
	const key = "replay/7/2026-10-08/123456789.gz"
	status := http.StatusNotFound
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer server.Close()
	s3, err := NewS3Store(S3Settings{Endpoint: server.URL, Bucket: "replays", Region: "us-east-1", AccessKey: "a", SecretKey: "b"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "recordings")
	disk, err := NewDiskStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, store BlobStore, want bool) {
		t.Helper()
		if _, err := store.Open(t.Context(), key); err == nil || Missing(err) != want {
			t.Errorf("%s: missing = %t for %v, want %t", name, !want, err, want)
		}
	}
	check("S3 without the file", s3, true)
	status = http.StatusForbidden
	check("S3 that refuses", s3, false)
	check("folder without the file", disk, true)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	check("no folder", disk, false)
}
