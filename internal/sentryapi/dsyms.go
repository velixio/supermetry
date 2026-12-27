package sentryapi

import (
	"archive/zip"
	"context"
	"crypto/sha1" //nolint:gosec // the upload protocol identifies chunks and files by SHA-1
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"supermetry/internal/debugfile"
	"supermetry/internal/intakeshare"
)

const (
	maxMappingEntries = 64
	mappingWait       = 2 * time.Minute
	mappingHelp       = "expected a zip containing only ProGuard mappings named proguard/<uuid>.txt. For other debug files use sentry-cli debug-files upload"
)

type zipMapping struct {
	name string
	raw  *io.SectionReader
}

// mappingRelease answers sentry-cli 2.x when it names the app version of a mapping
// (--app-id, --version). Nothing is stored: events name their mapping by UUID.
func (h *Handler) mappingRelease(w http.ResponseWriter, r *http.Request, _ *call) {
	var body struct{}
	if readJSON(w, r, &body) {
		writeJSON(w, r, http.StatusCreated, struct{}{})
	}
}

// sentry-cli 2.x expects the finished objects in the upload response.
func (h *Handler) dsyms(w http.ResponseWriter, r *http.Request, c *call) {
	client := intakeshare.ClientOf(r, h.deps.TrustedProxies, strconv.FormatInt(c.orgID, 10))
	if !h.large.Wait(r.Context(), client, 1, largeBodyWait) {
		w.Header().Set("Retry-After", "10")
		writeDetail(w, http.StatusServiceUnavailable, "too many large requests, retry shortly")
		return
	}
	defer h.large.Give(client, 1)
	if h.deps.TempDir != "" {
		_ = os.MkdirAll(h.deps.TempDir, 0o700)
	}
	tmp, err := os.CreateTemp(h.deps.TempDir, "proguard-*")
	if err != nil {
		serverError(w, r, err)
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	mappings, err := h.readMappings(w, r, tmp)
	if err != nil {
		var path *os.PathError
		var large *http.MaxBytesError
		switch {
		case errors.As(err, &path):
			serverError(w, r, err)
		case errors.Is(err, errTooLarge), errors.As(err, &large):
			writeDetail(w, http.StatusRequestEntityTooLarge, "ProGuard archive or mapping exceeds the size limit")
		default:
			writeDetail(w, http.StatusBadRequest, mappingHelp)
		}
		return
	}
	// The answer waits for the conversion, which can take longer than the server's write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(mappingWait + 10*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), mappingWait)
	defer cancel()
	r = r.WithContext(ctx)
	out := make([]difInfo, 0, len(mappings))
	for _, m := range mappings {
		sum, e, err := h.mappingChunks(r.Context(), m)
		if err != nil {
			serverError(w, r, err)
			return
		}
		info := h.finishMapping(w, r, c, sum, e)
		if info == nil {
			return
		}
		out = append(out, *info)
	}
	writeJSON(w, r, http.StatusOK, out)
}

// Bound directory parsing before zip.NewReader has allocated all the entries.
// After that, bound the compressed bytes read even if entries overlap.
type zipBudget struct {
	io.ReaderAt
	left int64
}

func (b *zipBudget) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > b.left {
		return 0, errTooLarge
	}
	b.left -= int64(len(p))
	return b.ReaderAt.ReadAt(p, off)
}

func (h *Handler) readMappings(w http.ResponseWriter, r *http.Request, tmp *os.File) ([]zipMapping, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestSize+(1<<20))
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	part, err := reader.NextPart()
	if err != nil {
		return nil, err
	}
	if part.FormName() != "file" {
		return nil, zip.ErrFormat
	}
	size, err := io.Copy(tmp, io.LimitReader(part, maxRequestSize+1))
	if err != nil {
		return nil, err
	}
	if size > maxRequestSize {
		return nil, errTooLarge
	}
	if _, err := reader.NextPart(); err != io.EOF {
		return nil, zip.ErrFormat
	}

	// Append validated mappings after the archive, outside the zip reader's view.
	src := &zipBudget{io.NewSectionReader(tmp, 0, size), 1 << 20}
	z, err := zip.NewReader(src, size)
	if err != nil {
		return nil, err
	}
	if len(z.File) == 0 || len(z.File) > maxMappingEntries {
		return nil, zip.ErrFormat
	}
	src.left = size + (1 << 20)
	var out []zipMapping
	var total int64
	for _, f := range z.File {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		if len(f.Name) != len("proguard/")+36+len(".txt") || debugfile.ProguardID(f.Name) == "" || !f.Mode().IsRegular() || f.Flags&1 != 0 {
			return nil, zip.ErrFormat
		}
		limit := min(h.difMax(), maxFileSize-total)
		if f.UncompressedSize64 > uint64(limit) {
			return nil, errTooLarge
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		n, err := io.Copy(tmp, io.LimitReader(rc, limit+1))
		_ = rc.Close()
		if n > limit {
			return nil, errTooLarge
		}
		if err != nil {
			return nil, err
		}
		raw := io.NewSectionReader(tmp, size+total, n)
		// Detect trusts the UUID in a ProGuard name. Sniff the bytes without it.
		objs, err := debugfile.Detect(raw, n, "mapping.txt")
		if err != nil || len(objs) != 1 || objs[0].Kind != "proguard" {
			return nil, zip.ErrFormat
		}
		out = append(out, zipMapping{f.Name, raw})
		total += n
	}
	return out, nil
}

func (h *Handler) mappingChunks(ctx context.Context, m zipMapping) (string, difEntry, error) {
	e := difEntry{Name: m.name}
	sum := sha1.New() //nolint:gosec // see import
	for off := int64(0); off < m.raw.Size(); off += chunkSize {
		length := min(chunkSize, m.raw.Size()-off)
		chunk := io.NewSectionReader(m.raw, off, length)
		hash := sha1.New() //nolint:gosec // see import
		if _, err := io.CopyN(io.MultiWriter(sum, hash), chunk, length); err != nil {
			return "", e, err
		}
		key := hex.EncodeToString(hash.Sum(nil))
		if _, err := h.deps.Blobs.PutIfAbsent(ctx, chunkKey(key), io.NewSectionReader(m.raw, off, length)); err != nil {
			return "", e, err
		}
		e.Chunks = append(e.Chunks, key)
	}
	return hex.EncodeToString(sum.Sum(nil)), e, nil
}

func (h *Handler) finishMapping(w http.ResponseWriter, r *http.Request, c *call, sum string, e difEntry) *difInfo {
	ctx := r.Context()
	delay := 10 * time.Millisecond
	for {
		resp, status := h.assembleDIF(w, r, c, c.site, sum, e)
		if status != 0 {
			writeDIFError(w, status)
			return nil
		}
		switch resp.State {
		case "ok":
			if resp.Dif != nil {
				return resp.Dif
			}
			writeDetail(w, http.StatusInternalServerError, "internal error")
			return nil
		case "error":
			detail := mappingHelp
			if resp.Detail != nil {
				detail = *resp.Detail
			}
			writeDetail(w, http.StatusBadRequest, detail)
			return nil
		case "created", "assembling":
			select {
			case <-time.After(delay):
				delay = min(delay*2, time.Second)
				continue
			case <-ctx.Done():
			}
		}
		w.Header().Set("Retry-After", "30")
		writeDetail(w, http.StatusServiceUnavailable, "debug file assembly incomplete, retry shortly")
		return nil
	}
}
