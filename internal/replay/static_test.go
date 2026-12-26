package replay_test

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/replay"
)

func TestReplayJSReturnsEmbeddedBundleAndStableETag(t *testing.T) {
	t.Parallel()

	body, etag := replay.ReplayJS()
	if len(body) == 0 {
		t.Fatal("ReplayJS body is empty")
	}
	if !bytes.Contains(body, []byte("CompressionStream")) {
		t.Fatal("ReplayJS body does not contain the replay compression pipeline")
	}
	if len(etag) != 18 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		t.Fatalf("ReplayJS ETag = %q, want quoted 16-character digest", etag)
	}

	again, againETag := replay.ReplayJS()
	if !bytes.Equal(body, again) || etag != againETag {
		t.Fatal("ReplayJS returned unstable content or ETag")
	}
}

// Browsers keep the recorder for a day, under the address with this number.
const (
	recorderNumber = "3"
	recorderSum    = "6a498d344a64fa2b"
)

func TestAChangedRecorderHasANewNumber(t *testing.T) {
	t.Parallel()

	_, etag := replay.ReplayJS()
	if sum := strings.Trim(etag, `"`); sum != recorderSum {
		t.Errorf("the recorder has changed, and browsers would go on with the old one of their cache. "+
			"If the number %s is in a release, raise it in internal/tracker/tracker.replay.js, in its runtime test and here, "+
			"and run go generate ./internal/tracker. Then set recorderSum to %s", recorderNumber, sum)
	}
	for _, name := range []string{"tracker.replay.js", "tracker.replay.min.js", "tracker.full.min.js"} {
		source, err := os.ReadFile("../tracker/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(source, []byte(`"?`+recorderNumber+`"`)) {
			t.Errorf("%s does not load the recorder with the number %s", name, recorderNumber)
		}
	}
}

func TestReplayJSRouteIsGuardedByInstanceSwitch(t *testing.T) {
	t.Parallel()

	ui := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	tests := []struct {
		name        string
		enabled     bool
		wantStatus  int
		wantContent string
	}{
		{name: "disabled returns not found before SPA fallback", wantStatus: http.StatusNotFound, wantContent: "text/plain"},
		{name: "enabled serves javascript", enabled: true, wantStatus: http.StatusOK, wantContent: "application/javascript"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			router := api.NewRouter(api.Deps{Config: config.Config{Replay: config.ReplayEnv{Enabled: test.enabled}}, UI: ui})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/replay.js", nil))
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.Code, test.wantStatus)
			}
			if got := response.Header().Get("Content-Type"); !bytes.Contains([]byte(got), []byte(test.wantContent)) {
				t.Fatalf("Content-Type = %q, want it to contain %q", got, test.wantContent)
			}
		})
	}
}

// Every recorded page loads the recorder. A deliberate addition may raise the limit.
func TestReplayJSGzipSize(t *testing.T) {
	t.Parallel()

	body, _ := replay.ReplayJS()
	var compressed bytes.Buffer
	zw, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	const limit = 66 << 10
	t.Logf("recorder: %d raw / %d gzip bytes (limit %d)", len(body), compressed.Len(), limit)
	if got := compressed.Len(); got > limit {
		t.Fatalf("gzipped recorder = %d bytes, want at most %d bytes", got, limit)
	}
}
