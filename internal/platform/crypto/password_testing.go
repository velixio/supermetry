package crypto

import (
	"crypto/sha256"
	"testing"
	"time"
)

// SaturatePasswordHashing makes every hash and check in the process fail with
// ErrPasswordBusy at once, until restore is called. It panics outside tests.
// Tests that use it must not run in parallel.
func SaturatePasswordHashing() (restore func()) {
	g := newPasswordGate(0, argon2Key)
	g.wait = 0
	return replaceGate(g)
}

// HookPasswordHashing calls before while holding a slot, ahead of every Argon2
// computation, until restore is called. It panics outside tests. Tests that use
// it must not run in parallel.
func HookPasswordHashing(before func()) (restore func()) {
	return replaceGate(newPasswordGate(maxConcurrentPasswordHashes, func(password, salt []byte) []byte {
		before()
		return argon2Key(password, salt)
	}))
}

// SimulatePasswordHashing replaces Argon2 with a trivial function that calls run
// with the password while holding a slot, and lets callers wait for up to wait,
// until restore is called. Tests can then decide what a computation costs. Only
// hashes made during the simulation can be verified in it. It panics outside
// tests. Tests that use it must not run in parallel.
func SimulatePasswordHashing(wait time.Duration, run func(password string)) (restore func()) {
	g := newPasswordGate(maxConcurrentPasswordHashes, func(password, salt []byte) []byte {
		run(string(password))
		sum := sha256.Sum256(append(append([]byte(nil), salt...), password...))
		return sum[:]
	})
	g.wait = wait
	return replaceGate(g)
}

func replaceGate(g *passwordGate) (restore func()) {
	if !testing.Testing() {
		panic("crypto: the password gate can only be replaced in tests")
	}
	previous := activeGate.Swap(g)
	return func() { activeGate.Store(previous) }
}
