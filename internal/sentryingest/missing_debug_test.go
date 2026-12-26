package sentryingest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/debugfile"
)

// failNative attempts every frame and resolves none, as a native resolver does
// when no uploaded file covers the images.
type failNative struct{ partial bool }

func (failNative) Wants(appingest.Body) bool { return true }

func (f failNative) Resolve(_ context.Context, _ appingest.Event, b *appingest.Body, _ *Symbolicator) (int, int) {
	if f.partial {
		return 2, 1
	}
	return 1, 0
}

type onlyCache map[string]string

func (c onlyCache) CacheFor(_ context.Context, _ int32, kind, id string) (string, bool, error) {
	k, ok := c[kind+"|"+id]
	return k, ok, nil
}

func TestSymbolicationMissingNamesTheImagesTheFramesNeed(t *testing.T) {
	const have = "de7fada3-56f7-3ce7-b81e-0b6e964459c1"
	const lack = "7a3c9e10-55b2-4b8e-8a53-2f0c8d4e9a01"
	const sys = "11111111-2222-3333-4444-555555555555"
	const unused = "99999999-2222-3333-4444-555555555555"
	build := func() (appingest.Event, appingest.Body) {
		ev, body := fixtureEvent(t, "cocoa/crash")
		body.DebugImages = []appingest.DebugImage{
			{Type: "macho", DebugID: have, CodeFile: "/private/var/containers/Bundle/Application/X/App.app/App", ImageAddr: 0x1000, ImageSize: 0x1000, Arch: "arm64"},
			{Type: "macho", DebugID: lack, CodeFile: "/private/var/containers/Bundle/Application/X/App.app/Frameworks/Fix.framework/Fix", ImageAddr: 0x10000, ImageSize: 0x1000, Arch: "arm64"},
			{Type: "macho", DebugID: sys, CodeFile: "/System/Library/Frameworks/UIKit.framework/UIKit", ImageAddr: 0x20000, ImageSize: 0x1000},
			{Type: "macho", DebugID: unused, CodeFile: "/private/var/containers/Bundle/Application/X/App.app/Frameworks/Idle.framework/Idle", ImageAddr: 0x30000, ImageSize: 0x1000},
			{Type: "proguard", UUID: "6A1B8C0E-3D5F-3E2A-9B47-0C1D2E3F4A5B"},
		}
		body.Exceptions[0].Frames = []appingest.Frame{
			{InstructionAddr: "0x1100"}, {InstructionAddr: "0x10200"}, {InstructionAddr: "0x20010"},
		}
		return ev, body
	}
	run := func(r Resolver, store DebugFileStore) (appingest.Event, appingest.Body) {
		s, col := newSymb(t, newFakeArtifacts(), newMemBlobs(), func(c *SymbolicatorConfig) {
			c.Resolvers = []Resolver{r}
			c.DebugFiles = store
		})
		ev, body := build()
		if !s.Submit(ev, body, nil) {
			t.Fatal("not queued")
		}
		return col.wait(t)
	}

	// Nothing resolved: only images that hold a frame, no system image, no
	// image the stack never touches, and the ProGuard mapping of the event.
	ev, body := run(failNative{}, onlyCache{"macho|" + have: "k"})
	if ev.Symbolication != "missing" || body.Symbolication != "missing" {
		t.Fatalf("status = %q", ev.Symbolication)
	}
	want := []appingest.MissingDebug{
		{Kind: "macho", DebugID: lack, CodeFile: "Fix", Arch: "arm64"},
		{Kind: "proguard", DebugID: "6a1b8c0e-3d5f-3e2a-9b47-0c1d2e3f4a5b"},
	}
	if len(body.MissingDebug) != len(want) || body.MissingDebug[0] != want[0] || body.MissingDebug[1] != want[1] {
		t.Fatalf("missing = %+v, want %+v", body.MissingDebug, want)
	}

	// Review focus 4: a mapping uploaded for another UUID does not cover this one.
	_, body = run(failNative{}, onlyCache{"proguard|0e8c1b6a-3d5f-3e2a-9b47-0c1d2e3f4a5b": "k", "macho|" + have: "k", "macho|" + lack: "k"})
	if len(body.MissingDebug) != 1 || body.MissingDebug[0].Kind != "proguard" || body.MissingDebug[0].DebugID != "6a1b8c0e-3d5f-3e2a-9b47-0c1d2e3f4a5b" {
		t.Fatalf("missing = %+v", body.MissingDebug)
	}

	// Partly resolved events carry the list too; fully resolved ones do not.
	ev, body = run(failNative{partial: true}, onlyCache{"macho|" + have: "k"})
	if ev.Symbolication != "partial" || len(body.MissingDebug) != 2 {
		t.Fatalf("partial = %q %+v", ev.Symbolication, body.MissingDebug)
	}
	ev, body = run(fakeNative{}, onlyCache{})
	if ev.Symbolication != "ok" || len(body.MissingDebug) != 0 {
		t.Fatalf("ok = %q %+v", ev.Symbolication, body.MissingDebug)
	}
}

// silentCache never gives an answer, like a database that has gone silent.
type silentCache struct{}

func (silentCache) CacheFor(ctx context.Context, _ int32, _, _ string) (string, bool, error) {
	<-ctx.Done()
	return "", false, ctx.Err()
}

// failingCache cannot reach the database.
type failingCache struct{}

func (failingCache) CacheFor(context.Context, int32, string, string) (string, bool, error) {
	return "", false, errors.New("no connection")
}

// An event whose lookups have no answer does not say that debug files are missing: they may be there.
func TestALookupWithoutAnAnswerNamesNoMissingFiles(t *testing.T) {
	native := appingest.DebugImage{Type: "elf", DebugID: "7a3c9e10-55b2-4b8e-8a53-2f0c8d4e9a01", CodeFile: "/data/app/libfix.so", ImageAddr: 0x1000, ImageSize: 0x1000}
	mapping := appingest.DebugImage{Type: "proguard", UUID: "6A1B8C0E-3D5F-3E2A-9B47-0C1D2E3F4A5B"}
	for name, test := range map[string]struct {
		resolver Resolver
	}{
		"native code":          {NativeResolver()},
		"obfuscated code":      {JVMResolver()},
		"while it lists them":  {failNative{}},
		"partly resolved code": {failNative{partial: true}},
	} {
		for reason, files := range map[string]DebugFileStore{"cut off": silentCache{}, "failed": failingCache{}} {
			t.Run(name+", "+reason, func(t *testing.T) {
				t.Parallel()
				miss := &nativeMissRecorder{}
				s, col := newSymb(t, newFakeArtifacts(), newMemBlobs(), func(c *SymbolicatorConfig) {
					c.Resolvers, c.DebugFiles, c.Misses = []Resolver{test.resolver}, files, miss
				})
				ev, body := nativeEvent([]appingest.DebugImage{native, mapping}, false, appingest.Frame{InstructionAddr: "0x1100", Module: "a.b", Function: "c"})
				if !s.Submit(ev, body, nil) {
					t.Fatal("not queued")
				}
				s.CloseWithin(50 * time.Millisecond)
				ev, body = col.wait(t)
				if !body.Unfinished || len(body.MissingDebug) != 0 || len(miss.seen) != 0 {
					t.Errorf("unfinished %v, missing %+v, reported %+v", body.Unfinished, body.MissingDebug, miss.seen)
				}
				// "missing" and "partial" would count it among the errors that lack files.
				if ev.Symbolication != "" || body.Symbolication != "" {
					t.Errorf("status %q and %q, want none", ev.Symbolication, body.Symbolication)
				}
				if stored, err := json.Marshal(body); err != nil || !strings.Contains(string(stored), `"unfinished":true`) {
					t.Errorf("the stored event does not say it: %s, %v", stored, err)
				}
			})
		}
	}
}

// The same for a crash dump, whose stack is stored although no file was looked at.
func TestACrashDumpWithoutAnAnswerNamesNoMissingFiles(t *testing.T) {
	s, col, miss := dumpSymbolicator(t, true, func(c *SymbolicatorConfig) { c.DebugFiles = failingCache{} })
	ev, body := dumpEvent(appDump())
	if !s.Submit(ev, body, nil) {
		t.Fatal("not queued")
	}
	ev, body = col.wait(t)
	if ev.Symbolication != "" || body.Symbolication != "" || !body.Unfinished || len(body.MissingDebug) != 0 || len(miss.seen) != 0 {
		t.Errorf("status %q and %q, unfinished %v, missing %+v, reported %+v", ev.Symbolication, body.Symbolication, body.Unfinished, body.MissingDebug, miss.seen)
	}
	if len(body.Exceptions) != 1 || len(body.Exceptions[0].Frames) == 0 || ev.Title == "" {
		t.Errorf("the crash lost its stack or title: %+v, title %q", body.Exceptions, ev.Title)
	}
}

// oneMap knows the source maps, but has no answer for one script.
type oneMap struct {
	*fakeArtifacts
	unknown string
}

func (o oneMap) MapByURL(ctx context.Context, site int32, release, dist, url string) (string, bool, error) {
	if strings.HasSuffix(url, o.unknown) {
		return "", false, errors.New("no connection")
	}
	return o.fakeArtifacts.MapByURL(ctx, site, release, dist, url)
}

// And for JavaScript of which one script was resolved and the other could not be looked up.
func TestAPartlyResolvedScriptErrorWithoutAnAnswerIsUnfinished(t *testing.T) {
	v := loadVite(t)
	for name, test := range map[string]struct {
		unknown, status string
	}{
		"no answer": {"/other.js", ""},
		"no map":    {"/none.js", "partial"},
	} {
		t.Run(name, func(t *testing.T) {
			known, blobs := newFakeArtifacts(), newMemBlobs()
			known.addDebug(42, v.debugID, "map")
			blobs.files["map"] = v.mapBytes
			s, col := newSymb(t, oneMap{known, test.unknown}, blobs)
			ev, body := jsEvent(t, v, "https://shop.example.com/assets/app.js", "1.0.0", v.debugID)
			frames := &body.Exceptions[0].Frames
			*frames = append([]appingest.Frame{{AbsURL: "https://shop.example.com/assets/other.js", Lineno: 1, Colno: 5, Function: "x"}}, *frames...)
			if !s.Submit(ev, body, nil) {
				t.Fatal("not queued")
			}
			ev, body = col.wait(t)
			if ev.Symbolication != test.status || body.Symbolication != test.status || body.Unfinished != (test.status == "") {
				t.Errorf("status %q and %q, unfinished %v", ev.Symbolication, body.Symbolication, body.Unfinished)
			}
			if topFrame(body).ContextLine == "" {
				t.Error("the frame with a source map is not resolved")
			}
		})
	}
}

func TestUnreadableSymbolsAreUnfinished(t *testing.T) {
	for _, name := range []string{"mapping", "broken mapping", "native", "broken native", "source map", "dump"} {
		t.Run(name, func(t *testing.T) {
			store, blobs := newFakeArtifacts(), newMemBlobs()
			if strings.HasPrefix(name, "broken") {
				blobs.files["key"] = []byte("broken")
			}
			miss := &missRecorder{}
			files := onlyCache{}
			s, _ := newSymb(t, store, blobs, func(c *SymbolicatorConfig) {
				c.Resolvers = []Resolver{JSResolver(), JVMResolver(), MinidumpResolver(), NativeResolver()}
				c.DebugFiles, c.Misses = files, miss
				c.Disk = debugfile.NewDiskCache(t.TempDir(), 1<<20)
			})
			var ev appingest.Event
			var b appingest.Body
			switch name {
			case "mapping", "broken mapping":
				ev, b = fixtureEvent(t, "android/jvm-crash")
				files["proguard|"+jvmMappingUUID] = "key"
			case "native", "broken native":
				im := appingest.DebugImage{Type: "elf", DebugID: jvmMappingUUID, ImageAddr: 0x1000, ImageSize: 0x1000}
				ev, b = nativeEvent([]appingest.DebugImage{im}, false, appingest.Frame{InstructionAddr: "0x1100"})
				files["elf|"+im.DebugID] = "key"
			case "source map":
				v := loadVite(t)
				store.addDebug(42, v.debugID, "key")
				ev, b = jsEvent(t, v, "https://shop.example.com/assets/app.js", "1.0.0", v.debugID)
			case "dump":
				ev, b = dumpEvent(appDump())
				files["breakpad|"+appBreakpadID] = "key"
			}
			ev, b = s.symbolicate(context.Background(), ev, b, nil)
			if !b.Unfinished || ev.Symbolication != "" || b.Symbolication != "" || len(b.MissingDebug) != 0 || len(miss.seen) != 0 || s.Stats().Snapshot()["symbolication_error"] == 0 {
				t.Errorf("unfinished %v, status %q/%q, missing %v, reported %v, stats %v", b.Unfinished, ev.Symbolication, b.Symbolication, b.MissingDebug, miss.seen, s.Stats().Snapshot())
			}
		})
	}
}

func TestNativeMissAfterUnreadableImage(t *testing.T) {
	first := appingest.DebugImage{Type: "elf", DebugID: jvmMappingUUID, ImageAddr: 0x1000, ImageSize: 0x1000}
	second := appingest.DebugImage{Type: "elf", DebugID: appBreakpadID, ImageAddr: 0x2000, ImageSize: 0x1000}
	s, _, miss := nativeSymbolicator(t)
	s.cfg.DebugFiles = onlyCache{"elf|" + first.DebugID: "unavailable"}
	ev, b := nativeEvent([]appingest.DebugImage{first, second}, false, appingest.Frame{InstructionAddr: "0x1100"}, appingest.Frame{InstructionAddr: "0x2100"})
	ev, b = s.symbolicate(context.Background(), ev, b, nil)
	if !b.Unfinished || ev.Symbolication != "" || len(miss.seen) != 1 || miss.seen[0] != second {
		t.Errorf("unfinished %v, status %q, reported %v", b.Unfinished, ev.Symbolication, miss.seen)
	}
}
