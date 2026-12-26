package dbretry_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/testpg"
)

func onceFixture(t *testing.T) (direct, linked *pgxpool.Pool, link *testpg.Link) {
	t.Helper()
	direct, _ = testpg.New(t)
	if _, err := direct.Exec(t.Context(), `create table once_rows(n int)`); err != nil {
		t.Fatal(err)
	}
	linked, link = testpg.Linked(t, direct)
	return direct, linked, link
}

func insertOne(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
	_, err := tx.Exec(ctx, `insert into once_rows values (1)`)
	return &dbretry.Sample{SQL: `select exists(select 1 from once_rows where n=$1)`, Args: []any{1}}, err
}

func rowsStored(t *testing.T, pool *pgxpool.Pool) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select count(*) from once_rows`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOnceKnowsThatALostAnswerWasACommit(t *testing.T) {
	direct, linked, link := onceFixture(t)
	link.Cut(testpg.Commit)
	err := dbretry.Once{Pool: linked}.Do(t.Context(), t.Context(), insertOne)
	if n := rowsStored(t, direct); err != nil || n != 1 || link.Cuts() != 1 {
		t.Errorf("%v, %d rows, %d cuts", err, n, link.Cuts())
	}
}

// The connection breaks before the commit, and the attempt has no time left when the
// database is back.
func TestOnceKnowsThatNothingWasCommitted(t *testing.T) {
	direct, linked, link := onceFixture(t)
	attempt, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := dbretry.Once{Pool: linked}.Do(attempt, t.Context(), func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		sample, err := insertOne(ctx, tx)
		link.Set(true)
		time.AfterFunc(1500*time.Millisecond, func() { link.Set(false) })
		return sample, err
	})
	if n := rowsStored(t, direct); err == nil || !dbretry.Away(err) || n != 0 {
		t.Errorf("%v, %d rows", err, n)
	}
}

// A deletion can take the row between the commit and the question. The batch must not be
// stored again for that, because it has rows of others too.
func TestOnceDoesNotNeedTheRow(t *testing.T) {
	direct, linked, link := onceFixture(t)
	link.Cut(testpg.Commit)
	err := dbretry.Once{Pool: linked}.Do(t.Context(), t.Context(), func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		_, err := insertOne(ctx, tx)
		return &dbretry.Sample{SQL: `select false`}, err
	})
	if n := rowsStored(t, direct); err != nil || n != 1 || link.Cuts() != 1 {
		t.Errorf("%v, %d rows, %d cuts", err, n, link.Cuts())
	}
}

func TestOnceEndsWithTheWork(t *testing.T) {
	_, linked, link := onceFixture(t)
	work, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	began := time.Now()
	err := dbretry.Once{Pool: linked}.Do(work, work, func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		sample, err := insertOne(ctx, tx)
		link.Set(true)
		return sample, err
	})
	if took := time.Since(began); err == nil || !dbretry.Away(err) || took > 5*time.Second {
		t.Errorf("%v after %s", err, took)
	}
}

// The database notices a client behind a dead path, and only in this transaction.
func TestTransactionsEndWhenTheirClientIsSilent(t *testing.T) {
	pool, _ := testpg.New(t)
	const sql = `select current_setting('idle_in_transaction_session_timeout'), current_setting('tcp_user_timeout'), version() like '%linux%'`
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var before, idle, user string
	var linux bool
	if err := conn.QueryRow(t.Context(), sql).Scan(&before, &user, &linux); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer dbretry.Rollback(tx)
	if err := db.LimitSilence(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), sql).Scan(&idle, &user, &linux); err != nil || idle != "10s" || linux && user != "25000" {
		t.Errorf("idle %s, unanswered %s, %v", idle, user, err)
	}
	dbretry.Rollback(tx)
	if err := conn.QueryRow(t.Context(), sql).Scan(&idle, &user, &linux); err != nil || idle != before {
		t.Errorf("afterwards: idle %s, want %s, %v", idle, before, err)
	}
}

// A stop asks at once what became of a commit, and then again within half a second, so that
// it hears the answer when the database is back.
func TestOnceAsksSoonAfterTheDatabaseIsBack(t *testing.T) {
	for name, tt := range map[string]struct{ stop, back time.Duration }{
		"back during the stop":      {0, 1700 * time.Millisecond},                       // growing pauses would ask after 1.5 s and 3.1 s
		"back when the stop begins": {3400 * time.Millisecond, 3300 * time.Millisecond}, // after 3.1 s and 6.3 s
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			direct, linked, link := onceFixture(t)
			running, stop := context.WithCancel(t.Context())
			defer stop()
			work, end := dbretry.Outlast(running, 20*time.Second)
			defer end()
			tries := dbretry.Tries{Stopping: running.Done()}
			attempt, done := tries.Begin(work, 15*time.Second)
			defer done()
			var back time.Time
			link.CutOff(testpg.Commit)
			err := dbretry.Once{Pool: linked}.Do(attempt, work, func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
				sample, err := insertOne(ctx, tx)
				back = time.Now().Add(max(tt.back, tt.stop))
				time.AfterFunc(tt.stop, stop)
				time.AfterFunc(tt.back, func() { link.Set(false) })
				return sample, err
			})
			late := time.Since(back)
			if n := rowsStored(t, direct); err != nil || n != 1 || late > time.Second {
				t.Errorf("%v, %d rows, %s after it was back", err, n, late)
			}
		})
	}
}
