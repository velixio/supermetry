package crypto

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	// maxConcurrentPasswordHashes caps Argon2 work across the whole process.
	// Each computation allocates argonMemory (64 MiB), and a finished buffer
	// lingers until the garbage collector runs, so a slot can add well over
	// 64 MiB to peak memory. One slot leaves room for the rest of the server on
	// a 512 MiB host. A second would add little speed on the one or two cores
	// such a host has, because one computation already uses argonThreads.
	maxConcurrentPasswordHashes = 1

	// passwordHashWait is how long a caller waits before its computation starts.
	// It absorbs a short burst without holding requests open for long.
	passwordHashWait = 2 * time.Second
)

// ErrPasswordBusy means no password was hashed or checked because all slots
// stayed in use, or because the context ended first. It says nothing about the
// password: callers must report a temporary failure, not a wrong password.
var ErrPasswordBusy = errors.New("password hashing is busy")

type passwordGate struct {
	slots  chan struct{}
	wait   time.Duration
	derive func(password, salt []byte) []byte
}

func newPasswordGate(slots int, derive func(password, salt []byte) []byte) *passwordGate {
	return &passwordGate{slots: make(chan struct{}, slots), wait: passwordHashWait, derive: derive}
}

func argon2Key(password, salt []byte) []byte {
	return argon2.IDKey(password, salt, argonTime, argonMemory, argonThreads, argonHashBytes)
}

// activeGate is the only path to Argon2 in the process. Only tests replace it;
// see password_testing.go.
var activeGate atomic.Pointer[passwordGate]

func init() { activeGate.Store(newPasswordGate(maxConcurrentPasswordHashes, argon2Key)) }

// key derives a key once the client of ctx has a place in the queue and a slot
// is free. Both waits together last at most g.wait. Requests in the queue are
// served in order of arrival.
func (g *passwordGate) key(ctx context.Context, password string, salt []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPasswordBusy, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, g.wait)
	defer cancel()
	leave, err := enterQueue(waitCtx)
	if errors.Is(err, ErrPasswordLimited) {
		return nil, err
	}
	if err != nil {
		return nil, busyError(ctx)
	}
	defer leave()
	select {
	case g.slots <- struct{}{}:
	case <-waitCtx.Done():
		return nil, busyError(ctx)
	}
	defer func() { <-g.slots }()
	return g.derive([]byte(password), salt), nil
}

// busyError is ErrPasswordBusy, joined with the reason when ctx itself ended.
func busyError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrPasswordBusy, err)
	}
	return ErrPasswordBusy
}
