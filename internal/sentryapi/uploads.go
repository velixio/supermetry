package sentryapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/replay"
)

// uploadKind is a kind of uploads that are stored once per organization and checksum.
// Every name of a file has both in it.
type uploadKind struct {
	table string
	// raw is the name of the file itself, if it is kept, and files the folder of what was
	// made from it; %d is the organization, %s the checksum.
	raw, files string
}

var (
	bundleUploads = uploadKind{"app_artifact_bundles", "", "bundles/%d/%s/"}
	difUploads    = uploadKind{"app_dif_uploads", "difs/%d/%s", "difcache/%d/%s/"}
)

// erasedUpload is true for an upload u that only erased projects use, or ones whose erase
// has begun: they cannot be restored. unusedBundle must mean the same.
const erasedUpload = `(exists (select 1 from orgs o where o.id = u.org_id and o.erased_at is not null)
	or (cardinality(u.site_ids) > 0 and not exists (select 1 from sites s where s.id = any(u.site_ids) and s.erased_at is null and s.erasure_started_at is null)))`

// removableUpload is true for an upload u that Sweep removes: one that is erased, or that
// failed before $2. created_at of a failed bundle is the time of the failure. The zero time
// leaves out the failed ones.
const removableUpload = `(u.state in ('ok','error') and (` + erasedUpload + ` or (u.state = 'error' and u.created_at < $2)))`

// lock is taken to create an upload of a debug file, and to delete the files of any upload:
// so the files of a new one are never taken for those of an old one. A bundle needs no lock
// to be created: its insert waits for the row that is being removed.
func (k uploadKind) lock(ctx context.Context, tx pgx.Tx, orgID int64, checksum string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, fmt.Sprintf("%s:%d:%s", k.table, orgID, checksum))
	return err
}

// create stores a new upload with an insert that returns its id. If the organization has
// the checksum already, it returns pgx.ErrNoRows.
func (k uploadKind) create(ctx context.Context, pool *pgxpool.Pool, orgID int64, checksum, insert string, args ...any) (id int64, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := k.lock(ctx, tx, orgID, checksum); err != nil {
			return err
		}
		return tx.QueryRow(ctx, insert, args...).Scan(&id)
	})
	return id, err
}

func (k uploadKind) deleteFiles(ctx context.Context, blobs replay.BlobStore, orgID int64, checksum string) error {
	if k.raw != "" {
		if _, err := blobs.Delete(ctx, fmt.Sprintf(k.raw, orgID, checksum)); err != nil {
			return err
		}
	}
	_, err := blobs.DeletePrefix(ctx, fmt.Sprintf(k.files, orgID, checksum))
	return err
}

// remove deletes the files and the row of an upload, unless it is not removable any more: a
// living project uses it by now, or a failed one is assembled again. A project that joins it
// now waits for the row, and then finds none.
func (k uploadKind) remove(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, id int64, failedBefore time.Time) (removed bool, size int64, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var orgID int64
		var checksum string
		if err := tx.QueryRow(ctx, `select org_id, checksum from `+k.table+` where id=$1`, id).Scan(&orgID, &checksum); err != nil {
			return err
		}
		if err := k.lock(ctx, tx, orgID, checksum); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select u.size from `+k.table+` u where u.id=$1 and `+removableUpload+` for update of u`, id, failedBefore).Scan(&size); err != nil {
			return err
		}
		if err := k.deleteFiles(ctx, blobs, orgID, checksum); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from `+k.table+` where id=$1`, id)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("remove upload %d of %s: %w", id, k.table, err)
	}
	return true, size, nil
}

// removeErased removes the upload with a checksum if only erased projects use it. Someone
// who sends the same file then starts anew: the rows of its files are partly gone.
func (k uploadKind) removeErased(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore, orgID int64, checksum string) error {
	var id int64
	err := pool.QueryRow(ctx, `select u.id from `+k.table+` u where u.org_id=$1 and u.checksum=$2 and u.state in ('ok','error') and `+erasedUpload, orgID, checksum).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		_, _, err = k.remove(ctx, pool, blobs, id, time.Time{})
	}
	return err
}
