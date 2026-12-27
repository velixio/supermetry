package sentryingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/debugfile"
	"supermetry/internal/proguard"
)

func storedJSON(t *testing.T, b appingest.Body) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPreviewStoredJVMCrash(t *testing.T) {
	ev, b := fixtureEvent(t, "android/jvm-crash")
	b.Exceptions[0].Module, b.Exceptions[0].Type = "a.b.c", "f"
	misses := &missRecorder{}
	s, col := jvmSymb(t, "another", misses)
	if !s.Submit(ev, b, nil) {
		t.Fatal("not queued")
	}
	row, stored := col.wait(t)
	raw := storedJSON(t, stored)
	before := bytes.Clone(raw)
	stats := s.cfg.Stats.Snapshot()
	files := s.cfg.DebugFiles.(fakeDebugFiles)
	p := NewPreviewer(files, s.blobs, s.cfg.Disk)
	if got := p.Resolve(t.Context(), b.SiteID, raw); got.Outcome != "missing" {
		t.Fatal(got.Outcome)
	}
	files.keys["proguard|"+jvmMappingUUID] = "difcache/proguard-index"
	got := p.Resolve(t.Context(), b.SiteID, raw)
	if got.Outcome != "resolved" || len(got.Exceptions) != 1 {
		t.Fatalf("preview: %s", got.Outcome)
	}
	ex := got.Exceptions[0]
	if ex.Module != "com.example.fixture" || ex.Type != "PaymentException" || len(ex.Frames) != 4 {
		t.Fatalf("exception: %+v", ex)
	}
	outer, inner := ex.Frames[0], ex.Frames[1]
	if outer.Module != "com.example.fixture.CheckoutActivity" || outer.Function != "validate" || outer.Lineno != 42 ||
		inner.Function != "checkAmount" || inner.Filename != "CheckoutActivity.kt" || inner.Lineno != 90 || !inner.InApp ||
		ex.Frames[2].Function != "run" || ex.Frames[3].Module != "android.os.Looper" {
		t.Fatalf("frames: %+v", ex.Frames)
	}
	if !reflect.DeepEqual(got, p.Resolve(t.Context(), b.SiteID, raw)) || !bytes.Equal(before, raw) ||
		row.Fingerprint != ev.Fingerprint || row.Symbolication != "missing" || len(misses.seen) != 1 || !maps.Equal(stats, s.cfg.Stats.Snapshot()) {
		t.Fatal("preview changed stored data or intake state")
	}
}

func previewBody() appingest.Body {
	return appingest.Body{
		Platform: "java", Symbolication: "missing",
		MissingDebug: []appingest.MissingDebug{{Kind: "proguard", DebugID: jvmMappingUUID}},
		Exceptions:   []appingest.Exception{{Frames: []appingest.Frame{{Module: "a", Function: "b", Lineno: 1}}}},
	}
}

func TestPreviewEligibility(t *testing.T) {
	p := NewPreviewer(fakeDebugFiles{}, newMemBlobs(), debugfile.NewDiskCache(t.TempDir(), 1<<20))
	for name, change := range map[string]func(*appingest.Body){
		"partial":    func(b *appingest.Body) { b.Symbolication = "partial" },
		"resolved":   func(b *appingest.Body) { b.Symbolication = "ok" },
		"unfinished": func(b *appingest.Body) { b.Unfinished = true },
		"javascript": func(b *appingest.Body) { b.Platform = "javascript" },
		"native":     func(b *appingest.Body) { b.Platform = "native" },
		"absent":     func(b *appingest.Body) { b.MissingDebug = nil },
		"invalid":    func(b *appingest.Body) { b.MissingDebug[0].DebugID = "invalid" },
		"wrong kind": func(b *appingest.Body) { b.MissingDebug[0].Kind = "elf" },
		"ambiguous": func(b *appingest.Body) {
			b.MissingDebug = append(b.MissingDebug, appingest.MissingDebug{Kind: "proguard", DebugID: "11111111-2222-3333-4444-555555555555"})
		},
		"native frame":  func(b *appingest.Body) { b.Exceptions[0].Frames[0].InstructionAddr = "0x123" },
		"mapped script": func(b *appingest.Body) { b.Exceptions[0].Frames[0].AbsPath = "app.min.js" },
		"no module":     func(b *appingest.Body) { b.Exceptions[0].Frames[0].Module = "" },
	} {
		b := previewBody()
		change(&b)
		if got := p.Resolve(t.Context(), 1, storedJSON(t, b)); got.Outcome != "ineligible" {
			t.Errorf("%s: %s", name, got.Outcome)
		}
	}
}

func TestPreviewLimits(t *testing.T) {
	files := onlyCache{"proguard|" + jvmMappingUUID: "absent"}
	blobs := newMemBlobs()
	blobs.files["broken"] = []byte("not an index")
	for key, n := range map[string]int{"small": 1, "expanded": maxPreviewFrames + 1} {
		var buf bytes.Buffer
		if err := proguard.BuildIndex(strings.NewReader("original.Class -> a:\n"+strings.Repeat("    1:2:void original():3:4 -> b\n", n)), &buf); err != nil {
			t.Fatal(err)
		}
		blobs.files[key] = buf.Bytes()
	}
	p := NewPreviewer(files, blobs, debugfile.NewDiskCache(t.TempDir(), 1<<20))
	check := func(key, want string, b appingest.Body) {
		t.Helper()
		files["proguard|"+jvmMappingUUID] = key
		if got := p.Resolve(t.Context(), 1, storedJSON(t, b)); got.Outcome != want || len(got.Exceptions) != 0 {
			t.Fatalf("%s: %s, want %s", key, got.Outcome, want)
		}
	}
	check("absent", "unavailable", previewBody())
	check("broken", "unavailable", previewBody())
	check("expanded", "too_large", previewBody())
	large := previewBody()
	large.Exceptions[0].Value = strings.Repeat("x", maxPreviewBytes)
	check("small", "too_large", large)
	many := previewBody()
	many.Exceptions[0].Frames = append(many.Exceptions[0].Frames, make([]appingest.Frame, maxJVMFrames)...)
	check("small", "too_large", many)
	p.rate = newSpikeGuard(1)
	check("absent", "unavailable", previewBody())
	check("absent", "busy", previewBody())
	if got := p.Resolve(t.Context(), 2, storedJSON(t, previewBody())); got.Outcome != "unavailable" {
		t.Fatal("another site was throttled")
	}
}

type blockedMapping struct{ entered chan time.Time }

func (f blockedMapping) CacheFor(ctx context.Context, _ int32, _, _ string) (string, bool, error) {
	deadline, _ := ctx.Deadline()
	f.entered <- deadline
	<-ctx.Done()
	return "", false, ctx.Err()
}

func TestPreviewConcurrencyAndDeadline(t *testing.T) {
	files := blockedMapping{make(chan time.Time, 2)}
	p := NewPreviewer(files, newMemBlobs(), debugfile.NewDiskCache(t.TempDir(), 1<<20))
	raw := storedJSON(t, previewBody())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan Preview, 2)
	for range 2 {
		go func() { done <- p.Resolve(ctx, 1, raw) }()
		select {
		case deadline := <-files.entered:
			if deadline.IsZero() || time.Until(deadline) > 3*time.Second {
				t.Fatal("lookup is missing its three-second deadline")
			}
		case <-time.After(time.Second):
			t.Fatal("lookup did not start")
		}
	}
	if got := p.Resolve(ctx, 2, raw); got.Outcome != "busy" {
		t.Fatal(got.Outcome)
	}
	cancel()
	for range 2 {
		if got := <-done; got.Outcome != "timeout" {
			t.Fatal(got.Outcome)
		}
	}
	limit := time.After(time.Second)
	for len(previewSlots) > 0 {
		select {
		case <-time.After(time.Millisecond):
		case <-limit:
			t.Fatal("slot leaked")
		}
	}
}

type panickingMapping struct{ DebugFileStore }

func (panickingMapping) CacheFor(context.Context, int32, string, string) (string, bool, error) {
	panic("broken mapping")
}

// A broken mapping must not end the server, and must give its place back.
func TestPreviewSurvivesAPanic(t *testing.T) {
	p := NewPreviewer(panickingMapping{}, newMemBlobs(), debugfile.NewDiskCache(t.TempDir(), 1<<20))
	for range cap(previewSlots) + 1 {
		if got := p.Resolve(t.Context(), 1, storedJSON(t, previewBody())); got.Outcome != "unavailable" {
			t.Fatalf("outcome %q", got.Outcome)
		}
	}
}

// slowBlobs opens only when released, and stops when its context ends, as S3 does.
type slowBlobs struct {
	*memBlobs
	entered, release chan struct{}
}

func (b slowBlobs) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	b.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-b.release:
		return b.memBlobs.Open(ctx, key)
	}
}

// Intake shares the disk cache. It must not wait for the download of a preview, and
// the file must be there for the next try when the reader has left.
func TestPreviewDownloadDoesNotHoldUpIntake(t *testing.T) {
	blobs := slowBlobs{newMemBlobs(), make(chan struct{}, 1), make(chan struct{})}
	blobs.files["mapping"] = []byte("index")
	p := NewPreviewer(onlyCache{"proguard|" + jvmMappingUUID: "mapping"}, blobs, debugfile.NewDiskCache(t.TempDir(), 1<<20))
	open := func(want string) {
		t.Helper()
		f, _, err := p.disk.Open(t.Context(), "mapping", func(context.Context) (io.ReadCloser, error) {
			return nil, errors.New("intake downloads by itself")
		})
		if err == nil {
			f.Close()
		}
		if got := fmt.Sprint(err); got != want {
			t.Fatalf("intake: %s, want %s", got, want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan Preview, 1)
	go func() { left <- p.Resolve(ctx, 1, storedJSON(t, previewBody())) }()
	<-blobs.entered
	open("intake downloads by itself") // does not join the preview
	cancel()
	if got := <-left; got.Outcome != "timeout" {
		t.Fatalf("outcome %q", got.Outcome)
	}
	close(blobs.release)
	for deadline := time.Now().Add(5 * time.Second); len(previewSlots) > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("slot leaked")
		}
	}
	open("<nil>")
}
