package sentryingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/debugfile"
	"supermetry/internal/proguard"
	"supermetry/internal/replay"
)

const (
	previewsPerMinute = 10
	maxPreviewFrames  = 512
	maxPreviewBytes   = 256 << 10
	maxPreviewIndex   = 512 << 20
	previewDownload   = 30 * time.Second
)

var previewSlots = make(chan struct{}, 2)

type Preview struct {
	Outcome    string                `json:"outcome"`
	Exceptions []appingest.Exception `json:"exceptions,omitempty"`
}

type Previewer struct {
	files DebugFileStore
	blobs replay.BlobStore
	disk  *debugfile.DiskCache
	rate  *spikeGuard
}

func NewPreviewer(files DebugFileStore, blobs replay.BlobStore, disk *debugfile.DiskCache) *Previewer {
	return &Previewer{files, blobs, disk, newSpikeGuard(previewsPerMinute)}
}

func (p *Previewer) Resolve(ctx context.Context, siteID int32, body json.RawMessage) Preview {
	if p == nil || p.files == nil || p.disk == nil || p.blobs == nil {
		return Preview{Outcome: "unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return Preview{Outcome: "timeout"}
	}
	select {
	case previewSlots <- struct{}{}:
	default:
		return Preview{Outcome: "busy"}
	}
	// A download can outlive the request. Keep its slot until it stops.
	done := make(chan Preview, 1)
	go func() {
		result := Preview{Outcome: "unavailable"}
		defer func() {
			// Outside the request's own goroutine a panic would end the process.
			if r := recover(); r != nil {
				slog.Error("stack trace preview panicked", "site", siteID, "type", fmt.Sprintf("%T", r))
				result = Preview{Outcome: "unavailable"}
			}
			<-previewSlots
			done <- result
		}()
		result = p.resolve(ctx, siteID, body)
	}()
	select {
	case result := <-done:
		if ctx.Err() == nil {
			return result
		}
	case <-ctx.Done():
	}
	return Preview{Outcome: "timeout"}
}

func (p *Previewer) resolve(ctx context.Context, siteID int32, body json.RawMessage) Preview {
	var b appingest.Body
	if json.Unmarshal(body, &b) != nil || b.Symbolication != "missing" || b.Unfinished {
		return Preview{Outcome: "ineligible"}
	}
	// Android SDKs normally report "java" in the stored Sentry body.
	if (b.Platform != "java" && b.Platform != "android") || len(b.MissingDebug) != 1 || missingJVMFrames(&b) == 0 {
		return Preview{Outcome: "ineligible"}
	}
	m := b.MissingDebug[0]
	if m.Kind != "proguard" || len(m.DebugID) != 36 || debugfile.NormalizeDebugID(m.DebugID) != m.DebugID {
		return Preview{Outcome: "ineligible"}
	}
	frames := 0
	for _, ex := range b.Exceptions {
		frames += len(ex.Frames)
		if frames > maxJVMFrames {
			return Preview{Outcome: "too_large"}
		}
		for _, f := range ex.Frames {
			if f.InstructionAddr != "" || f.Trust != "" || f.AbsPath != "" {
				return Preview{Outcome: "ineligible"}
			}
		}
	}
	if !p.rate.take(siteID, 1, time.Now()) {
		return Preview{Outcome: "busy"}
	}
	// Bypass intake's negative lookup cache so a new upload is visible immediately.
	key, found, err := p.files.CacheFor(ctx, siteID, m.Kind, m.DebugID)
	if err != nil || ctx.Err() != nil {
		return Preview{Outcome: "unavailable"}
	}
	if !found {
		return Preview{Outcome: "missing"}
	}
	f, size, err := p.index(ctx, key)
	if err != nil {
		return Preview{Outcome: "unavailable"}
	}
	defer f.Close()
	if ctx.Err() != nil {
		return Preview{Outcome: "timeout"}
	}
	ix, err := proguard.OpenIndex(f, size)
	if err != nil {
		return Preview{Outcome: "unavailable"}
	}
	resolved, complete := applyJVM(ctx, &b, ix, maxPreviewFrames)
	if !complete {
		return Preview{Outcome: "too_large"}
	}
	if resolved == 0 {
		return Preview{Outcome: "unavailable"}
	}
	result := Preview{Outcome: "resolved", Exceptions: b.Exceptions}
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > maxPreviewBytes {
		return Preview{Outcome: "too_large"}
	}
	return result
}

// index opens the mapping index. Intake shares the disk cache and waits for a fill that
// somebody else started, so the slow part, the download, happens before the cache sees it.
// It goes on when the reader leaves, so that the next try finds the file.
func (p *Previewer) index(ctx context.Context, key string) (*os.File, int64, error) {
	if f, size, ok := p.disk.Cached(key); ok {
		return f, size, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), previewDownload)
	defer cancel()
	blob, err := p.blobs.Open(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	defer blob.Close()
	tmp, err := os.CreateTemp("", "supermetry-preview-*")
	if err != nil {
		return nil, 0, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := io.Copy(tmp, io.LimitReader(blob, maxPreviewIndex+1))
	if err != nil {
		return nil, 0, err
	}
	if size > maxPreviewIndex {
		return nil, 0, errors.New("mapping index is too large for a preview")
	}
	return p.disk.Open(ctx, key, func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(tmp, 0, size)), nil
	})
}
