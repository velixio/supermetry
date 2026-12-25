// Package users manages platform user accounts.
package users

import (
	"context"
	"errors"
	"strings"
	"time"

	"supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

var ErrInvalid = errors.New("invalid user")

type Users struct {
	store *store.Store
}

func New(s *store.Store) *Users {
	return &Users{store: s}
}

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func (u *Users) Create(ctx context.Context, email, name, password string) (int64, error) {
	return u.CreateWithDB(ctx, u.store.Pool, email, name, password, time.Now().UTC())
}

// CreateWithDB creates a user through db. It hashes the password first and
// returns crypto.ErrPasswordBusy when it could not; a caller in a transaction
// that other requests can wait on should hash beforehand and use CreateWithHash.
func (u *Users) CreateWithDB(ctx context.Context, db store.DBTX, email, name, password string, now time.Time) (int64, error) {
	if NormalizeEmail(email) == "" || strings.TrimSpace(name) == "" || password == "" {
		return 0, ErrInvalid
	}
	hash, err := crypto.HashPassword(ctx, password)
	if err != nil {
		return 0, err
	}
	return u.CreateWithHash(ctx, db, email, name, hash, now)
}

// CreateWithHash creates a user whose password is already hashed.
func (u *Users) CreateWithHash(ctx context.Context, db store.DBTX, email, name, passwordHash string, now time.Time) (int64, error) {
	email = NormalizeEmail(email)
	name = strings.TrimSpace(name)
	if email == "" || name == "" || passwordHash == "" {
		return 0, ErrInvalid
	}
	return store.CreateUser(ctx, db, email, name, passwordHash, now)
}

// CreateWithoutPassword creates a user that no password opens until one is set
// through a reset.
func (u *Users) CreateWithoutPassword(ctx context.Context, db store.DBTX, email, name string, now time.Time) (int64, error) {
	email = NormalizeEmail(email)
	name = strings.TrimSpace(name)
	if email == "" || name == "" {
		return 0, ErrInvalid
	}
	return store.CreateUserWithoutPassword(ctx, db, email, name, now)
}
