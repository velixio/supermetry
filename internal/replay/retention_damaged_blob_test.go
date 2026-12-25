package replay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func cssExists(t *testing.T, store BlobStore, hash string) bool {
	t.Helper()
	reader, err := store.Open(context.Background(), CSSKey(1, hash))
	if err != nil {
		return false
	}
	_ = reader.Close()
	return true
}

// A recording whose tail is damaged (zero padding after an unclean stop, or a
// cut-off last chunk) must not stop CSS garbage collection. Playback already
// reads such a file up to the first unreadable chunk; retention reads it the
// same way, so the CSS referenced by the readable part is kept and unreferenced
// CSS is still collected.
func TestGarbageCollectCSSToleratesDamagedRecordingTail(t *testing.T) {
	kept := strings.Repeat("a", 64)
	unreferenced := strings.Repeat("b", 64)
	good := gzipMember(t, `{"type":2,"data":{"node":{"_cssRef":"`+kept+`"}}}`+"\n")
	cut := gzipMember(t, `{"type":3,"data":{"node":{"_cssRef":"`+strings.Repeat("c", 64)+`"}}}`+"\n")

	cases := []struct {
		name string
		body []byte
	}{
		{"zero padding after valid chunks", append(append([]byte{}, good...), make([]byte, 938)...)},
		{"garbage after valid chunks", append(append([]byte{}, good...), []byte("not gzip at all")...)},
		{"last chunk cut off", append(append([]byte{}, good...), cut[:len(cut)/2]...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := NewDiskStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			for _, hash := range []string{kept, unreferenced} {
				if _, err := store.PutIfAbsent(ctx, CSSKey(1, hash), bytes.NewBufferString("body{}")); err != nil {
					t.Fatal(err)
				}
			}
			key := SessionKey(1, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), 4688299951020359180)
			if _, err := store.PutIfAbsent(ctx, key, bytes.NewReader(tc.body)); err != nil {
				t.Fatal(err)
			}
			rows := []retainedReplay{{sessionID: 4688299951020359180, blobKey: key}}
			if err := garbageCollectCSS(ctx, store, 1, rows, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("garbageCollectCSS with a damaged recording tail: %v", err)
			}
			if !cssExists(t, store, kept) {
				t.Fatal("CSS referenced by the readable part of the recording was deleted")
			}
			if cssExists(t, store, unreferenced) {
				t.Fatal("unreferenced CSS was not collected")
			}
		})
	}
}

// A recording that cannot be read at all (not gzip from the first byte) is
// still tolerated: it references nothing readable, and playback shows nothing.
func TestGarbageCollectCSSToleratesUnreadableRecording(t *testing.T) {
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hash := strings.Repeat("d", 64)
	if _, err := store.PutIfAbsent(ctx, CSSKey(1, hash), bytes.NewBufferString("body{}")); err != nil {
		t.Fatal(err)
	}
	key := SessionKey(1, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), 7)
	if _, err := store.PutIfAbsent(ctx, key, bytes.NewReader(make([]byte, 64))); err != nil {
		t.Fatal(err)
	}
	rows := []retainedReplay{{sessionID: 7, blobKey: key}}
	if err := garbageCollectCSS(ctx, store, 1, rows, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("garbageCollectCSS with an unreadable recording: %v", err)
	}
}

// failingStore fails after the first bytes of the recording key.
type failingStore struct {
	BlobStore
	key string
	err error
}

func (s failingStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	file, err := s.BlobStore.Open(ctx, key)
	if err != nil || key != s.key || s.err == nil {
		return file, err
	}
	defer file.Close()
	first := make([]byte, 40)
	n, _ := io.ReadFull(file, first)
	return io.NopCloser(io.MultiReader(bytes.NewReader(first[:n]), iotest.ErrReader(s.err))), nil
}

// When the storage fails while a recording is read, nobody knows which style sheets it uses.
func TestGarbageCollectCSSStopsWhenTheStorageFails(t *testing.T) {
	disk, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	used, unused := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, hash := range []string{used, unused} {
		if _, err := disk.PutIfAbsent(ctx, CSSKey(1, hash), strings.NewReader("body{}")); err != nil {
			t.Fatal(err)
		}
	}
	key := SessionKey(1, time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC), 5)
	body := append(gzipMember(t, `{"type":4}`+"\n"), gzipMember(t, `{"type":2,"data":{"node":{"_cssRef":"`+used+`"}}}`+"\n")...)
	if _, err := disk.PutIfAbsent(ctx, key, bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	store := &failingStore{BlobStore: disk, key: key, err: errors.New("the storage is away")}
	rows := []retainedReplay{{sessionID: 5, blobKey: key}}
	if err := garbageCollectCSS(ctx, store, 1, rows, time.Now().Add(time.Hour)); !errors.Is(err, store.err) {
		t.Fatalf("error = %v, want that of the storage", err)
	}
	if !cssExists(t, disk, used) || !cssExists(t, disk, unused) {
		t.Fatal("a style sheet was deleted although the recording could not be read")
	}
	store.err = nil
	if err := garbageCollectCSS(ctx, store, 1, rows, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !cssExists(t, disk, used) || cssExists(t, disk, unused) {
		t.Fatal("afterwards only the used style sheet should be left")
	}
}
