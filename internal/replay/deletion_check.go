package replay

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// deletionCheckKey is the file that CheckDeletions writes and deletes. Like installationKey it
// is not below replay/, so that nothing takes it for a recording.
const deletionCheckKey = "supermetry-deletion-check.txt"

// CheckDeletions says with an ErrRecordingStorage why a recording could not be deleted now: the
// storage in use does not write, read or delete, it is not known to be the one of this
// installation, or the list of the storages used before cannot be read. An older storage that
// is away is no reason, because its deletions are noted.
func CheckDeletions(ctx context.Context, pool *pgxpool.Pool, store BlobStore, now time.Time) error {
	inUse := InUse(store)
	if inUse == nil {
		return fmt.Errorf("%w: there is none", ErrRecordingStorage)
	}
	if err := RecordDeletions(ctx, pool, inUse); errors.As(err, new(*OldStorageError)) {
		return fmt.Errorf("%w: %w", ErrRecordingStorage, err)
	} else if err != nil {
		return err
	}
	own, err := ownStorage(ctx, pool, Opened(inUse), now)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRecordingStorage, kindError{err})
	}
	if !own {
		return fmt.Errorf("%w: it is not known for long enough to be the one of this installation", ErrRecordingStorage)
	}
	if err := writeAndDelete(ctx, Opened(inUse)); err != nil {
		return fmt.Errorf("%w: %w", ErrRecordingStorage, kindError{err})
	}
	return nil
}

func writeAndDelete(ctx context.Context, store BlobStore) error {
	// A check that was stopped has left it.
	if _, err := store.Delete(ctx, deletionCheckKey); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	text := rand.Text()
	if written, err := store.PutIfAbsent(ctx, deletionCheckKey, strings.NewReader(text)); err != nil {
		return err
	} else if !written {
		return errors.New("the file of the check is there again")
	}
	file, err := store.Open(ctx, deletionCheckKey)
	if err != nil {
		return err
	}
	stored, err := io.ReadAll(io.LimitReader(file, 1024))
	_ = file.Close()
	if err != nil {
		return err
	}
	if string(stored) != text {
		return errors.New("the file of the check has another text")
	}
	if _, err := store.Delete(ctx, deletionCheckKey); err != nil {
		return err
	}
	file, err = store.Open(ctx, deletionCheckKey)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		_ = file.Close()
		return errors.New("a deleted file is still there")
	}
	return err
}
