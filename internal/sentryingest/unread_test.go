package sentryingest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"testing"

	"supermetry/internal/appingest"
	"supermetry/internal/debugfile"
)

// brokenBlobs hands out no file, or only damaged ones.
type brokenBlobs struct {
	*memBlobs
	err error
}

func (b brokenBlobs) Open(context.Context, string) (io.ReadCloser, error) {
	if b.err != nil {
		return nil, b.err
	}
	return io.NopCloser(bytes.NewReader([]byte("damaged"))), nil
}

// A file that the storage does not hand out is not missing: uploading it again would not help.
// For one that is gone or damaged it does.
func TestOnlyARefusingStorageLeavesAnEventUnfinished(t *testing.T) {
	for _, platform := range []string{"javascript", "android", "native", "minidump"} {
		for _, tc := range []struct {
			name       string
			err        error
			unfinished bool
		}{
			{"refused", errors.New("connection refused"), true},
			{"gone", fs.ErrNotExist, false},
			{"damaged", nil, false},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				store, files, miss := newFakeArtifacts(), nativeDebugFiles{keys: map[string]string{}}, &missRecorder{}
				var ev appingest.Event
				var b appingest.Body
				switch platform {
				case "javascript":
					v := loadVite(t)
					store.addDebug(42, v.debugID, "key")
					ev, b = jsEvent(t, v, "https://shop.example.com/assets/app.js", "1.0.0", v.debugID)
				case "android":
					ev, b = fixtureEvent(t, "android/jvm-crash")
					files.keys["proguard|"+jvmMappingUUID] = "key"
				case "native":
					im := appingest.DebugImage{Type: "elf", DebugID: appBreakpadID, ImageAddr: 0x1000, ImageSize: 0x1000}
					ev, b = nativeEvent([]appingest.DebugImage{im}, false, appingest.Frame{InstructionAddr: "0x1100"})
					files.keys["elf|"+appBreakpadID] = "key"
				case "minidump":
					ev, b = dumpEvent(appDump())
					files.keys["breakpad|"+appBreakpadID] = "key"
				}
				s, _ := newSymb(t, store, newMemBlobs(), func(c *SymbolicatorConfig) {
					c.Resolvers = []Resolver{JSResolver(), JVMResolver(), MinidumpResolver(), NativeResolver()}
					c.DebugFiles, c.Misses = files, miss
					c.Disk = debugfile.NewDiskCache(t.TempDir(), 1<<20)
				})
				s.blobs = brokenBlobs{newMemBlobs(), tc.err}
				gev, gb := s.symbolicate(context.Background(), ev, b, nil)
				status := "missing"
				if tc.unfinished {
					status = ""
				}
				if gb.Unfinished != tc.unfinished || gev.Symbolication != status || gb.Symbolication != status {
					t.Errorf("unfinished %v, status %q", gb.Unfinished, gev.Symbolication)
				}
				if tc.unfinished && (len(gb.MissingDebug) != 0 || len(miss.seen) != 0) {
					t.Errorf("missing %v, reported %v", gb.MissingDebug, miss.seen)
				}
				if gev.Fingerprint != ev.Fingerprint && platform != "minidump" {
					t.Error("the event moved to another issue")
				}
			})
		}
	}
}
