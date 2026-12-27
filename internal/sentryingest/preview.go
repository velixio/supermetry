package sentryingest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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
	// A shared disk cache fill can outlive the request. Keep its slot until it stops.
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
	// Intake can wait for the same cache fill, so a reader who leaves must not stop it.
	fill, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*symbolicateTimeout)
	defer stop()
	f, size, err := p.disk.Open(fill, key, func(ctx context.Context) (io.ReadCloser, error) { return p.blobs.Open(ctx, key) })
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
