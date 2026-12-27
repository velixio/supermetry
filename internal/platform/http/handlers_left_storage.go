package platformhttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/reqlog"
)

// The storages for recordings that the server used before and in which files can be. The rights
// are those of the storage itself.

type leftReplayStoragesResponse struct {
	Storages []replay.LeftStatus          `json:"storages"`
	Earlier  []store.EarlierReplayStorage `json:"earlier"`
}

func (h *handler) listLeftReplayStorages(w http.ResponseWriter, r *http.Request) {
	if h.instanceReplayAdmin(w, r) && h.hasLeftReplayStorages(w) {
		h.writeLeftReplayStorages(w, r)
	}
}

func (h *handler) hasLeftReplayStorages(w http.ResponseWriter) bool {
	if h.deps.ReplayLeft == nil {
		unavailable(w, "replay storage")
		return false
	}
	return true
}

func (h *handler) writeLeftReplayStorages(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	storages, err := h.deps.ReplayLeft.Status(ctx)
	if err != nil {
		serviceError(w, err)
		return
	}
	earlier, err := store.EarlierReplayStorages(r.Context(), h.deps.Store)
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leftReplayStoragesResponse{storages, earlier})
}

func (h *handler) dismissEarlierReplayStorage(w http.ResponseWriter, r *http.Request) {
	actorUserID, ok := h.instanceReplayEditor(w, r)
	if !ok || !h.hasLeftReplayStorages(w) {
		return
	}
	var request struct {
		Place string `json:"place"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if err := store.DismissEarlierReplayStorage(r.Context(), h.deps.Store, actorUserID, request.Place); err != nil {
		serviceError(w, err)
		return
	}
	h.writeLeftReplayStorages(w, r)
}

// leftReplayStorageProblem answers with the reason why a storage was not changed.
func leftReplayStorageProblem(w http.ResponseWriter, r *http.Request, err error) {
	for _, known := range []error{
		replay.ErrLeftChanged, replay.ErrLeftUsed, replay.ErrLeftForeign, replay.ErrLeftEmpty, replay.ErrLeftKeys, replay.ErrLeftHeld,
		replay.ErrLeftKeysRefused, replay.ErrLeftNoS3, replay.ErrLeftListed, replay.ErrLeftKinds, store.ErrPendingDeletions,
	} {
		if errors.Is(err, known) {
			writeProblem(w, http.StatusConflict, "Conflict", known.Error())
			return
		}
	}
	if errors.Is(err, replay.ErrLeftUnreachable) {
		reqlog.Failure(w, r, "a storage used before cannot be used", replay.KindError(err))
		writeProblem(w, http.StatusServiceUnavailable, "Service unavailable", replay.ErrLeftUnreachable.Error())
		return
	}
	serviceError(w, err)
}

// changeLeftReplayStorage checks the rights, finds the entry and stores what change makes of it.
func (h *handler) changeLeftReplayStorage(w http.ResponseWriter, r *http.Request, place func() (string, bool), change func(replay.LeftStorage) (*replay.LeftStorage, store.LeftReplayStorageChange, error)) {
	actorUserID, ok := h.instanceReplayEditor(w, r)
	if !ok || !h.hasLeftReplayStorages(w) {
		return
	}
	seen, ok := place()
	if !ok {
		return
	}
	// A slow storage is asked, which can take longer than the write timeout of the server.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	entry, err := h.deps.ReplayLeft.Entry(r.Context(), r.PathValue("id"), seen)
	if err != nil {
		leftReplayStorageProblem(w, r, err)
		return
	}
	after, stored, err := change(entry)
	if err != nil {
		leftReplayStorageProblem(w, r, err)
		return
	}
	stored.Metadata = replay.LeftAudit(h.deps.SecretKey, []replay.LeftStorage{entry})[0]
	if stored.Gone != nil {
		stored.Metadata["pending_deletions"] = stored.Gone.Pending
	}
	if stored.Emptied != nil {
		stored.Metadata["kinds"] = stored.Emptied.Kinds
	}
	err = store.ChangeLeftReplayStorages(r.Context(), h.deps.Store, actorUserID, replay.OldStorageFailure, func(left []byte) (store.LeftReplayStorageChange, error) {
		var err error
		stored.Left, err = replay.EditLeft(left, entry, after)
		return stored, err
	})
	if err != nil {
		leftReplayStorageProblem(w, r, err)
		return
	}
	h.writeLeftReplayStorages(w, r)
}

func (h *handler) confirmLeftReplayStorage(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Place string `json:"place"`
	}
	read := func() (string, bool) {
		ok := decodeJSON(w, r, &request)
		return request.Place, ok
	}
	h.changeLeftReplayStorage(w, r, read, func(entry replay.LeftStorage) (*replay.LeftStorage, store.LeftReplayStorageChange, error) {
		if err := h.deps.ReplayLeft.Confirm(r.Context(), entry); err != nil {
			return nil, store.LeftReplayStorageChange{}, err
		}
		entry.Unconfirmed = false
		return &entry, store.LeftReplayStorageChange{Action: "instance.replay_storage.left_confirmed", Resume: true}, nil
	})
}

// confirmLeftReplayStorageGone takes a person's word that files that have vanished are gone for good.
func (h *handler) confirmLeftReplayStorageGone(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Place string   `json:"place"`
		Kinds []string `json:"kinds"`
	}
	read := func() (string, bool) {
		if !decodeJSON(w, r, &request) {
			return "", false
		}
		if len(request.Kinds) == 0 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "kinds is required")
			return "", false
		}
		return request.Place, true
	}
	h.changeLeftReplayStorage(w, r, read, func(entry replay.LeftStorage) (*replay.LeftStorage, store.LeftReplayStorageChange, error) {
		if err := h.deps.ReplayLeft.ConfirmGone(r.Context(), entry, request.Kinds); err != nil {
			return nil, store.LeftReplayStorageChange{}, err
		}
		return &entry, store.LeftReplayStorageChange{
			Action: "instance.replay_storage.left_files_gone", Resume: true,
			Emptied: &store.EmptiedReplayStorage{Key: entry.Marker, Kinds: request.Kinds},
		}, nil
	})
}

func (h *handler) setLeftReplayStorageKeys(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Place     string `json:"place"`
		AccessKey string `json:"access_key"`
		SecretKey string `json:"secret_key"`
	}
	read := func() (string, bool) {
		if !decodeJSON(w, r, &request) {
			return "", false
		}
		if request.AccessKey == "" || request.SecretKey == "" {
			writeProblem(w, http.StatusBadRequest, "Bad request", "access_key and secret_key are required")
			return "", false
		}
		return request.Place, true
	}
	h.changeLeftReplayStorage(w, r, read, func(entry replay.LeftStorage) (*replay.LeftStorage, store.LeftReplayStorageChange, error) {
		next, err := h.deps.ReplayLeft.WithKeys(r.Context(), entry, request.AccessKey, request.SecretKey)
		return &next, store.LeftReplayStorageChange{Action: "instance.replay_storage.left_keys_changed", Resume: true}, err
	})
}

func (h *handler) removeLeftReplayStorage(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Place            string `json:"place"`
		PendingDeletions *int64 `json:"pending_deletions"`
	}
	read := func() (string, bool) {
		if !decodeJSON(w, r, &request) {
			return "", false
		}
		if request.PendingDeletions == nil {
			writeProblem(w, http.StatusBadRequest, "Bad request", "pending_deletions is required")
			return "", false
		}
		return request.Place, true
	}
	h.changeLeftReplayStorage(w, r, read, func(entry replay.LeftStorage) (*replay.LeftStorage, store.LeftReplayStorageChange, error) {
		if h.deps.ReplayLeft.Uses(r.Context(), entry) {
			return nil, store.LeftReplayStorageChange{}, replay.ErrLeftUsed
		}
		return nil, store.LeftReplayStorageChange{
			Action: "instance.replay_storage.left_gone", Resume: true,
			Gone: &store.GoneReplayStorage{ID: entry.ID, Key: entry.Marker, Pending: *request.PendingDeletions},
		}, nil
	})
}

func (h *handler) addLeftReplayStorage(w http.ResponseWriter, r *http.Request) {
	actorUserID, ok := h.instanceReplayEditor(w, r)
	if !ok || !h.hasLeftReplayStorages(w) {
		return
	}
	var request struct {
		Backend string `json:"backend"`
		Dir     string `json:"dir"`
		S3      struct {
			Endpoint  string `json:"endpoint"`
			Bucket    string `json:"bucket"`
			Region    string `json:"region"`
			AccessKey string `json:"access_key"`
			SecretKey string `json:"secret_key"`
			Prefix    string `json:"prefix"`
		} `json:"s3"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	stored := replay.StoredStorage{Backend: request.Backend}
	switch request.Backend {
	case "disk":
		if stored.Dir = request.Dir; stored.Dir == "" {
			writeProblem(w, http.StatusBadRequest, "Bad request", "dir is required")
			return
		}
	case "s3":
		s3 := request.S3
		if s3.Endpoint == "" || s3.Bucket == "" || s3.Region == "" || s3.AccessKey == "" || s3.SecretKey == "" {
			writeProblem(w, http.StatusBadRequest, "Bad request", "all S3 fields except prefix are required")
			return
		}
		stored.S3 = replay.S3Settings{Endpoint: s3.Endpoint, Bucket: s3.Bucket, Region: s3.Region, AccessKey: s3.AccessKey, SecretKey: s3.SecretKey, Prefix: s3.Prefix}
	default:
		writeProblem(w, http.StatusBadRequest, "Bad request", "backend must be disk or s3")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	entry, err := h.deps.ReplayLeft.NewLeft(r.Context(), stored, time.Now())
	if err == nil {
		err = store.ChangeLeftReplayStorages(r.Context(), h.deps.Store, actorUserID, replay.OldStorageFailure, func(left []byte) (store.LeftReplayStorageChange, error) {
			next, err := replay.AddLeft(h.deps.SecretKey, left, entry)
			return store.LeftReplayStorageChange{Left: next, Action: "instance.replay_storage.left_added", Metadata: replay.LeftAudit(h.deps.SecretKey, []replay.LeftStorage{entry})[0]}, err
		})
	}
	if err != nil {
		leftReplayStorageProblem(w, r, err)
		return
	}
	h.writeLeftReplayStorages(w, r)
}
