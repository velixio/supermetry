package appingest

import (
	"context"
	"sync"

	"supermetry/internal/sites"
)

type keyID struct {
	siteID int32
	hash   [32]byte
}

type keySave struct {
	keyID
	plain string
}

// KeySaver saves legacy public keys without waiting for storage on the ingest path.
type KeySaver struct {
	queue   chan keySave
	seen    sync.Map // keyID only, never plaintext
	save    func(context.Context, int32, [32]byte, string) (bool, error)
	refresh func() error
}

func NewKeySaver(save func(context.Context, int32, [32]byte, string) (bool, error), refresh func() error) *KeySaver {
	return &KeySaver{queue: make(chan keySave, 64), save: save, refresh: refresh}
}

func (h *Handler) WithKeySaver(saver *KeySaver) *Handler {
	h.keySaver = saver
	return h
}

// Only called after constant-time authentication and report acceptance.
func (s *KeySaver) enqueue(site sites.Site, hash [32]byte, plain string) {
	for _, key := range site.App.Keys {
		if key.Saved || !key.ExpiresAt.IsZero() || key.Hash != hash {
			continue
		}
		id := keyID{site.ID, hash}
		if _, seen := s.seen.LoadOrStore(id, struct{}{}); seen {
			return
		}
		select {
		case s.queue <- keySave{id, plain}:
		default:
			s.seen.Delete(id) // Let the next accepted report retry.
		}
		return
	}
}

func (s *KeySaver) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case job := <-s.queue:
			saved, err := s.save(ctx, job.siteID, job.hash, job.plain)
			// Retain completed IDs even if refresh fails or a stale snapshot is in
			// flight. Only pre-existing legacy keys can enter this set.
			if err != nil {
				s.seen.Delete(job.keyID)
			} else if saved {
				_ = s.refresh()
			}
		}
	}
}
