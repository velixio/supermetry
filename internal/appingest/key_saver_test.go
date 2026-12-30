package appingest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"supermetry/internal/platform/appkeys"
	"supermetry/internal/sites"
)

func TestHandlerSavesLegacyKeyOnce(t *testing.T) {
	e := newHandlerEnv(t, Config{}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	saves, refreshes := 0, 0
	saver := NewKeySaver(func(_ context.Context, siteID int32, hash [32]byte, plain string) (bool, error) {
		saves++
		if siteID != e.site.ID || hash != appkeys.Hash(e.key) || plain != e.key {
			t.Error("wrong key or site queued")
		}
		return true, nil
	}, func() error {
		refreshes++
		cancel()
		return errors.New("registry unavailable")
	})
	e.h.WithKeySaver(saver)
	report := func(i int) {
		t.Helper()
		rr := e.post(batch(e.site.PublicID, oneEvent(fmt.Sprint(i))), e.key, "198.51.100.1")
		if rr.Code != http.StatusAccepted || decodeReply(t, rr).Accepted != 1 {
			t.Fatalf("report %d: %s", i, rr.Body)
		}
	}
	for i := range 30 {
		report(i)
	}
	if len(saver.queue) != 1 {
		t.Fatalf("queued %d saves", len(saver.queue))
	}
	if err := saver.Run(ctx); err != nil {
		t.Fatal(err)
	}
	report(30)
	if saves != 1 || refreshes != 1 || len(saver.queue) != 0 {
		t.Fatalf("saves=%d refreshes=%d queued=%d", saves, refreshes, len(saver.queue))
	}
}

func TestHandlerSkipsKeySave(t *testing.T) {
	for _, name := range []string{"refused", "grace", "saved"} {
		t.Run(name, func(t *testing.T) {
			e := newHandlerEnv(t, Config{}, func(site *sites.Site) {
				switch name {
				case "grace":
					site.App.Keys[0].ExpiresAt = testNow.Add(time.Hour)
					site.App.Keys = append(site.App.Keys, sites.AppKey{Hash: [32]byte{1}})
				case "saved":
					site.App.Keys[0].Saved = true
				}
			})
			saver := NewKeySaver(nil, nil)
			e.h.WithKeySaver(saver)
			key, want := e.key, http.StatusAccepted
			if name == "refused" {
				other, _, _, err := appkeys.New()
				if err != nil {
					t.Fatal(err)
				}
				key, want = other, http.StatusUnauthorized
			}
			rr := e.post(batch(e.site.PublicID, oneEvent("a")), key, "198.51.100.1")
			if rr.Code != want || len(saver.queue) != 0 {
				t.Fatalf("status=%d queued=%d", rr.Code, len(saver.queue))
			}
		})
	}
}

func TestFullKeyQueueDoesNotBlockReport(t *testing.T) {
	e := newHandlerEnv(t, Config{}, nil)
	saver := NewKeySaver(nil, nil)
	e.h.WithKeySaver(saver)
	for range cap(saver.queue) {
		saver.queue <- keySave{}
	}
	done := make(chan int, 1)
	go func() {
		done <- e.post(batch(e.site.PublicID, oneEvent("a")), e.key, "198.51.100.1").Code
	}()
	select {
	case status := <-done:
		if status != http.StatusAccepted {
			t.Fatalf("status=%d", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("report blocked on full key queue")
	}
	<-saver.queue
	e.post(batch(e.site.PublicID, oneEvent("b")), e.key, "198.51.100.1")
	if len(saver.queue) != cap(saver.queue) {
		t.Fatal("next report did not retry")
	}
}
