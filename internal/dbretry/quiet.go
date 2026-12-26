package dbretry

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

// commitGrace is how much longer than its context a commit may wait for its answer.
const commitGrace = time.Second

// periodicLimit is how long a periodic write may take; the next one goes on with what is left.
const periodicLimit = 30 * time.Second

// Add runs a write that adds to rows, and that its caller repeats after an error.
//
// The commit is a message of its own. Without that, a statement whose client gave up would
// still be stored once the database gets to it, and then the next try adds the same again. A
// connection that falls silent before the commit does not keep the rows locked for long: the
// next try waits for them.
//
// That wait often ends together with the time of the try that waits. So a commit that was sent
// may take a little longer than ctx: if its answer were not heard, the next try would add again.
func Add(ctx context.Context, pool *pgxpool.Pool, write func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, db.QuietTx)
	if err != nil {
		return err
	}
	defer Rollback(tx)
	if err := write(tx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	commit, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(commitGrace, cancel) })()
	return tx.Commit(commit)
}

// Within runs a periodic write, which does not wait for a connection that stays silent.
func Within(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, periodicLimit)
	defer cancel()
	return write(ctx)
}
