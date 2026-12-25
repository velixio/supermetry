package replay

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// otherInstallation returns a pool of an installation in the same database, with a schema of
// its own.
func otherInstallation(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	const schema = "other_installation"
	if _, err := pool.Exec(t.Context(), `create schema `+schema); err != nil {
		t.Fatal(err)
	}
	config := pool.Config()
	// The test pool sets its schema here too.
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `set search_path to `+schema)
		return err
	}
	other, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	if err := db.Migrate(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	return other
}

// movingServer has one recording to move. copies counts what it has copied.
type movingServer struct {
	*MovingStore
	from, to *DiskStore
	copies   int
	during   func() // called during each copy
}

func newMovingServer(t *testing.T, pool *pgxpool.Pool) *movingServer {
	t.Helper()
	s := &movingServer{from: newMigrationDiskStore(t), to: newMigrationDiskStore(t)}
	putBlobs(t, s.from, "text", firstRecording)
	mustIndex(t, pool, s.from)
	s.MovingStore = s.server(pool)
	return s
}

// server returns another server with the same two storages.
func (s *movingServer) server(pool *pgxpool.Pool) *MovingStore {
	return newMoving(pool, &MoveRequest{}, s.from, hookTaker{s.to, func() {
		s.copies++
		if s.during != nil {
			s.during()
		}
	}})
}

// moveNow runs a move that must not wait for another one.
func moveNow(t *testing.T, who string, server *MovingStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := server.Move(ctx); err != nil {
		t.Errorf("%s: %v", who, err)
	}
}

// tryOldLock takes the lock of the move as servers up to 0.2.0 do, or returns nil.
func tryOldLock(t *testing.T, pool *pgxpool.Pool) (unlock func()) {
	t.Helper()
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got bool
	if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock(hashtext('supermetry:replay-migration'))`).Scan(&got); err != nil {
		t.Error(err)
	}
	if !got {
		conn.Release()
		return nil
	}
	unlock = sync.OnceFunc(func() {
		if _, err := conn.Exec(context.Background(), `select pg_advisory_unlock(hashtext('supermetry:replay-migration'))`); err != nil {
			t.Error(err)
		}
		conn.Release()
	})
	t.Cleanup(unlock) // the pool waits for its connections at the end
	return unlock
}

func noMoveLocksLeft(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var left int
	if err := pool.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d locks are left, %v", left, err)
	}
}

// While one server moves, no other server of the installation does, whether it is new or old.
// Another installation in the same database moves its own files meanwhile. Nobody waits.
func TestOneServerOfAnInstallationMovesFiles(t *testing.T) {
	pool, _ := testpg.New(t)
	otherPool := otherInstallation(t, pool)
	first, other := newMovingServer(t, pool), newMovingServer(t, otherPool)
	second := first.server(pool)
	first.during = func() {
		first.during = nil
		before := first.copies
		moveNow(t, "the second server", second)
		if first.copies != before {
			t.Error("two servers of one installation move files at the same time")
		}
		if unlock := tryOldLock(t, pool); unlock != nil {
			t.Error("an old server can move files beside a new one")
			unlock()
		}
		moveNow(t, "the other installation", other.MovingStore)
		if other.copies != 1 || !finished(t, otherPool) {
			t.Errorf("the other installation has copied %d files", other.copies)
		}
	}
	moveNow(t, "the first server", first.MovingStore)
	if first.copies != 1 || !finished(t, pool) {
		t.Errorf("the first server has copied %d files", first.copies)
	}
	assertBlob(t, t.Context(), first.to, firstRecording, "text")
	assertBlob(t, t.Context(), other.to, firstRecording, "text")
	noMoveLocksLeft(t, pool)
}

// While an old server moves files, a new one leaves them alone and does not wait. The same
// holds if the old server is of another installation, because its lock does not say so.
func TestANewServerLeavesTheMoveToAnOldOne(t *testing.T) {
	pool, _ := testpg.New(t)
	server := newMovingServer(t, pool)
	unlock := tryOldLock(t, pool)
	if unlock == nil {
		t.Fatal("the lock is not free")
	}
	for range 3 {
		moveNow(t, "beside an old server", server.MovingStore)
	}
	if server.copies != 0 || finished(t, pool) {
		t.Errorf("%d files are copied beside an old server", server.copies)
	}
	assertBlob(t, t.Context(), server.from, firstRecording, "text")
	unlock()
	noMoveLocksLeft(t, pool)
	moveNow(t, "after the old server", server.MovingStore)
	if server.copies != 1 || !finished(t, pool) {
		t.Errorf("%d files are copied after the old server", server.copies)
	}
	noMoveLocksLeft(t, pool)
}
