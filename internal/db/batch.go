package db

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BatchLockTimeout is how long a batch waits for locked rows.
const BatchLockTimeout = 30 * time.Second

const maxSkippedBatches = 10

// Batch changes one batch of rows and returns how many it found and how many of
// them it changed.
type Batch func(ctx context.Context, tx pgx.Tx) (found, changed int64, err error)

// SQLBatch is a batch of one statement, which returns both numbers.
func SQLBatch(sql string, args ...any) Batch {
	return func(ctx context.Context, tx pgx.Tx) (found, changed int64, err error) {
		err = tx.QueryRow(ctx, sql, args...).Scan(&found, &changed)
		return found, changed, err
	}
}

// DrainBatches repeats a batch until it finds nothing. The number changed says
// nothing about the end: a row that another transaction (an issue merge, a
// session flush) moved under the statement is found but skipped, and only the
// next one gets it. Rows that stay locked, or that are skipped again and again,
// are an error, so the caller can try again later. A statement that returns
// no row gives pgx.ErrNoRows.
//
// The lock timeout covers rows only. The rollup lock, which begin may take, is
// held for as long as closing a day takes. committed runs after each batch and
// learns whether it changed any rows.
func DrainBatches(ctx context.Context, pool *pgxpool.Pool, lockTimeout time.Duration, begin func(context.Context, pgx.Tx) error, run Batch, committed func(ctx context.Context, progress bool) error) error {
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
			if err := committed(ctx, changed > 0); err != nil {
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
