package platformhttp

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/store"
	"supermetry/internal/rawclass"
	"supermetry/internal/replay"
	"supermetry/internal/reqlog"
	coresites "supermetry/internal/sites"
)

type replayCursor struct {
	StartedAt time.Time `json:"started_at"`
	SessionID int64     `json:"session_id"`
}

func (h *handler) listReplays(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.replaySitePrincipal(w, r)
	if !ok {
		return
	}
	if h.deps.Store == nil {
		unavailable(w, "replay")
		return
	}
	from, fromErr := time.Parse(time.DateOnly, r.URL.Query().Get("from"))
	to, toErr := time.Parse(time.DateOnly, r.URL.Query().Get("to"))
	if fromErr != nil || toErr != nil || from.After(to) {
		writeProblem(w, http.StatusBadRequest, "Bad request", "from and to must be valid dates in ascending order")
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be between 1 and 100")
			return
		}
		limit = parsed
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(query) > 200 {
		writeProblem(w, http.StatusBadRequest, "Bad request", "q must be at most 200 characters")
		return
	}
	minDuration, ok := replayDurationFilter(w, r, "min_duration")
	if !ok {
		return
	}
	maxDuration, ok := replayDurationFilter(w, r, "max_duration")
	if !ok {
		return
	}
	if minDuration != nil && maxDuration != nil && *minDuration > *maxDuration {
		writeProblem(w, http.StatusBadRequest, "Bad request", "min_duration must not exceed max_duration")
		return
	}
	hasEvents, ok := replayBooleanFilter(w, r, "has_events")
	if !ok {
		return
	}
	saved, ok := replayBooleanFilter(w, r, "saved")
	if !ok {
		return
	}
	cursor, hasCursor, err := decodeReplayCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "cursor is invalid")
		return
	}
	classes, err := rawclass.For(h.deps.Store.Pool).Classes(r.Context(), site.ID, site.Retention)
	if err != nil {
		reportError(w, err)
		return
	}
	filter := replay.ListFilter{
		SiteID: site.ID, UserID: principal.UserID, Classes: classes, From: from, To: to, Limit: limit,
		Query: query, MinDuration: minDuration, MaxDuration: maxDuration, HasEvents: hasEvents, Saved: saved, TotalCap: listResultTotalCap,
	}
	if hasCursor {
		filter.Cursor = &replay.ListCursor{StartedAt: cursor.StartedAt, SessionID: cursor.SessionID}
	}
	var page replay.ListResult
	err = h.deps.WebReads.Read(r.Context(), func(tx pgx.Tx) error {
		if page, err = replay.List(r.Context(), tx, filter); err != nil {
			return err
		}
		// Without its visit, a recording has no place, no browser and no page to search for.
		return api.RequireVisits(r.Context(), tx, site.ID, from, to)
	})
	if err != nil {
		reportError(w, err)
		return
	}
	for index := range page.Items {
		if !authz.Can(principal, authz.ActionProfilesRead, site.ID) {
			page.Items[index].ProfileID = nil
		}
	}
	var next *string
	if page.Next != nil {
		value := encodeReplayCursor(replayCursor{StartedAt: page.Next.StartedAt, SessionID: page.Next.SessionID})
		next = &value
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": page.Items, "next_cursor": next, "total": page.Total, "total_capped": page.TotalCapped,
	})
}

func replayDurationFilter(w http.ResponseWriter, r *http.Request, name string) (*int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 || value > 31_536_000 {
		writeProblem(w, http.StatusBadRequest, "Bad request", name+" must be a whole number from 0 to 31536000")
		return nil, false
	}
	return &value, true
}

func replayBooleanFilter(w http.ResponseWriter, r *http.Request, name string) (*bool, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil, true
	}
	if raw != "true" && raw != "false" {
		writeProblem(w, http.StatusBadRequest, "Bad request", name+" must be true or false")
		return nil, false
	}
	value := raw == "true"
	return &value, true
}

var errReplayNotFound = errors.New("replay not found")

func (h *handler) saveReplay(w http.ResponseWriter, r *http.Request) {
	h.setReplaySaved(w, r, true)
}

func (h *handler) unsaveReplay(w http.ResponseWriter, r *http.Request) {
	h.setReplaySaved(w, r, false)
}

func (h *handler) setReplaySaved(w http.ResponseWriter, r *http.Request, saved bool) {
	principal, site, ok := h.replaySitePrincipal(w, r)
	if !ok {
		return
	}
	if h.deps.Store == nil {
		unavailable(w, "replay")
		return
	}
	if principal.UserID == 0 {
		writeProblem(w, http.StatusForbidden, "Forbidden", "saved replays require a user account")
		return
	}
	sessionID, err := strconv.ParseInt(r.PathValue("session"), 10, 64)
	if err != nil || sessionID <= 0 {
		writeProblem(w, http.StatusBadRequest, "Bad request", "session must be a positive integer")
		return
	}
	err = h.deps.Store.Tx(r.Context(), func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(r.Context(), `select exists(select 1 from replay_sessions where site_id=$1 and session_id=$2)`, site.ID, sessionID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errReplayNotFound
		}
		var changed bool
		if saved {
			result, execErr := tx.Exec(r.Context(), `insert into replay_saved(site_id,user_id,session_id) values ($1,$2,$3) on conflict do nothing`, site.ID, principal.UserID, sessionID)
			err, changed = execErr, result.RowsAffected() != 0
		} else {
			result, execErr := tx.Exec(r.Context(), `delete from replay_saved where site_id=$1 and user_id=$2 and session_id=$3`, site.ID, principal.UserID, sessionID)
			err, changed = execErr, result.RowsAffected() != 0
		}
		if err != nil || !changed {
			return err
		}
		action := "replay.saved"
		if !saved {
			action = "replay.unsaved"
		}
		return audit.Write(r.Context(), tx, principal, action, "replay", sessionID, map[string]any{"site_id": site.ID})
	})
	if errors.Is(err, errReplayNotFound) {
		writeProblem(w, http.StatusNotFound, "Not found", "replay not found")
		return
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) replayAsset(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.PathValue("replay_path"), "/"), "/")
	switch {
	case len(parts) == 2 && parts[0] == "css":
		r.SetPathValue("hash", parts[1])
		h.replayCSS(w, r)
	case len(parts) == 2 && parts[1] == "data":
		r.SetPathValue("session", parts[0])
		h.replayData(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *handler) replayData(w http.ResponseWriter, r *http.Request) {
	_, site, ok := h.replaySitePrincipal(w, r)
	if !ok {
		return
	}
	if h.deps.Store == nil || h.deps.ReplayStore == nil {
		unavailable(w, "replay")
		return
	}
	sessionID, err := parseInt64(r.PathValue("session"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "session must be a positive integer")
		return
	}
	var key string
	var dayText string
	err = h.deps.Store.Pool.QueryRow(r.Context(), `select blob_key,day::text from replay_sessions where site_id=$1 and session_id=$2 order by started_at desc limit 1`, site.ID, sessionID).Scan(&key, &dayText)
	if errors.Is(err, pgx.ErrNoRows) {
		writeProblem(w, http.StatusNotFound, "Not found", "replay not found")
		return
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	day, err := time.Parse(time.DateOnly, dayText)
	if err != nil || key != replay.SessionKey(site.ID, day, sessionID) {
		writeProblem(w, http.StatusNotFound, "Not found", "replay not found")
		return
	}
	var parts *replay.ConcatReader
	recording, closeRecording, err := h.openReplayFile(r.Context(), key, func(body io.Reader) io.Reader {
		parts = replay.NewConcatReader(body)
		return parts
	})
	if err != nil {
		replayFileError(w, r, err)
		return
	}
	defer closeRecording()
	// Large replay downloads can legitimately outlive the server-wide write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Cache-Control", "private, no-store")
	out := &replayWriter{w: w}
	zw := gzip.NewWriter(out)
	if _, err := io.Copy(zw, recording); err != nil {
		if !out.broken && r.Context().Err() == nil { // otherwise the viewer has left
			reqlog.Failure(w, r, "replay download stopped early", replay.KindError(err))
		}
		// The status is sent, so only a broken connection shows that the recording is
		// incomplete. The gzip stream must not get its end either.
		panic(http.ErrAbortHandler)
	}
	if skipped := parts.Skipped(); skipped.Any() {
		slog.WarnContext(r.Context(), "a recording is played without what cannot be read of it", append(reqlog.Attrs(w, r),
			"site_id", site.ID, "incomplete_parts", skipped.Places, "their_bytes", skipped.Bytes, "their_events_shown", skipped.Events, "ended_early", skipped.Limit)...)
	}
	_ = zw.Close() // fails only when the viewer has left
}

// replayOpenWait is how long the storage may take until the first bytes of a file. A storage
// that does not answer at all would otherwise use up the time of the whole answer.
const replayOpenWait = 30 * time.Second

// ReplayOpenWait is replayOpenWait, but shorter if the server breaks off an answer after less
// than 40 seconds: a quarter of that time stays for the answer that the storage is silent.
func ReplayOpenWait(writeTimeout time.Duration) time.Duration {
	return min(replayOpenWait, writeTimeout/4*3)
}

// openReplayFile opens a file and reads its first bytes before the answer begins, so that an
// error until then gets an error status.
func (h *handler) openReplayFile(ctx context.Context, key string, unpack func(io.Reader) io.Reader) (*bufio.Reader, func(), error) {
	ctx, cancel := context.WithCancel(ctx) // not a timeout: the rest of the file may take longer
	slow := time.AfterFunc(cmp.Or(h.deps.ReplayOpenWait, replayOpenWait), cancel)
	body, err := h.deps.ReplayStore.Open(ctx, key)
	done := cancel
	var file *bufio.Reader
	if err == nil {
		done = func() { _ = body.Close(); cancel() }
		file = bufio.NewReaderSize(unpack(body), 32<<10)
		if _, err = file.Peek(1); errors.Is(err, io.EOF) {
			err = nil
		}
	}
	if !slow.Stop() {
		err = context.DeadlineExceeded
	}
	if err != nil {
		done()
		return nil, nil, err
	}
	return file, done, nil
}

// replayFileError answers for a file that could not be opened: only the storage itself can
// say that it is gone.
func replayFileError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil: // the viewer has left
	case replay.Missing(err):
		writeProblem(w, http.StatusNotFound, "Not found", "replay data not found")
	default:
		reqlog.Failure(w, r, "the storage for recordings could not be read", replay.KindError(err))
		writeProblem(w, http.StatusServiceUnavailable, "Service unavailable", "the storage for recordings is unavailable; try again later")
	}
}

// replayWriter notes whether the viewer still takes the recording.
type replayWriter struct {
	w      io.Writer
	broken bool
}

func (o *replayWriter) Write(p []byte) (int, error) {
	n, err := o.w.Write(p)
	o.broken = o.broken || err != nil
	return n, err
}

func (h *handler) replayCSS(w http.ResponseWriter, r *http.Request) {
	_, site, ok := h.replaySitePrincipal(w, r)
	if !ok {
		return
	}
	if h.deps.ReplayStore == nil {
		unavailable(w, "replay")
		return
	}
	hash := r.PathValue("hash")
	if len(hash) != sha256.Size*2 {
		http.NotFound(w, r)
		return
	}
	if _, err := hex.DecodeString(hash); err != nil {
		http.NotFound(w, r)
		return
	}
	body, closeBody, err := h.openReplayFile(r.Context(), replay.CSSKey(site.ID, hash), func(r io.Reader) io.Reader { return r })
	if err != nil {
		replayFileError(w, r, err)
		return
	}
	defer closeBody()
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = io.Copy(w, body)
}

func (h *handler) getReplaySettings(w http.ResponseWriter, r *http.Request) {
	_, site, ok := h.sitePrincipal(w, r, authz.ActionStatsRead, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
	if !ok {
		return
	}
	settings, ok := h.loadReplaySiteSettings(w, r, site)
	if ok {
		writeJSON(w, http.StatusOK, settings)
	}
}

func (h *handler) putReplaySettings(w http.ResponseWriter, r *http.Request) {
	// Changing replay settings can start recording visitors, so only site
	// managers may do it; viewers and editors keep read access.
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin)
	if !ok {
		return
	}
	var raw json.RawMessage
	if !decodeJSON(w, r, &raw) {
		return
	}
	in, err := coresites.ParseReplaySiteInput(raw)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", err.Error())
		return
	}
	orgCap, err := store.OrgReplayRetentionCap(r.Context(), h.deps.Store, site.OrgID)
	if err != nil {
		serviceError(w, err)
		return
	}
	in.OrgRetentionCapDays = orgCap
	if err := validateReplayPolicy(h.deps.ReplayEnv, in); err != nil {
		writeProblem(w, http.StatusConflict, "Conflict", err.Error())
		return
	}
	encoded, _ := json.Marshal(in)
	err = h.deps.Store.Tx(r.Context(), func(tx pgx.Tx) error {
		before, after, err := store.SetSiteReplaySettings(r.Context(), tx, site.OrgID, site.ID, encoded)
		if err != nil {
			return err
		}
		if in, err = coresites.ParseReplaySiteInput(after); err != nil {
			return err
		}
		return replay.AuditSettings(r.Context(), tx, principal, site.ID, before, in)
	})
	if err != nil {
		serviceError(w, err)
		return
	}
	in.OrgRetentionCapDays = orgCap
	if h.deps.ReplayRefresh != nil {
		if err := h.deps.ReplayRefresh(); err != nil {
			serviceError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, replay.ResolveSite(h.deps.ReplayEnv, in))
}

func (h *handler) loadReplaySiteSettings(w http.ResponseWriter, r *http.Request, site coresites.Site) (replay.SiteSettings, bool) {
	if h.deps.Store == nil {
		unavailable(w, "replay settings")
		return replay.SiteSettings{}, false
	}
	raw, err := store.SiteReplaySettings(r.Context(), h.deps.Store, site.OrgID, site.ID)
	if err != nil {
		serviceError(w, err)
		return replay.SiteSettings{}, false
	}
	in, err := coresites.ParseReplaySiteInput(raw)
	if err != nil {
		serviceError(w, err)
		return replay.SiteSettings{}, false
	}
	orgCap, err := store.OrgReplayRetentionCap(r.Context(), h.deps.Store, site.OrgID)
	if err != nil {
		serviceError(w, err)
		return replay.SiteSettings{}, false
	}
	in.OrgRetentionCapDays = orgCap
	return replay.ResolveSite(h.deps.ReplayEnv, in), true
}

type replayStorageS3Response struct {
	Endpoint     string `json:"endpoint"`
	Bucket       string `json:"bucket"`
	Region       string `json:"region"`
	AccessKey    string `json:"access_key"`
	Prefix       string `json:"prefix"`
	SecretKeySet bool   `json:"secret_key_set"`
}

type replayStorageResponse struct {
	Backend replay.Value[string]                  `json:"backend"`
	Dir     replay.Value[string]                  `json:"dir"`
	S3      replay.Value[replayStorageS3Response] `json:"s3"`
	// The storage before a move, while files may be left there.
	OldStorage *replay.OldStorage `json:"old_storage,omitempty"`
}

func (h *handler) getReplayStorage(w http.ResponseWriter, r *http.Request) {
	if !h.instanceReplayAdmin(w, r) {
		return
	}
	h.writeReplayStorage(w, r)
}

func (h *handler) writeReplayStorage(w http.ResponseWriter, r *http.Request) {
	stored, ok := h.loadStoredReplayStorage(w, r)
	if !ok {
		return
	}
	move, err := store.InstanceReplayMove(r.Context(), h.deps.Store)
	if err != nil {
		serviceError(w, err)
		return
	}
	response := replayStorageAPI(h.resolveReplayStorage(stored))
	if response.OldStorage = h.oldReplayStorage(stored, move); response.OldStorage != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		response.OldStorage.Look(ctx, h.deps.ReplayStore)
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *handler) resolveReplayStorage(stored replay.StoredStorage) replay.StorageSettings {
	return replay.ResolveStorage(h.deps.ReplayEnv, h.deps.DataDir, stored)
}

// movedFrom resolves the old storage of a request to move files.
func (h *handler) movedFrom(stored replay.StoredStorage) replay.StorageSettings {
	return replay.MovedFrom(h.deps.ReplayEnv, h.deps.DataDir, stored)
}

func (h *handler) runningReplayStorage(stored replay.StoredStorage) replay.StorageSettings {
	if h.deps.ReplayRunning != nil {
		return *h.deps.ReplayRunning
	}
	return h.resolveReplayStorage(stored)
}

func (h *handler) oldReplayStorage(stored replay.StoredStorage, move []byte) *replay.OldStorage {
	return replay.OldStorageOf(h.deps.SecretKey, move, h.runningReplayStorage(stored), h.resolveReplayStorage)
}

const replayMoveRunning = "the recordings are still being moved to the storage saved before: wait until that is finished, or leave them in place"

// oldFilesWait is how long the old storage may take to list its files before its use ends.
const oldFilesWait = 40 * time.Second

var errOldStorageChanged = errors.New("this storage is not in use as the old one any more: load the page again")

var errOldFilesChanged = errors.New("the number of files that are not in the new storage has changed: load the page again")

func notCopiedText(old *replay.OldStorage) string {
	if old.NotCopied == nil {
		return "unknown"
	}
	return strconv.FormatInt(*old.NotCopied, 10)
}

func (h *handler) stopOldReplayStorage(w http.ResponseWriter, r *http.Request) {
	actorUserID, ok := h.instanceReplayEditor(w, r)
	if !ok {
		return
	}
	current, ok := h.loadStoredReplayStorage(w, r)
	if !ok {
		return
	}
	move, err := store.InstanceReplayMove(r.Context(), h.deps.Store)
	if err != nil {
		serviceError(w, err)
		return
	}
	now := h.oldReplayStorage(current, move)
	if now == nil || now.Place != r.URL.Query().Get("place") {
		writeProblem(w, http.StatusConflict, "Conflict", errOldStorageChanged.Error())
		return
	}
	look, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	now.Look(look, h.deps.ReplayStore)
	cancel()
	if !now.CanStop() {
		writeProblem(w, http.StatusConflict, "Conflict", replayMoveRunning)
		return
	}
	seen := r.URL.Query()
	if now.State == replay.OldUnreachable && !seen.Has("not_copied") || seen.Has("not_copied") && seen.Get("not_copied") != notCopiedText(now) {
		writeProblem(w, http.StatusConflict, "Conflict", errOldFilesChanged.Error())
		return
	}
	if now.State == replay.OldRefuses {
		// A list of many files can take longer than the write timeout of the server.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2 * oldFilesWait))
		list, cancel := context.WithTimeout(r.Context(), oldFilesWait)
		copied, err := now.StillCopied(list, h.deps.ReplayStore)
		cancel()
		if err != nil {
			reqlog.Failure(w, r, "the files of the old storage could not be listed", replay.KindError(err))
			writeProblem(w, http.StatusServiceUnavailable, "Service unavailable", "the storage for recordings is unavailable; try again later")
			return
		}
		if !copied {
			writeProblem(w, http.StatusConflict, "Conflict", replayMoveRunning)
			return
		}
	}
	err = store.StopOldReplayStorage(r.Context(), h.deps.Store, actorUserID, replay.OldStorageFailure, func(stored store.ReplayStorageState) ([]byte, map[string]any, error) {
		old := h.oldReplayStorage(current, stored.Move)
		if old == nil || old.Place != now.Place {
			return nil, nil, errOldStorageChanged
		}
		if now.State == replay.OldRefuses && !old.AllCopied() {
			return nil, nil, replay.ErrMoveRunning // a run has found something meanwhile
		}
		if notCopiedText(old) != notCopiedText(now) {
			return nil, nil, errOldFilesChanged
		}
		left, err := replay.LeftAfterStop(h.deps.SecretKey, stored.Move, stored.Left, h.runningReplayStorage(current), h.movedFrom, time.Now())
		if err != nil {
			return nil, nil, err
		}
		return left, map[string]any{"backend": old.Backend, "place": old.Place, "state": now.State, "files": old.Files, "not_copied": old.NotCopied}, nil
	})
	if errors.Is(err, replay.ErrMoveRunning) {
		writeProblem(w, http.StatusConflict, "Conflict", replayMoveRunning)
		return
	}
	if errors.Is(err, errOldStorageChanged) || errors.Is(err, errOldFilesChanged) {
		writeProblem(w, http.StatusConflict, "Conflict", err.Error())
		return
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	h.writeReplayStorage(w, r)
}

func (h *handler) putReplayStorage(w http.ResponseWriter, r *http.Request) {
	actorUserID, ok := h.instanceReplayEditor(w, r)
	if !ok {
		return
	}
	current, ok := h.loadStoredReplayStorage(w, r)
	if !ok {
		return
	}
	var request struct {
		Backend *string `json:"backend"`
		Dir     *string `json:"dir"`
		S3      *struct {
			Endpoint  string `json:"endpoint"`
			Bucket    string `json:"bucket"`
			Region    string `json:"region"`
			AccessKey string `json:"access_key"`
			SecretKey string `json:"secret_key"`
			Prefix    string `json:"prefix"`
		} `json:"s3"`
		Migrate bool `json:"migrate"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if ((request.Backend != nil || request.S3 != nil) && h.deps.ReplayEnv.S3 != nil) || (request.Dir != nil && h.deps.ReplayEnv.Dir != "") {
		writeProblem(w, http.StatusConflict, "Conflict", "a replay storage setting is locked by the environment")
		return
	}
	next := current
	if request.Backend != nil {
		next.Backend = *request.Backend
	}
	if request.Dir != nil {
		next.Dir = *request.Dir
	}
	if request.S3 != nil {
		secret := request.S3.SecretKey
		if secret == "" {
			secret = current.S3.SecretKey
		}
		next.S3 = replay.S3Settings{Endpoint: request.S3.Endpoint, Bucket: request.S3.Bucket, Region: request.S3.Region, AccessKey: request.S3.AccessKey, SecretKey: secret, Prefix: request.S3.Prefix}
	}
	if next.Backend == "" {
		next.Backend = "disk"
	}
	if next.Backend != "disk" && next.Backend != "s3" {
		writeProblem(w, http.StatusBadRequest, "Bad request", "backend must be disk or s3")
		return
	}
	if next.Backend == "s3" && (next.S3.Endpoint == "" || next.S3.Bucket == "" || next.S3.Region == "" || next.S3.AccessKey == "" || next.S3.SecretKey == "") {
		writeProblem(w, http.StatusBadRequest, "Bad request", "all S3 fields except prefix are required")
		return
	}
	sealed, err := replay.SealStoredStorage(h.deps.SecretKey, next)
	if err != nil {
		serviceError(w, err)
		return
	}
	running := h.runningReplayStorage(current)
	var saved *replay.StorageSave
	move, err := store.InstanceReplayMove(r.Context(), h.deps.Store)
	if err != nil {
		serviceError(w, err)
		return
	}
	save := replay.SavedStorage{Current: current, Next: next, Running: running, Resolve: h.resolveReplayStorage, Move: request.Migrate}
	// What the save does is decided again below. Here the disks are asked first: one that does
	// not answer must not hold the lock on the settings.
	_, _ = save.Save(h.deps.SecretKey, replay.StartState{Move: move}, h.movedFrom, time.Now())
	_ = h.oldReplayStorage(current, move)
	err = store.SetInstanceReplayStorage(r.Context(), h.deps.Store, actorUserID, sealed, replay.OldStorageFailure, func(stored store.ReplayStorageState) (store.ReplayStorageSave, error) {
		var err error
		saved, err = save.Save(h.deps.SecretKey, replay.StartState{Move: stored.Move, Left: stored.Left, Used: stored.Used}, h.movedFrom, time.Now())
		if err != nil {
			return store.ReplayStorageSave{}, err
		}
		before, err := replay.OpenStoredStorage(h.deps.SecretKey, stored.Storage)
		if err != nil {
			return store.ReplayStorageSave{}, err
		}
		move := saved.Move
		result := store.ReplayStorageSave{Move: move, Left: saved.Left, Notes: saved.Marker, NewLeft: replay.LeftAudit(h.deps.SecretKey, saved.Added), Changed: replay.StorageChange(before, next, h.resolveReplayStorage, move != nil && !bytes.Equal(move, stored.Move))}
		if old := h.oldReplayStorage(current, stored.Move); move == nil && old != nil {
			result.Ended = map[string]any{"backend": old.Backend, "place": old.Place, "files": old.Files, "left_in_place": true}
		}
		return result, nil
	})
	switch {
	case errors.Is(err, replay.ErrPlaceUnknown):
		writeProblem(w, http.StatusBadRequest, "Bad request", "the recordings cannot be moved: the server cannot tell whether the new place is another one")
		return
	case errors.Is(err, replay.ErrSamePlace):
		writeProblem(w, http.StatusBadRequest, "Bad request", "the recordings cannot be moved: the new place is the same as the old one, or one is inside the other")
		return
	case errors.Is(err, replay.ErrOldStorageUsed):
		writeProblem(w, http.StatusConflict, "Conflict", "files of the last move are still in the old storage: choose \"Stop using the old storage\" first")
		return
	case errors.Is(err, replay.ErrMoveRunning):
		writeProblem(w, http.StatusConflict, "Conflict", replayMoveRunning)
		return
	case err != nil:
		serviceError(w, err)
		return
	}
	// Now, because the server still runs with that storage. Without the marker, an
	// administrator has to confirm later that it is the right one.
	mark, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	if err := replay.MarkRunning(mark, h.deps.Store.Pool, h.deps.ReplayStore, saved); err != nil {
		reqlog.Failure(w, r, "the storage that is left has no marker", err)
	}
	cancel()
	h.writeReplayStorage(w, r)
}

func (h *handler) loadStoredReplayStorage(w http.ResponseWriter, r *http.Request) (replay.StoredStorage, bool) {
	if h.deps.Store == nil {
		unavailable(w, "replay storage")
		return replay.StoredStorage{}, false
	}
	raw, err := store.InstanceReplayStorage(r.Context(), h.deps.Store)
	if err != nil {
		serviceError(w, err)
		return replay.StoredStorage{}, false
	}
	stored, err := replay.OpenStoredStorage(h.deps.SecretKey, raw)
	if err != nil {
		serviceError(w, err)
		return replay.StoredStorage{}, false
	}
	return stored, true
}

func replayStorageAPI(settings replay.StorageSettings) replayStorageResponse {
	s3 := settings.S3.V
	return replayStorageResponse{
		Backend: settings.Backend,
		Dir:     settings.Dir,
		S3: replay.Value[replayStorageS3Response]{V: replayStorageS3Response{
			Endpoint: s3.Endpoint, Bucket: s3.Bucket, Region: s3.Region, AccessKey: s3.AccessKey, Prefix: s3.Prefix, SecretKeySet: s3.SecretKey != "",
		}, Locked: settings.S3.Locked},
	}
}

func (h *handler) instanceReplayAdmin(w http.ResponseWriter, r *http.Request) bool {
	_, ok := h.instanceReplayAdminID(w, r)
	return ok
}

// instanceReplayEditor also asks for a recent confirmation, except from the API key.
func (h *handler) instanceReplayEditor(w http.ResponseWriter, r *http.Request) (int64, bool) {
	userID, ok := h.instanceReplayAdminID(w, r)
	return userID, ok && h.requireRecentAuth(w, r, authz.Principal{UserID: userID})
}

// instanceReplayAdminID returns the user, or 0 for the API key of the instance.
func (h *handler) instanceReplayAdminID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	if validAdminBearer(r.Header.Get("Authorization"), h.deps.AdminAPIKey) {
		return 0, true
	}
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return 0, false
	}
	allowed, err := h.canViewReplayStorage(r.Context(), principal)
	if err != nil {
		serviceError(w, err)
		return 0, false
	}
	if !allowed {
		writeProblem(w, http.StatusForbidden, "Forbidden", "instance administration is required")
		return 0, false
	}
	return principal.UserID, true
}

func (h *handler) canViewReplayStorage(ctx context.Context, principal authz.Principal) (bool, error) {
	if principal.Role != authz.RoleOwner || h.deps.Store == nil {
		return false, nil
	}
	var oldestOrgID int64
	if err := h.deps.Store.Pool.QueryRow(ctx, `select id from orgs where deleted_at is null order by created_at,id limit 1`).Scan(&oldestOrgID); err != nil {
		return false, err
	}
	return principal.OrgID == oldestOrgID, nil
}

func validAdminBearer(header, key string) bool {
	scheme, credential, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || credential == "" || key == "" {
		return false
	}
	want, got := sha256.Sum256([]byte(key)), sha256.Sum256([]byte(credential))
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}

func (h *handler) replaySitePrincipal(w http.ResponseWriter, r *http.Request) (authz.Principal, coresites.Site, bool) {
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionReplayRead, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
	if !ok || !authorizeSensitiveExport(w, r, principal, site.ID, authz.ActionReplayRead) {
		return authz.Principal{}, coresites.Site{}, false
	}
	if !h.allowHistoricalIdentity(w) {
		return authz.Principal{}, coresites.Site{}, false
	}
	return principal, site, true
}

func encodeReplayCursor(cursor replayCursor) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeReplayCursor(raw string) (replayCursor, bool, error) {
	if raw == "" {
		return replayCursor{}, false, nil
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil {
		return replayCursor{}, false, err
	}
	var cursor replayCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.StartedAt.IsZero() || cursor.SessionID <= 0 {
		return replayCursor{}, false, errors.New("invalid replay cursor")
	}
	return cursor, true, nil
}
