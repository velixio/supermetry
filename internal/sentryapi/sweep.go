package sentryapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/replay"
)

// ChunkGrace is how long an unreferenced chunk blob is kept. An upload stores
// chunks before the assemble call that references them, so a younger blob may
// belong to an upload in flight.
const ChunkGrace = 24 * time.Hour

// sweepLimit is how many uploads are read at once.
const sweepLimit = 1000

// FailedBundleAge is how long a bundle that could not be assembled is kept. Its chunks and
// the files that were stored before the failure take space, but no project can use them. An
// upload after that starts anew.
const FailedBundleAge = 7 * 24 * time.Hour

// SweepResult counts what one sweep removed.
type SweepResult struct {
	Bundles     int
	DIFs        int
	Chunks      int
	ChunkBytes  int64
	BundleBytes int64
}

// Sweep removes artifact data nothing can reach any more:
//
//  1. bundles whose organization was erased, or whose projects were all
//     erased, with their file index rows (by cascade) and per-file blobs, and
//     bundles whose assembly failed more than FailedBundleAge ago;
//  2. debug file uploads whose organization was erased, or whose projects were
//     all erased, with their raw and cache blobs;
//  3. raw and cache blobs of debug files without an upload, older than grace;
//  4. chunk blobs that no bundle or debug file row lists and that are older
//     than grace.
//
// A step that fails does not hold up the others.
//
// A bundle row keeps its chunks referenced from the moment the assemble call
// creates it, so created and assembling bundles protect their chunks, and the
// grace period covers chunks uploaded before that call. It is safe to run on
// several instances at once: deletes are idempotent.
func Sweep(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, now time.Time, grace time.Duration) (SweepResult, error) {
	var res SweepResult
	if blobs == nil {
		return res, nil
	}
	err := errors.Join(
		sweepUploads(ctx, pool, blobs, now.Add(-FailedBundleAge), &res),
		sweepLostFiles(ctx, pool, blobs, now, grace),
		sweepChunks(ctx, pool, blobs, now, grace, &res),
	)
	if res.Bundles > 0 || res.DIFs > 0 || res.Chunks > 0 {
		slog.Info("sentryapi: swept artifact storage", "bundles", res.Bundles, "debug_files", res.DIFs, "chunks", res.Chunks, "chunk_bytes", res.ChunkBytes)
	}
	return res, err
}

// unusedBundle is the SQL condition that a finished bundle b belongs to an erased
// organization or only to erased projects. It must mean the same as erasedUpload.
const unusedBundle = `(b.state in ('ok','error') and (
	exists (select 1 from orgs o where o.id = b.org_id and o.erased_at is not null)
	or (cardinality(b.site_ids) > 0
	    and not exists (select 1 from sites s where s.id = any(b.site_ids) and s.erased_at is null and s.erasure_started_at is null))))`

// SweepErased removes what erased organizations and projects uploaded, for an erase. The
// chunks go with the next Sweep.
func SweepErased(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore) error {
	if blobs == nil {
		return nil
	}
	return sweepUploads(ctx, pool, blobs, time.Time{}, &SweepResult{})
}

// sweepUploads removes the uploads of erased organizations and projects, and the bundles
// that failed before failedBundles. Debug files that failed stay.
func sweepUploads(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, failedBundles time.Time, res *SweepResult) error {
	var failed error
	for _, kind := range []struct {
		uploads      uploadKind
		failedBefore time.Time
		removed      *int
	}{{bundleUploads, failedBundles, &res.Bundles}, {difUploads, time.Time{}, &res.DIFs}} {
		for last, more := int64(0), true; more; {
			ids, err := listIDs(ctx, pool, `select u.id from `+kind.uploads.table+` u where u.id > $1 and `+removableUpload+` order by u.id limit $3`, last, kind.failedBefore, sweepLimit)
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("list orphans of %s: %w", kind.uploads.table, err))
				break
			}
			for _, id := range ids {
				last = id
				removed, size, err := kind.uploads.remove(ctx, pool, blobs, id, kind.failedBefore)
				if err != nil {
					failed = errors.Join(failed, err)
					if ctx.Err() != nil {
						return failed
					}
				}
				if removed {
					*kind.removed++
					res.BundleBytes += size
				}
			}
			more = len(ids) == sweepLimit
		}
	}
	return failed
}

// sweepLostFiles removes files of debug file uploads that have no upload any more: an
// earlier release erased the rows that named the caches, and a delete can fail halfway.
// Files younger than grace can belong to a delete or an upload that is still running.
func sweepLostFiles(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, now time.Time, grace time.Duration) error {
	type upload struct {
		org int64
		sum string
	}
	found := map[upload]bool{} // whether all of its files are old
	for _, prefix := range []string{"difs/", "difcache/"} {
		visit := func(b replay.BlobInfo) error {
			parts := strings.Split(strings.TrimPrefix(b.Key, prefix), "/")
			if len(parts) < 2 || !validSHA1(parts[1]) {
				return nil
			}
			org, err := strconv.ParseInt(parts[0], 10, 64)
			if err != nil {
				return nil
			}
			u := upload{org, parts[1]}
			old, seen := found[u]
			found[u] = b.Modified.Before(now.Add(-grace)) && (old || !seen)
			return nil
		}
		if err := walk(ctx, blobs, prefix, visit); err != nil {
			return fmt.Errorf("list files of debug files: %w", err)
		}
	}
	// The uploads are read after the files, so one that came in between is among them.
	rows, err := pool.Query(ctx, `select org_id, checksum from app_dif_uploads`)
	if err != nil {
		return fmt.Errorf("list debug file uploads: %w", err)
	}
	var u upload
	if _, err := pgx.ForEachRow(rows, []any{&u.org, &u.sum}, func() error { delete(found, u); return nil }); err != nil {
		return fmt.Errorf("list debug file uploads: %w", err)
	}
	var failed error
	for u, old := range found {
		if !old {
			continue
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// Nobody can create the upload until the files are gone.
			if err := difUploads.lock(ctx, tx, u.org, u.sum); err != nil {
				return err
			}
			var exists bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from app_dif_uploads where org_id=$1 and checksum=$2)`, u.org, u.sum).Scan(&exists); err != nil || exists {
				return err
			}
			return difUploads.deleteFiles(ctx, blobs, u.org, u.sum)
		}); err != nil {
			failed = errors.Join(failed, fmt.Errorf("delete files without an upload: %w", err))
			if ctx.Err() != nil {
				return failed
			}
		}
	}
	return failed
}

func walk(ctx context.Context, blobs replay.BlobStore, prefix string, visit func(replay.BlobInfo) error) error {
	if w, ok := blobs.(replay.BlobWalker); ok {
		return w.Walk(ctx, prefix, visit)
	}
	list, err := blobs.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, b := range list {
		if err := visit(b); err != nil {
			return err
		}
	}
	return nil
}

func sweepChunks(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, now time.Time, grace time.Duration, res *SweepResult) error {
	cutoff := now.Add(-grace)
	type candidate struct {
		sha  string
		size int64
	}
	var old []candidate
	visit := func(b replay.BlobInfo) error {
		sha, ok := strings.CutPrefix(b.Key, "chunks/")
		if ok && validSHA1(sha) && b.Modified.Before(cutoff) {
			old = append(old, candidate{sha, b.Size})
		}
		return nil
	}
	if err := walk(ctx, blobs, "chunks/", visit); err != nil {
		return fmt.Errorf("list chunks: %w", err)
	}
	if len(old) == 0 {
		return nil
	}
	// Read the references after the listing, so a bundle created while the
	// store was being listed still protects its chunks.
	refs := map[string]struct{}{}
	rows, err := pool.Query(ctx, `select unnest(chunks) from app_artifact_bundles union select unnest(chunks) from app_dif_uploads`)
	if err != nil {
		return fmt.Errorf("list chunk references: %w", err)
	}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return fmt.Errorf("scan chunk reference: %w", err)
		}
		refs[c] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list chunk references: %w", err)
	}
	for _, c := range old {
		if _, held := refs[c.sha]; held {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := blobs.Delete(ctx, chunkKey(c.sha)); err != nil {
			return fmt.Errorf("delete chunk: %w", err)
		}
		res.Chunks++
		res.ChunkBytes += c.size
	}
	return nil
}

// RemoteSymbolsNegativeTTL is how long a missing or failed remote symbol lookup
// is remembered before its row is dropped: the retry times (24 h and 1 h) are
// far shorter, this only bounds the table.
const RemoteSymbolsNegativeTTL = 7 * 24 * time.Hour

// SweepRemoteSymbols keeps the global remote symbol cache (app_remote_symbols
// and its blobs) within maxBytes: negative rows older than
// RemoteSymbolsNegativeTTL go first, then the least recently used positive
// rows until the cached bytes fit. It returns the number of cached symbol
// files evicted. Safe to run on several instances at once.
func SweepRemoteSymbols(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, now time.Time, maxBytes int64) (int, error) {
	if blobs == nil || maxBytes <= 0 {
		return 0, nil
	}
	if _, err := pool.Exec(ctx, `delete from app_remote_symbols where state <> 'ok' and fetched_at < $1`, now.Add(-RemoteSymbolsNegativeTTL)); err != nil {
		return 0, fmt.Errorf("delete stale negative remote symbols: %w", err)
	}
	var total int64
	if err := pool.QueryRow(ctx, `select coalesce(sum(size), 0) from app_remote_symbols where state = 'ok'`).Scan(&total); err != nil {
		return 0, fmt.Errorf("sum remote symbols: %w", err)
	}
	evicted := 0
	for total > maxBytes {
		rows, err := pool.Query(ctx, `
			select source, debug_file, debug_id, coalesce(cache_key, ''), size
			from app_remote_symbols where state = 'ok'
			order by last_used_at, source, debug_file, debug_id
			limit 100`)
		if err != nil {
			return evicted, fmt.Errorf("list remote symbols: %w", err)
		}
		type victim struct {
			source, file, id, key string
			size                  int64
		}
		var victims []victim
		for rows.Next() {
			var v victim
			if err := rows.Scan(&v.source, &v.file, &v.id, &v.key, &v.size); err != nil {
				rows.Close()
				return evicted, fmt.Errorf("scan remote symbol: %w", err)
			}
			victims = append(victims, v)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return evicted, fmt.Errorf("list remote symbols: %w", err)
		}
		if len(victims) == 0 {
			break
		}
		for _, v := range victims {
			if total <= maxBytes {
				break
			}
			// Row first: a lookup racing the sweep then misses and refetches
			// instead of being handed a key whose blob is about to vanish.
			if _, err := pool.Exec(ctx, `delete from app_remote_symbols where source = $1 and debug_file = $2 and debug_id = $3`, v.source, v.file, v.id); err != nil {
				return evicted, fmt.Errorf("evict remote symbol: %w", err)
			}
			if v.key != "" {
				if _, err := blobs.Delete(ctx, v.key); err != nil {
					return evicted, fmt.Errorf("delete remote symbol blob: %w", err)
				}
			}
			total -= v.size
			evicted++
		}
	}
	if evicted > 0 {
		slog.Info("sentryapi: evicted remote symbols", "files", evicted, "bytes_left", total)
	}
	return evicted, nil
}
