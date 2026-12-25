// Package exportschedule runs scheduled site exports to S3-compatible storage.
package exportschedule

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/s3utils"

	"supermetry/internal/api"
	"supermetry/internal/safehttp"
	"supermetry/internal/shownerror"
)

// Destination is where exports are written.
type Destination struct {
	Endpoint    string // https://s3.eu-west-1.amazonaws.com, no path
	Region      string
	Bucket      string
	Prefix      string
	AccessKeyID string
	Secret      string
	PathStyle   bool
}

// ErrInvalidDestination marks a destination the caller must fix.
var ErrInvalidDestination = errors.New("invalid export destination")

// ValidateEndpoint checks the endpoint URL shape. Private and loopback
// addresses and plain HTTP are rejected unless allowPrivate (the operator
// opt-in SUPERMETRY_ALLOW_PRIVATE_EXPORT_ENDPOINTS) is set; the dialer
// enforces the same rule again for resolved addresses at connect time.
func ValidateEndpoint(raw string, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("%w: endpoint must be an http(s) URL", ErrInvalidDestination)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("%w: endpoint must be a bare scheme://host[:port]", ErrInvalidDestination)
	}
	if !allowPrivate {
		if u.Scheme != "https" {
			return nil, fmt.Errorf("%w: endpoint must use https", ErrInvalidDestination)
		}
		host := strings.ToLower(u.Hostname())
		if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") {
			return nil, fmt.Errorf("%w: private endpoints are not allowed on this instance", ErrInvalidDestination)
		}
		if ip, err := netip.ParseAddr(host); err == nil && safehttp.BlockedAddress(ip) {
			return nil, fmt.Errorf("%w: private endpoints are not allowed on this instance", ErrInvalidDestination)
		}
	}
	return u, nil
}

func (d Destination) validate(allowPrivate bool) (*url.URL, error) {
	u, err := ValidateEndpoint(d.Endpoint, allowPrivate)
	if err != nil {
		return nil, err
	}
	if d.Bucket == "" || d.AccessKeyID == "" || d.Secret == "" || d.Region == "" {
		return nil, fmt.Errorf("%w: region, bucket, access key id and secret are required", ErrInvalidDestination)
	}
	if err := s3utils.CheckValidBucketName(d.Bucket); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDestination, err)
	}
	return u, nil
}

// StorageError is a failed test of a destination, or a failed upload.
type StorageError struct{ Err error }

func (e *StorageError) Error() string { return e.Err.Error() }
func (e *StorageError) Unwrap() error { return e.Err }

// Answer is what the storage itself said, such as "Access Denied.", or "" if there was no answer.
// Other errors can name addresses of this network.
func (e *StorageError) Answer() string {
	var answer minio.ErrorResponse
	if !errors.As(e.Err, &answer) {
		return ""
	}
	// minio puts the body of any other page into Message, and a header can replace Code.
	if answer.XMLName.Local == "Error" {
		return strings.ToValidUTF8(truncate(answer.Error(), 500), "")
	}
	for _, code := range answersByStatus[answer.StatusCode] {
		if text := (minio.ErrorResponse{Code: code}).Error(); answer.Message == text {
			return text
		}
	}
	return fmt.Sprintf("the server answered with status %d", answer.StatusCode)
}

// answersByStatus are the codes whose texts minio uses for an answer that only has a status.
var answersByStatus = map[int][]string{
	http.StatusForbidden:          {minio.AccessDenied},
	http.StatusNotFound:           {minio.NoSuchBucket, minio.NoSuchKey},
	http.StatusConflict:           {minio.Conflict},
	http.StatusPreconditionFailed: {minio.PreconditionFailed},
}

// Unreachable is the text for people when a storage gave no answer.
const Unreachable = "the storage could not be reached; check the endpoint, the region and the bucket. Private addresses only work if the server allows them"

// shown is the text of err for the run history and the email about a failed export: what the
// storage or its settings say. Other errors, such as those of the database, are only for the log.
func shown(err error) string {
	var storage *StorageError
	switch {
	case errors.Is(err, ErrInvalidDestination), errors.Is(err, errUploadStalled), errors.Is(err, api.ErrAnonymousHistory):
		return err.Error()
	case errors.As(err, &storage):
		if answer := storage.Answer(); answer != "" {
			return answer
		}
		return Unreachable
	}
	return shownerror.Text
}

// ofDestination reports whether the storage or its settings are the cause of err.
func ofDestination(err error) bool {
	var storage *StorageError
	return errors.Is(err, ErrInvalidDestination) || errors.Is(err, errUploadStalled) || errors.As(err, &storage)
}

// S3 uploads exports. Its transport dials only through safehttp.GuardedDial.
type S3 struct {
	client   *minio.Client
	dest     Destination
	partSize uint64
	log      *slog.Logger
}

// S3Options tune a client; the zero value is production behaviour.
type S3Options struct {
	AllowPrivate bool
	Resolver     safehttp.Resolver
	PartSize     uint64      // default 16 MiB; minio enforces its own minimum of 5 MiB
	TLSConfig    *tls.Config // tests
}

const defaultPartSize = 16 << 20

// NewS3 builds a client for the destination.
func NewS3(dest Destination, opt S3Options) (*S3, error) {
	u, err := dest.validate(opt.AllowPrivate)
	if err != nil {
		return nil, err
	}
	resolver := opt.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           safehttp.GuardedDial(resolver, dialer.DialContext, opt.AllowPrivate),
		TLSClientConfig:       opt.TLSConfig,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		IdleConnTimeout:       30 * time.Second,
	}
	lookup := minio.BucketLookupAuto
	if dest.PathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(dest.AccessKeyID, dest.Secret, ""),
		Secure:       u.Scheme == "https",
		Region:       dest.Region,
		BucketLookup: lookup,
		Transport:    watchUploads{transport},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidDestination, err)
	}
	part := opt.PartSize
	if part == 0 {
		part = defaultPartSize
	}
	return &S3{client: client, dest: dest, partSize: part, log: slog.Default()}, nil
}

// Key returns the object key under the destination prefix.
func (s *S3) Key(name string) string {
	prefix := strings.Trim(s.dest.Prefix, "/")
	if prefix == "" {
		return name
	}
	return prefix + "/" + name
}

// Put streams r to the object. The size is unknown, so minio uploads in
// multipart parts of partSize (at most one part is buffered per upload
// thread, one here). An upload that ends early is aborted, so that the storage
// keeps none of its parts.
func (s *S3) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	var upload multipartUpload
	info, err := s.client.PutObject(context.WithValue(ctx, uploadKey{}, &upload), s.dest.Bucket, key, r, -1, minio.PutObjectOptions{
		ContentType: "application/zip", PartSize: s.partSize, NumThreads: 1,
	})
	if err != nil {
		// minio aborts a failed upload itself, but with ctx, which must not have ended.
		if ctx.Err() != nil && upload.id != "" {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
			defer cancel()
			upload.abortErr = minio.Core{Client: s.client}.AbortMultipartUpload(abortCtx, s.dest.Bucket, key, upload.id)
		}
		if upload.abortErr != nil && minio.ToErrorResponse(upload.abortErr).Code != minio.NoSuchUpload {
			s.log.Warn("could not abort an export upload; the storage may keep its parts", "bucket", s.dest.Bucket, "key", key, "error", upload.abortErr)
		}
		return 0, fmt.Errorf("upload %s: %w", key, err)
	}
	return info.Size, nil
}

// abortTimeout is short because a server stop waits for the abort.
const abortTimeout = 5 * time.Second

type uploadKey struct{}

// multipartUpload is what minio does not return about an upload.
type multipartUpload struct {
	id       string
	abortErr error // of the last try
}

// watchUploads fills in the *multipartUpload of the request's context.
type watchUploads struct{ http.RoundTripper }

func (t watchUploads) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.RoundTripper.RoundTrip(r)
	upload, wanted := r.Context().Value(uploadKey{}).(*multipartUpload)
	if !wanted {
		return response, err
	}
	if r.Method == http.MethodDelete && r.URL.Query().Has("uploadId") {
		upload.abortErr = err
		if err == nil && response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusNotFound {
			upload.abortErr = errors.New(response.Status)
		}
	}
	if err != nil || r.Method != http.MethodPost || !r.URL.Query().Has("uploads") || response.StatusCode != http.StatusOK {
		return response, err
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	_ = response.Body.Close()
	if err != nil {
		return nil, err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	var created struct {
		UploadID string `xml:"UploadId"`
	}
	if xml.Unmarshal(body, &created) == nil {
		upload.id = created.UploadID
	}
	return response, nil
}

// Check verifies credentials and bucket access by writing and deleting a tiny object.
func (s *S3) Check(ctx context.Context) error {
	key := s.Key(".supermetry-export-check")
	if _, err := s.client.PutObject(ctx, s.dest.Bucket, key, strings.NewReader("ok"), 2, minio.PutObjectOptions{}); err != nil {
		return fmt.Errorf("write test object: %w", err)
	}
	_ = s.client.RemoveObject(ctx, s.dest.Bucket, key, minio.RemoveObjectOptions{})
	return nil
}
