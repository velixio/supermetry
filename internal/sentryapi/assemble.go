package sentryapi

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // the upload protocol identifies files by SHA-1
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/apprelease"
	"supermetry/internal/sourcemap"
)

type assembleRequest struct {
	Checksum string   `json:"checksum"`
	Chunks   []string `json:"chunks"`
	Projects []string `json:"projects"`
	Version  string   `json:"version"`
	Dist     string   `json:"dist"`
}

type assembleResponse struct {
	State         string   `json:"state"`
	MissingChunks []string `json:"missingChunks"`
	Detail        *string  `json:"detail"`
}

// assemble reports which chunks of a bundle are missing, or queues assembly
// once all are present. A repeated call adds its projects to the bundle and returns
// the current state.
func (h *Handler) assemble(w http.ResponseWriter, r *http.Request, c *call) {
	var req assembleRequest
	if !readJSON(w, r, &req) {
		return
	}
	req.Checksum = strings.ToLower(req.Checksum)
	if !validSHA1(req.Checksum) || len(req.Chunks) == 0 || len(req.Chunks) > maxChunksPerFile || len(req.Version) > apprelease.MaxLength || len(req.Dist) > 64 || !storable(req.Version, req.Dist) {
		writeDetail(w, http.StatusBadRequest, "invalid assemble request")
		return
	}
	for i, chunk := range req.Chunks {
		req.Chunks[i] = strings.ToLower(chunk)
		if !validSHA1(req.Chunks[i]) {
			writeDetail(w, http.StatusBadRequest, "invalid chunk checksum")
			return
		}
	}
	siteIDs, perr := h.resolveProjects(c, req.Projects)
	if perr != nil {
		writeDetail(w, perr.status, perr.detail)
		return
	}
	// A key without a named project can be limited to projects that are deleted.
	if len(siteIDs) > 0 && h.deps.Sites != nil && !slices.ContainsFunc(siteIDs, func(id int32) bool { _, ok := h.deps.Sites.Site(id); return ok }) {
		writeDetail(w, http.StatusNotFound, "project not found")
		return
	}
	ctx := r.Context()
	if h.knownBundle(w, r, c, req, siteIDs) {
		return
	}
	missing := []string{}
	for _, chunk := range req.Chunks {
		ok, err := h.chunkExists(r, chunk)
		if err != nil {
			serverError(w, r, err)
			return
		}
		if !ok && !contains(missing, chunk) {
			missing = append(missing, chunk)
		}
	}
	if len(missing) > 0 {
		writeJSON(w, r, http.StatusOK, assembleResponse{State: "not_found", MissingChunks: missing})
		return
	}
	bundleSites := siteIDs
	if bundleSites == nil {
		bundleSites = []int32{}
	}
	// A bundle that nobody uses any more is assembled again: its file rows can be gone. So is
	// one that failed; it keeps its projects.
	var id int64
	var again bool
	err := pgx.BeginFunc(ctx, h.deps.Pool, func(tx pgx.Tx) (err error) {
		if len(bundleSites) > 0 { // an empty list stands for all projects
			if bundleSites, err = existingSites(ctx, tx, bundleSites); err != nil {
				return err
			}
			if len(bundleSites) == 0 {
				return errNoProject
			}
		}
		if err := bundleUploads.lock(ctx, tx, c.orgID, req.Checksum); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			insert into app_artifact_bundles as b (org_id, site_ids, release, dist, checksum, chunks)
			values ($1, $2, $3, $4, $5, $6)
			on conflict (org_id, checksum) do update set site_ids=case
					when `+unusedBundle+` then excluded.site_ids
					when b.site_ids='{}' or excluded.site_ids='{}' then '{}'
					else b.site_ids || array(select s from unnest(excluded.site_ids) s where s <> all(b.site_ids)) end, release=excluded.release, dist=excluded.dist,
				chunks=excluded.chunks, state='created', detail=null, size=0, created_at=now()
				where `+unusedBundle+` or `+failedBundle+`
			returning id, xmax <> 0`, c.orgID, bundleSites, req.Version, req.Dist, req.Checksum, req.Chunks).Scan(&id, &again); err != nil || !again {
			return err
		}
		_, err = tx.Exec(ctx, `delete from app_artifact_files where bundle_id=$1`, id)
		return err
	})
	if errors.Is(err, errNoProject) {
		writeDetail(w, http.StatusNotFound, "project not found")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) { // lost a race with an identical request
		if !h.knownBundle(w, r, c, req, siteIDs) {
			serverError(w, r, errors.New("the bundle was removed during the request"))
		}
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	select {
	case h.queue <- id:
		writeJSON(w, r, http.StatusOK, assembleResponse{State: "created", MissingChunks: []string{}})
	default:
		h.dropQueued(ctx, id, again)
		w.Header().Set("Retry-After", "30")
		writeDetail(w, http.StatusServiceUnavailable, "assembly queue is full, retry shortly")
	}
}

// failedBundle is the SQL condition that the assembly of a bundle b failed a while ago. A
// client that waits for the result asks every few seconds, so it still gets the error; a
// later call is a new upload.
const failedBundle = `(b.state = 'error' and b.created_at < now() - interval '1 minute')`

// dropQueued takes back a bundle that found no place in the queue: a new one goes, and one
// that was there before counts as failed, so the next call assembles it. It keeps its
// projects and files. A client that hangs up does not stop this: the row would wait for a
// restart.
func (h *Handler) dropQueued(ctx context.Context, id int64, again bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	statement := `delete from app_artifact_bundles where id=$1`
	if again {
		statement = `update app_artifact_bundles set state='error', detail='the assembly queue was full, upload the bundle again', created_at=now()-interval '2 minutes' where id=$1 and state='created'`
	}
	if _, err := h.deps.Pool.Exec(ctx, statement, id); err != nil {
		slog.Error("sentryapi: take back a bundle without a place in the queue", "bundle", id, "err", err)
	}
}

// bundlePrefix is where the files of a bundle are stored.
func bundlePrefix(orgID int64, checksum string) string {
	return fmt.Sprintf("bundles/%d/%s/", orgID, checksum)
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// knownBundle answers the call if the organization has the bundle already, and
// reports whether it has.
func (h *Handler) knownBundle(w http.ResponseWriter, r *http.Request, c *call, req assembleRequest, siteIDs []int32) bool {
	state, detail, allowed, err := h.bundleState(r.Context(), c, req, siteIDs)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false
	case err != nil:
		serverError(w, r, err)
	case !allowed:
		notFound(w)
	default:
		writeJSON(w, r, http.StatusOK, assembleResponse{State: state, MissingChunks: []string{}, Detail: detail})
	}
	return true
}

// bundleState loads a bundle and makes sure that it covers siteIDs, or the whole
// organization if they are nil; the key may use all of them. It returns pgx.ErrNoRows if
// there is no bundle, or one to assemble again: nobody uses it any more, or it failed. To
// add a project, the key must be allowed to use the whole bundle; if not, allowed is false
// and nothing changes.
func (h *Handler) bundleState(ctx context.Context, c *call, req assembleRequest, siteIDs []int32) (state string, detail *string, allowed bool, err error) {
	tx, err := h.deps.Pool.Begin(ctx)
	if err != nil {
		return "", nil, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var id int64
	var bundleSites []int32
	var release, dist string
	var unused, failed bool
	// Under the lock, saveBundle has written the files, to be copied here, or it reads
	// the projects later, with the new ones.
	if err := tx.QueryRow(ctx, `select id, state, detail, site_ids, release, dist, `+unusedBundle+`, `+failedBundle+` from app_artifact_bundles b where org_id=$1 and checksum=$2 for update`, c.orgID, req.Checksum).Scan(&id, &state, &detail, &bundleSites, &release, &dist, &unused, &failed); err != nil {
		return "", nil, false, err
	}
	if unused {
		return "", nil, false, pgx.ErrNoRows
	}
	if !coversSites(bundleSites, siteIDs) && !c.canUseSites(bundleSites) {
		return "", nil, false, nil
	}
	if failed {
		return "", nil, false, pgx.ErrNoRows
	}
	if err := extendBundle(ctx, tx, id, bundleSites, siteIDs); err != nil {
		return "", nil, false, err
	}
	if req.Version == "" {
		req.Version = release
	}
	if req.Dist == "" && req.Version == release {
		req.Dist = dist
	}
	if state == "ok" && (req.Version != release || req.Dist != dist) {
		if err := registerRelease(ctx, tx, id, req, siteIDs); err != nil {
			return "", nil, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", nil, false, err
	}
	if state == "created" || state == "assembling" {
		detail = nil
	}
	return state, detail, true, nil
}

// Register another release without storing the bundle again. Copy only
// the original file rows, under the same lock as project extension.
func registerRelease(ctx context.Context, tx pgx.Tx, id int64, req assembleRequest, sites []int32) error {
	_, err := tx.Exec(ctx, `
		insert into app_artifact_files(bundle_id, org_id, site_id, debug_id, release, dist, url, type, blob_key, sourcemap_ref, size)
		select f.bundle_id, f.org_id, s.site_id, f.debug_id, $2, $3, f.url, f.type, f.blob_key, f.sourcemap_ref, f.size
		from app_artifact_bundles b join app_artifact_files f on f.bundle_id=b.id and f.release=b.release and f.dist=b.dist
		cross join unnest(coalesce($4::int[], array[null::int])) s(site_id)
		where b.id=$1 and (f.site_id=s.site_id or f.site_id is null)
			and not exists (select 1 from app_artifact_files a where a.bundle_id=b.id and a.release=$2
				and a.dist=$3 and (a.site_id=s.site_id or a.site_id is null))`, id, req.Version, req.Dist, sites)
	return err
}

// coversSites reports whether a bundle has all of the named projects already.
func coversSites(bundleSites, siteIDs []int32) bool {
	if len(siteIDs) == 0 {
		return false
	}
	return len(bundleSites) == 0 || !slices.ContainsFunc(siteIDs, func(site int32) bool { return !slices.Contains(bundleSites, site) })
}

// extendBundle adds the projects that a bundle does not cover, or all projects of the
// organization if siteIDs is nil. Projects that are deleted for good are left out. Files
// that are written already get rows for them; the stored files are the same. If the erase of
// the last project of the bundle starts meanwhile, rows can be missing: then it returns
// pgx.ErrNoRows, as for a bundle that nobody uses.
func extendBundle(ctx context.Context, tx pgx.Tx, id int64, bundleSites, siteIDs []int32) error {
	if len(bundleSites) == 0 {
		return nil // all projects
	}
	const columns = `org_id, debug_id, release, dist, url, type, blob_key, sourcemap_ref, size`
	// Additional release associations belong only to the projects that requested them.
	const original = `bundle_id=$1 and (release,dist)=(select release,dist from app_artifact_bundles where id=$1)`
	if siteIDs == nil {
		if _, err := tx.Exec(ctx, `with old as (delete from app_artifact_files where `+original+` returning *)
			insert into app_artifact_files(bundle_id, `+columns+`) select distinct $1::bigint, `+columns+` from old`, id); err != nil {
			return err
		}
		return setBundleSites(ctx, tx, id, []int32{})
	}
	var added []int32
	for _, site := range siteIDs {
		if !slices.Contains(bundleSites, site) {
			added = append(added, site)
		}
	}
	if len(added) == 0 {
		return nil
	}
	added, err := existingSites(ctx, tx, added)
	if err != nil || len(added) == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into app_artifact_files(bundle_id, site_id, `+columns+`)
		select $1::bigint, s.site_id, f.* from (select distinct `+columns+` from app_artifact_files where `+original+`) f, unnest($2::int[]) s(site_id)`, id, added); err != nil {
		return err
	}
	return setBundleSites(ctx, tx, id, slices.Concat(bundleSites, added))
}

// existingSites returns those of the projects that are not deleted for good.
func existingSites(ctx context.Context, tx pgx.Tx, siteIDs []int32) ([]int32, error) {
	rows, err := tx.Query(ctx, `select id from sites where id=any($1) and erased_at is null and erasure_started_at is null order by id`, siteIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int32])
}

// setBundleSites changes the projects of a bundle if one of the old ones still uses it.
func setBundleSites(ctx context.Context, tx pgx.Tx, id int64, siteIDs []int32) error {
	tag, err := tx.Exec(ctx, `update app_artifact_bundles b set site_ids=$2 where id=$1 and not `+unusedBundle, id, siteIDs)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

// fail records why a bundle was not assembled. The time in created_at is then the time of
// the failure, see failedBundle.
func (h *Handler) fail(ctx context.Context, id int64, detail string) {
	if len(detail) > 300 {
		detail = detail[:300]
	}
	if _, err := h.deps.Pool.Exec(ctx, `update app_artifact_bundles set state='error', detail=$2, created_at=now() where id=$1 and state<>'ok'`, id, detail); err != nil {
		slog.Error("sentryapi: record assemble failure", "bundle", id, "err", err)
	}
}

// assembleBundle concatenates the chunks into a temp file, verifies the
// checksum, parses the bundle within its caps and stores each file as its own
// blob so a lookup reads one object.
func (h *Handler) assembleBundle(ctx context.Context, id int64) {
	var orgID int64
	var chunks []string
	var checksum, release, dist string
	err := h.deps.Pool.QueryRow(ctx, `update app_artifact_bundles set state='assembling' where id=$1 and state<>'ok' returning org_id, checksum, release, dist, chunks`, id).Scan(&orgID, &checksum, &release, &dist, &chunks)
	if errors.Is(err, pgx.ErrNoRows) {
		return // removed, or another server has assembled it
	}
	if err != nil {
		slog.Error("sentryapi: load bundle", "bundle", id, "err", err)
		return
	}
	tmp, size, sum, err := h.concatChunks(ctx, "bundle-*.zip", chunks, h.deps.Caps.MaxTotal+chunkSize)
	switch {
	case errors.Is(err, errChunkMissing):
		h.fail(ctx, id, "a chunk is missing, upload the bundle again")
		return
	case errors.Is(err, errTooLarge):
		h.fail(ctx, id, "bundle exceeds the size limit")
		return
	case err != nil:
		h.fail(ctx, id, "storage unavailable")
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if sum != checksum {
		h.fail(ctx, id, "chunks do not match the bundle checksum")
		return
	}
	var used int64
	if err := h.deps.Pool.QueryRow(ctx, `select (select coalesce(sum(size),0) from app_artifact_bundles where org_id=$1 and state='ok') + (select coalesce(sum(size),0) from app_dif_uploads where org_id=$1 and state='ok')`, orgID).Scan(&used); err != nil {
		h.fail(ctx, id, "storage unavailable")
		return
	}
	if used+size > h.deps.OrgCapBytes {
		h.fail(ctx, id, fmt.Sprintf("organization source map storage limit reached: %d of %d bytes used, this bundle needs %d more; delete all copies of unused debug files in Settings > Symbols or raise SUPERMETRY_SENTRY_ORG_CAP", used, h.deps.OrgCapBytes, size))
		return
	}
	bundle, err := sourcemap.ParseBundle(tmp, size, h.deps.Caps)
	if err != nil {
		h.fail(ctx, id, "invalid artifact bundle: "+shownFileError(ctx, id, err))
		return
	}
	if release == "" {
		release = bundle.Release
	}
	if dist == "" {
		dist = bundle.Dist
	}
	prefix := bundlePrefix(orgID, checksum)
	var files []storedFile
	for _, f := range bundle.Files {
		clean := path.Clean("/" + f.Path)[1:]
		if clean == "" || strings.Contains(clean, "..") {
			continue
		}
		data, err := bundle.ReadFile(f.Path)
		if err != nil {
			h.fail(ctx, id, "invalid artifact bundle: "+shownFileError(ctx, id, err))
			return
		}
		key := prefix + clean
		if _, err := h.deps.Blobs.PutIfAbsent(ctx, key, bytes.NewReader(data)); err != nil {
			h.fail(ctx, id, "storage unavailable")
			return
		}
		files = append(files, storedFile{f, key})
	}
	if err := h.saveBundle(ctx, id, orgID, size, release, dist, files); err != nil {
		h.fail(ctx, id, "storage unavailable")
	}
}

type storedFile struct {
	file sourcemap.BundleFile
	key  string
}

// saveBundle writes the file rows of a bundle and marks it as ready. It reads the
// projects under a lock: a call can have added one during the assembly. If another server
// has saved the bundle already, it changes nothing.
func (h *Handler) saveBundle(ctx context.Context, id, orgID, size int64, release, dist string, files []storedFile) error {
	tx, err := h.deps.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var siteIDs []int32
	var state string
	if err := tx.QueryRow(ctx, `select site_ids, state from app_artifact_bundles where id=$1 for update`, id).Scan(&siteIDs, &state); err != nil {
		return err
	}
	if state == "ok" {
		return nil
	}
	targets := []*int32{nil} // all projects
	if len(siteIDs) > 0 {
		// Projects that are deleted for good get no rows, also if no other one is left.
		existing, err := existingSites(ctx, tx, siteIDs)
		if err != nil {
			return err
		}
		targets = targets[:0]
		for i := range existing {
			targets = append(targets, &existing[i])
		}
	}
	batch := &pgx.Batch{}
	for _, r := range files {
		var debugID *string
		if d := sourcemap.NormalizeDebugID(r.file.DebugID); d != "" {
			debugID = &d
		}
		for _, site := range targets {
			batch.Queue(`insert into app_artifact_files(bundle_id, org_id, site_id, debug_id, release, dist, url, type, blob_key, sourcemap_ref, size)
				values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, id, orgID, site, debugID, release, dist, r.file.URL, r.file.Type, r.key, r.file.SourceMapRef, int64(r.file.Size))
		}
	}
	if err := sendBatch(ctx, tx, batch); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update app_artifact_bundles set state='ok', detail=null, size=$2, release=$3, dist=$4 where id=$1`, id, size, release, dist); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func sendBatch(ctx context.Context, tx pgx.Tx, batch *pgx.Batch) error {
	if batch.Len() == 0 {
		return nil
	}
	br := tx.SendBatch(ctx, batch)
	for i := 0; i < batch.Len(); i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	return br.Close()
}

var (
	errNoProject    = errors.New("no project is left")
	errChunkMissing = errors.New("a chunk is missing")
	errTooLarge     = errors.New("assembled file exceeds the size limit")
)

// concatChunks writes the chunks, in order, to a new temp file and returns it
// with its size and SHA-1. It stops reading as soon as the total passes max, so
// a hostile chunk list never costs more than max bytes of disk. The caller
// closes and removes the file (also on a non-nil error the file is already gone).
func (h *Handler) concatChunks(ctx context.Context, pattern string, chunks []string, max int64) (*os.File, int64, string, error) {
	if h.deps.TempDir != "" {
		_ = os.MkdirAll(h.deps.TempDir, 0o700)
	}
	tmp, err := os.CreateTemp(h.deps.TempDir, pattern)
	if err != nil {
		return nil, 0, "", err
	}
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }
	hash := sha1.New() //nolint:gosec // the upload protocol identifies files by SHA-1
	var size int64
	for _, chunk := range chunks {
		rc, err := h.deps.Blobs.Open(ctx, chunkKey(chunk))
		if err != nil {
			cleanup()
			if errors.Is(err, fs.ErrNotExist) {
				return nil, 0, "", errChunkMissing
			}
			return nil, 0, "", err
		}
		n, err := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(rc, chunkSize+1))
		_ = rc.Close()
		size += n
		if err != nil {
			cleanup()
			return nil, 0, "", err
		}
		if n > chunkSize || size > max {
			cleanup()
			return nil, 0, "", errTooLarge
		}
	}
	return tmp, size, hex.EncodeToString(hash.Sum(nil)), nil
}
