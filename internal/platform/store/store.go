// Package store provides transactional PostgreSQL access for the application
// platform.
package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	Pool *pgxpool.Pool
}

// Tx runs fn in a transaction, committing on nil and rolling back on error.
func (s *Store) Tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, fn)
}

// deadlockAttempts bounds TxRepeat. PostgreSQL takes about a second to find a deadlock.
const deadlockAttempts = 5

// TxRepeat is Tx for a change of several rows that a background writer can lock in another
// order. When PostgreSQL ends the transaction as a deadlock, nothing of it is stored, and it
// runs again. So fn can run several times: it must not do anything outside of tx.
func (s *Store) TxRepeat(ctx context.Context, fn func(pgx.Tx) error) error {
	for attempt := 1; ; attempt++ {
		err := s.Tx(ctx, fn)
		var pgErr *pgconn.PgError
		if attempt >= deadlockAttempts || !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
			return err
		}
	}
}
