package replay

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// installationKey is the file in the recording storage with the ID of the
	// installation that uses it. It is not below replay/, so that everything that lists
	// recordings, also the move to another storage, passes it by.
	installationKey = "supermetry-installation.txt"
	// installationQuiet is how long the IDs must have been the same before files without
	// an entry are deleted.
	installationQuiet = 7 * 24 * time.Hour
	maxInstallationID = 256
)

// storageOwner is stored in instance_settings under replay_storage_owner.
type storageOwner struct {
	ID    string    `json:"id"`
	Since time.Time `json:"since,omitzero"` // when the storage was first seen with this ID
}

// ownStorage says whether the storage has carried the ID of this database for
// installationQuiet. It gives both an ID where there is none, but never replaces one:
// another installation, or an older database of this one, can use the same storage.
func ownStorage(ctx context.Context, pool *pgxpool.Pool, store BlobStore, now time.Time) (bool, error) {
	owner, err := loadStorageOwner(ctx, pool)
	if err != nil {
		return false, err
	}
	if owner.ID == "" {
		owner = storageOwner{ID: rand.Text()}
		if err := saveStorageOwner(ctx, pool, owner); err != nil {
			return false, err
		}
	}
	stored, err := readInstallationID(ctx, store)
	if errors.Is(err, fs.ErrNotExist) {
		written, err := store.PutIfAbsent(ctx, installationKey, strings.NewReader(owner.ID+"\n"))
		if err != nil {
			return false, fmt.Errorf("write the installation ID to the recording storage: %w", err)
		}
		if !written { // another server was faster; the next run compares
			return false, nil
		}
		owner.Since = now
		if err := saveStorageOwner(ctx, pool, owner); err != nil {
			return false, err
		}
		slog.InfoContext(ctx, "the recording storage now has the ID of this installation; recording files without an entry can be deleted from the given date on, "+
			"when they are older than the retention period of their project. If another installation used this storage before, check the retention periods until then",
			"from", now.Add(installationQuiet).Format(time.DateOnly), "file", installationKey)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the installation ID in the recording storage: %w", err)
	}
	if stored != owner.ID {
		slog.WarnContext(ctx, "recording files without an entry are not deleted: the recording storage has the ID of another installation. "+
			"Check that no other Supermetry server, test copy or older database uses the same folder, or the same bucket and prefix. "+
			"If none does, delete the named file there; the server writes a new one", "file", installationKey)
		if owner.Since.IsZero() {
			return false, nil
		}
		owner.Since = time.Time{}
		return false, saveStorageOwner(ctx, pool, owner)
	}
	if owner.Since.IsZero() {
		owner.Since = now
		return false, saveStorageOwner(ctx, pool, owner)
	}
	return now.Sub(owner.Since) >= installationQuiet, nil
}

func readInstallationID(ctx context.Context, store BlobStore) (string, error) {
	file, err := store.Open(ctx, installationKey)
	if err != nil {
		return "", err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxInstallationID))
	return strings.TrimSpace(string(raw)), err
}

func loadStorageOwner(ctx context.Context, pool *pgxpool.Pool) (storageOwner, error) {
	var raw []byte
	var owner storageOwner
	if err := pool.QueryRow(ctx, `select coalesce(settings->'replay_storage_owner', '{}'::jsonb) from instance_settings where id`).Scan(&raw); err != nil {
		return owner, fmt.Errorf("load the installation ID: %w", err)
	}
	if err := json.Unmarshal(raw, &owner); err != nil {
		return owner, fmt.Errorf("decode the installation ID: %w", err)
	}
	return owner, nil
}

func saveStorageOwner(ctx context.Context, pool *pgxpool.Pool, owner storageOwner) error {
	raw, err := json.Marshal(owner)
	if err != nil {
		return fmt.Errorf("encode the installation ID: %w", err)
	}
	tag, err := pool.Exec(ctx, `
		update instance_settings set settings=jsonb_set(settings, '{replay_storage_owner}', $1::jsonb), updated_at=now() where id`, raw)
	if err != nil {
		return fmt.Errorf("save the installation ID: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("save the installation ID: the instance settings are missing")
	}
	return nil
}
