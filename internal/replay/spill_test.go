package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSpillUploadsOnSessionClose(t *testing.T) {
	t.Parallel()
	fake := newFakeS3(t)
	store := newTestS3Store(t, fake)
	key := SessionKey(7, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), 99)

	if _, err := store.Append(context.Background(), key, bytes.NewBufferString("first")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(context.Background(), key, bytes.NewBufferString("second")); err != nil {
		t.Fatal(err)
	}
	if got := fake.object("supermetry/" + key); got != nil {
		t.Fatalf("object uploaded before close: %q", got)
	}
	if err := store.CloseSession(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	if got := string(fake.object("supermetry/" + key)); got != "firstsecond" {
		t.Fatalf("uploaded object = %q, want firstsecond", got)
	}
}

func TestSpillClosesOnlyIdleSessions(t *testing.T) {
	t.Parallel()
	fake := newFakeS3(t)
	store := newTestS3Store(t, fake)
	now := time.Now()
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	idleKey := SessionKey(7, day, 1)
	activeKey := SessionKey(7, day, 2)
	for _, key := range []string{idleKey, activeKey} {
		if _, err := store.Append(context.Background(), key, bytes.NewBufferString(key)); err != nil {
			t.Fatal(err)
		}
	}
	idle, _ := store.spills.get(idleKey)
	if err := os.Chtimes(idle.path, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	if err := store.CloseIdleSessions(context.Background(), now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := fake.object("supermetry/" + idleKey); got == nil {
		t.Fatal("idle spill was not uploaded")
	}
	if got := fake.object("supermetry/" + activeKey); got != nil {
		t.Fatal("active spill was uploaded")
	}
}

func TestSpillUploadsOnShutdown(t *testing.T) {
	t.Parallel()
	fake := newFakeS3(t)
	store := newTestS3Store(t, fake)
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	keys := []string{SessionKey(7, day, 1), SessionKey(7, day, 2)}
	for i, key := range keys {
		if _, err := store.Append(context.Background(), key, bytes.NewBufferString(string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, key := range keys {
		if got := string(fake.object("supermetry/" + key)); got != string(rune('a'+i)) {
			t.Errorf("object %q = %q", key, got)
		}
	}
	if _, err := store.Append(context.Background(), keys[0], bytes.NewBufferString("late")); err == nil {
		t.Fatal("Append after Close succeeded")
	}
}

func newTestS3Store(t *testing.T, fake *fakeS3) *S3Store {
	t.Helper()
	store, err := NewS3Store(S3Settings{
		Endpoint: fake.URL(), Bucket: "replays", Region: "us-east-1",
		AccessKey: "test-access", SecretKey: "test-secret", Prefix: "supermetry",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store
}

// A part waits for the lock of a file that is uploaded, and the recording is removed
// before the part gets the lock: in the middle of the upload or after it.
func TestAPartThatWaitedIsRefusedAfterARemoval(t *testing.T) {
	t.Parallel()
	const key = "replay/7/2026-10-08/99.gz"
	for name, remove := range map[string]func(*spillSet) error{
		"key":    func(s *spillSet) error { _, err := s.removeKey(key); return err },
		"prefix": func(s *spillSet) error { _, err := s.removePrefix("replay/7/"); return err },
	} {
		for _, afterUpload := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, after the upload %v", name, afterUpload), func(t *testing.T) {
				set, err := newSpillSet(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := set.append(context.Background(), key, strings.NewReader("one ")); err != nil {
					t.Fatal(err)
				}
				file, _ := set.get(key)
				file.mu.Lock()
				added := make(chan error, 1)
				go func() {
					_, err := set.append(context.Background(), key, strings.NewReader("two "))
					added <- err
				}()
				for waits := false; !waits; time.Sleep(time.Millisecond) {
					set.mu.Lock()
					waits = set.appending[file] == 1
					set.mu.Unlock()
				}
				removed := make(chan error, 1)
				startRemoval := func() {
					go func() { removed <- remove(set) }()
					for marked := false; !marked; time.Sleep(time.Millisecond) {
						set.mu.Lock()
						marked = file.removed
						set.mu.Unlock()
					}
				}
				if !afterUpload {
					startRemoval()
				}
				// The end of closeSpill.
				if err := set.remove(file); err != nil {
					t.Fatal(err)
				}
				file.sealed, file.uploaded = true, true
				if afterUpload {
					startRemoval()
				}
				file.mu.Unlock()
				if err := <-removed; err != nil {
					t.Fatal(err)
				}
				if err := <-added; !errors.Is(err, errSpillRemoved) {
					t.Errorf("append() = %v, want %v", err, errSpillRemoved)
				}
				if left := set.keys(); len(left) != 0 {
					t.Errorf("the files of %v are left", left)
				}
			})
		}
	}
}
