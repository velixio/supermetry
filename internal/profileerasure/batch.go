package profileerasure

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	batchLockTimeout  = 30 * time.Second
	maxSkippedBatches = 10
)

// batch changes one batch of rows and returns how many it found and how many of
// them it changed.
type batch func(ctx context.Context, tx pgx.Tx) (found, changed int64, err error)

// sqlBatch is a batch of one statement, which returns both numbers.
func sqlBatch(sql string, args ...any) batch {
	return func(ctx context.Context, tx pgx.Tx) (found, changed int64, err error) {
		err = tx.QueryRow(ctx, sql, args...).Scan(&found, &changed)
		return found, changed, err
	}
}

// drainBatches repeats a batch until it finds nothing. The number changed says
// nothing about the end: a row that another transaction (an issue merge, a
// session flush) moved under the statement is found but skipped, and only the
// next one gets it. Rows that stay locked, or that are skipped again and again,
// are an error, so the request goes back to its queue. A statement that returns
// no row gives pgx.ErrNoRows.
//
// The lock timeout covers rows only. The rollup lock, which begin may take, is
// held for as long as closing a day takes. committed runs after each batch.
func drainBatches(ctx context.Context, pool *pgxpool.Pool, lockTimeout time.Duration, begin func(context.Context, pgx.Tx) error, run batch, committed func(context.Context) error) error {
	for skipped := 0; ; {
		var found, changed int64
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			if begin != nil {
				if err := begin(ctx, tx); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `select set_config('lock_timeout',$1,true)`, strconv.FormatInt(lockTimeout.Milliseconds(), 10)); err != nil {
				return fmt.Errorf("set lock timeout: %w", err)
			}
			found, changed, err = run(ctx, tx)
			return err
		}); err != nil {
			return err
		}
		if committed != nil {
			if err := committed(ctx); err != nil {
				return err
			}
		}
		if found == 0 {
			return nil
		}
		if changed > 0 {
			skipped = 0
			continue
		}
		if skipped++; skipped == maxSkippedBatches {
			return fmt.Errorf("%d rows are still being changed by others", found)
		}
	}
}
