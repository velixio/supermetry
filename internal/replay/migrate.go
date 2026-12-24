package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type migrationCheckpoint struct {
	LastKey       string `json:"last_key,omitempty"`
	PendingDelete string `json:"pending_delete,omitempty"`
	Complete      bool   `json:"complete"`
	// Left counts the recordings that stay in the old place, because the new one had a
	// file with the same name or the recording grew during the copy.
	Left int64           `json:"left,omitempty"`
	From json.RawMessage `json:"from,omitempty"`
	To   json.RawMessage `json:"to,omitempty"`
}

func RunMigration(ctx context.Context, pool *pgxpool.Pool, from, to BlobStore) (result error) {
	if pool == nil || from == nil || to == nil {
		return errors.New("replay migration requires a pool and two stores")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire replay migration connection: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtext('supermetry:replay-migration'))`); err != nil {
		return fmt.Errorf("lock replay migration: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, unlockErr := conn.Exec(unlockCtx, `select pg_advisory_unlock(hashtext('supermetry:replay-migration'))`)
		if unlockErr != nil {
			conn.Hijack().Close(unlockCtx)
			result = errors.Join(result, fmt.Errorf("unlock replay migration: %w", unlockErr))
		}
	}()

	checkpoint, err := loadMigrationCheckpoint(ctx, conn)
	if err != nil {
		return err
	}
	if checkpoint.PendingDelete != "" {
		// An older version may have written this for a file that it did not copy: keep it.
		kept, err := blobExists(ctx, from, checkpoint.PendingDelete)
		if err != nil {
			return fmt.Errorf("check replay source: %w", withoutKey{err, checkpoint.PendingDelete})
		}
		if kept && !isCSS(checkpoint.PendingDelete) {
			checkpoint.Left++
		}
		checkpoint.PendingDelete = ""
		if err := saveMigrationCheckpoint(ctx, conn, checkpoint); err != nil {
			return err
		}
	}
	if checkpoint.Complete {
		return nil
	}
	blobs, err := from.List(ctx, "replay")
	if err != nil {
		return fmt.Errorf("list replay blobs for migration: %w", err)
	}
	sort.Slice(blobs, func(i, j int) bool { return blobs[i].Key < blobs[j].Key })
	for _, blob := range blobs {
		key := blob.Key
		if key <= checkpoint.LastKey {
			continue
		}
		// Not every S3 storage honors the condition of PutIfAbsent, so look first.
		exists, err := blobExists(ctx, to, key)
		if err != nil {
			return fmt.Errorf("check replay destination: %w", withoutKey{err, key})
		}
		if exists {
			if err := leaveBlob(ctx, conn, &checkpoint, key); err != nil {
				return err
			}
			continue
		}
		reader, err := from.Open(ctx, key)
		if err != nil {
			return fmt.Errorf("open replay source: %w", withoutKey{err, key})
		}
		copied := &countedReader{Reader: reader}
		stored, putErr := to.PutIfAbsent(ctx, key, copied)
		closeErr := reader.Close()
		if putErr != nil {
			return fmt.Errorf("copy replay blob: %w", withoutKey{putErr, key})
		}
		if closeErr != nil {
			return fmt.Errorf("close replay source: %w", withoutKey{closeErr, key})
		}
		if !stored {
			if err := leaveBlob(ctx, conn, &checkpoint, key); err != nil {
				return err
			}
			continue
		}

		checkpoint.LastKey = key
		checkpoint.PendingDelete = key
		if err := saveMigrationCheckpoint(ctx, conn, checkpoint); err != nil {
			return err
		}
		// A visit that goes on can have added a part since. Without the size, keep it too.
		if size, err := blobSize(ctx, from, key); err != nil || size != copied.bytes {
			if err := leaveBlob(ctx, conn, &checkpoint, key); err != nil {
				return err
			}
			continue
		}
		if _, err := from.Delete(ctx, key); err != nil {
			return fmt.Errorf("delete replay source: %w", withoutKey{err, key})
		}
		checkpoint.PendingDelete = ""
		if err := saveMigrationCheckpoint(ctx, conn, checkpoint); err != nil {
			return err
		}
	}
	checkpoint.Complete = true
	if err := saveMigrationCheckpoint(ctx, conn, checkpoint); err != nil {
		return err
	}
	if checkpoint.Left > 0 {
		slog.WarnContext(ctx, "recordings stay in the old storage, because the new one has files with the same names or they grew during the move", "files", checkpoint.Left)
	}
	return nil
}

// leaveBlob keeps a file in the source: the destination may hold another one or be the
// same place, or the source has grown.
func leaveBlob(ctx context.Context, conn *pgxpool.Conn, checkpoint *migrationCheckpoint, key string) error {
	checkpoint.LastKey = key
	checkpoint.PendingDelete = ""
	if !isCSS(key) {
		checkpoint.Left++
	}
	return saveMigrationCheckpoint(ctx, conn, *checkpoint)
}

// isCSS reports whether the file is a shared style sheet. Its name is the hash of its
// content, so the same name in both places is no conflict.
func isCSS(key string) bool {
	parts := strings.Split(key, "/")
	return len(parts) == 4 && parts[2] == "css"
}

type countedReader struct {
	io.Reader
	bytes int64
}

func (r *countedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytes += int64(n)
	return n, err
}

// withoutKey is an error whose text does not show the key, which has the number of a visit.
type withoutKey struct {
	error
	key string
}

func (e withoutKey) Error() string {
	text := strings.ReplaceAll(e.error.Error(), e.key, "(file)")
	return strings.ReplaceAll(text, filepath.FromSlash(e.key), "(file)")
}

func (e withoutKey) Unwrap() error { return e.error }

func blobSize(ctx context.Context, store BlobStore, key string) (int64, error) {
	sized, ok := store.(interface {
		Size(ctx context.Context, key string) (int64, error)
	})
	if !ok {
		return 0, errors.New("the storage does not tell the size of a file")
	}
	return sized.Size(ctx, key)
}

func blobExists(ctx context.Context, store BlobStore, key string) (bool, error) {
	reader, err := store.Open(ctx, key)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, reader.Close()
}

func loadMigrationCheckpoint(ctx context.Context, conn *pgxpool.Conn) (migrationCheckpoint, error) {
	var raw []byte
	if err := conn.QueryRow(ctx, `
select coalesce(settings->'replay_migration', '{}'::jsonb)
from instance_settings
where id`).Scan(&raw); err != nil {
		return migrationCheckpoint{}, fmt.Errorf("load replay migration checkpoint: %w", err)
	}
	var checkpoint migrationCheckpoint
	if err := json.Unmarshal(raw, &checkpoint); err != nil {
		return migrationCheckpoint{}, fmt.Errorf("decode replay migration checkpoint: %w", err)
	}
	return checkpoint, nil
}

func saveMigrationCheckpoint(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint) error {
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		return fmt.Errorf("encode replay migration checkpoint: %w", err)
	}
	command, err := conn.Exec(ctx, `
update instance_settings
set settings = jsonb_set(settings, '{replay_migration}', $1::jsonb, true)
where id`, raw)
	if err != nil {
		return fmt.Errorf("save replay migration checkpoint: %w", err)
	}
	if command.RowsAffected() != 1 {
		return errors.New("instance settings row is missing")
	}
	return nil
}
