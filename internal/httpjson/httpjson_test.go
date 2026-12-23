package httpjson

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWrite(t *testing.T) {
	w := httptest.NewRecorder()
	if err := Write(w, http.StatusCreated, map[string]string{"name": "a<b"}); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusCreated || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != "{\"name\":\"a\\u003cb\"}\n" {
		t.Fatalf("answer %d %v %q", w.Code, w.Header(), w.Body)
	}
}

// The value that cannot be encoded comes last, after more bytes than any buffer
// of the encoder or the server holds.
func TestWriteKeepsTheAnswerOpenWhenTheValueCannotBeEncoded(t *testing.T) {
	rows := make([]any, 0, 200_001)
	for range 200_000 {
		rows = append(rows, map[string]any{"page": "/pricing", "visitors": 12})
	}
	for name, write := range map[string]func(http.ResponseWriter, int, any) error{"plain": Write, "indented": WriteIndented} {
		w := httptest.NewRecorder()
		var unsupported *json.UnsupportedValueError
		if err := write(w, http.StatusOK, append(rows, math.NaN())); !errors.As(err, &unsupported) {
			t.Fatalf("%s: error = %v", name, err)
		}
		if w.Body.Len() != 0 || len(w.Header()) != 0 {
			t.Fatalf("%s: %d bytes and headers %v were written", name, w.Body.Len(), w.Header())
		}
		w.WriteHeader(http.StatusInternalServerError)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%s: status %d was already sent", name, w.Code)
		}
	}
}

func TestWriteIndented(t *testing.T) {
	w := httptest.NewRecorder()
	if err := WriteIndented(w, http.StatusOK, map[string]int{"a": 1}); err != nil || w.Body.String() != "{\n  \"a\": 1\n}\n" {
		t.Fatalf("%v, body %q", err, w.Body)
	}
}

type goneClient struct{ *httptest.ResponseRecorder }

func (goneClient) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestWriteToAClientThatWentAwayIsNotAnError(t *testing.T) {
	if err := Write(goneClient{httptest.NewRecorder()}, http.StatusOK, "value"); err != nil {
		t.Fatal(err)
	}
}

// discard keeps nothing, so the benchmark shows what the answer itself costs.
type discard struct{ header http.Header }

func (d discard) Header() http.Header       { return d.header }
func (discard) WriteHeader(int)             {}
func (discard) Write(p []byte) (int, error) { return len(p), nil }

func BenchmarkWrite(b *testing.B) {
	rows := make([]map[string]any, 10_000)
	for i := range rows {
		rows[i] = map[string]any{"page": "/" + strings.Repeat("segment/", 6), "visitors": float64(i), "pageviews": float64(i * 2), "bounce_rate": 41.27}
	}
	b.Run("write", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = Write(discard{http.Header{}}, http.StatusOK, rows)
		}
	})
	b.Run("status first", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			w := discard{http.Header{}}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(rows)
		}
	})
	b.Run("second copy", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			encoded, _ := json.Marshal(rows)
			_, _ = discard{http.Header{}}.Write(encoded)
		}
	})
}
