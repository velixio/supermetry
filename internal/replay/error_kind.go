package replay

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"syscall"

	"github.com/minio/minio-go/v7"
)

var (
	errNotRegular = errors.New("replay blob is not a regular file")
	errBlobPath   = errors.New("invalid replay blob path")
)

// ErrorKind describes an error of a BlobStore for the log, without its text: that can
// have the path or the URL of the file, and so the ID of the visit.
func ErrorKind(err error) string {
	var (
		answer  minio.ErrorResponse
		number  syscall.Errno
		network net.Error
		content *json.SyntaxError
		listing *xml.SyntaxError
		path    *fs.PathError
	)
	var old *OldStorageError
	if errors.As(err, &old) {
		return old.Error()
	}
	if other := new(placeError); errors.As(err, &other) {
		return other.Error()
	}
	for _, known := range []error{errNotBegun, errNoMarker, errOldID, errUsedID, errUnstorable, errSourceCut, errNotReadBack, errObjectChanges, errNoConditions, ErrSamePlace, errLeftUnknown, errLeftKeys, errLeftBusy, errLeftOther, errLeftMarker, errLeftConfirm, errLeftHeld, errVanished, errUsedOther, errUsedLost} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	switch {
	case errors.Is(err, errStaleObject):
		return errStaleObject.Error()
	case errors.Is(err, errNoSize):
		return errNoSize.Error()
	case errors.Is(err, errNotRegular):
		return errNotRegular.Error()
	case errors.Is(err, errBlobPath):
		return errBlobPath.Error()
	case errors.Is(err, gzip.ErrHeader), errors.Is(err, gzip.ErrChecksum), errors.As(err, &content):
		return "the file is damaged"
	case errors.As(err, &answer) && answer.Code == "NoSuchBucket":
		return "the storage has no such bucket"
	case errors.As(err, &answer):
		return fmt.Sprintf("the storage answered with status %d", answer.StatusCode)
	case errors.Is(err, context.Canceled):
		return "stopped"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "the storage did not answer in time"
	case errors.As(err, &number):
		return number.Error() // such as "permission denied" or "connection refused"
	case errors.As(err, &listing):
		return "the answer of the storage is damaged"
	case errors.As(err, &path) && path.Err != nil && path.Err.Error() == "path escapes from parent": // of os.Root, which has no name for it
		return "a link leads out of the folder"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.As(err, &network), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection to the storage failed"
	}
	return "unknown error"
}

// Missing is whether the error of a BlobStore says that it does not have the file. After
// every other error it can still have it.
func Missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(unstorable(err), errUnstorable) || isS3Missing(err)
}

// kindError shows only the kind of an error, and still is that error for errors.Is.
type kindError struct{ err error }

func (e kindError) Error() string { return ErrorKind(e.err) }

func (e kindError) Unwrap() error { return e.err }

// KindError is the error with the text of ErrorKind.
func KindError(err error) error { return kindError{err} }
