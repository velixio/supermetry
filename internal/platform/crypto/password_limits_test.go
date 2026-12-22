package crypto

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestBudgetRefillsAndStaysBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBudget(2)
	for i, want := range []bool{true, true, false} {
		if got := b.Take("key", now); got != want {
			t.Fatalf("take %d = %t, want %t", i+1, got, want)
		}
	}
	if !b.Take("key", now.Add(30*time.Second)) || b.Take("key", now.Add(30*time.Second)) {
		t.Fatal("half a minute must refill exactly one of two")
	}
	for i := range maxBudgetKeys + 100 {
		b.Take(fmt.Sprint(i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(b.entries) > maxBudgetKeys {
		t.Fatalf("entries = %d, want at most %d", len(b.entries), maxBudgetKeys)
	}
}

func TestClientHashBudgetSpansAllWork(t *testing.T) {
	now := time.Unix(1000, 0)
	limits := NewClientLimits(func() time.Time { return now })
	useGate(t, newPasswordGate(1, func(_, _ []byte) []byte { return make([]byte, argonHashBytes) }))
	ctx := WithClientLimits(t.Context(), limits, "client", "")
	for i := range clientHashesPerMinute {
		if _, err := HashPassword(ctx, "password"); err != nil {
			t.Fatalf("hash %d = %v", i+1, err)
		}
	}
	if _, err := VerifyPassword(ctx, UnusablePasswordHash(), "password"); !errors.Is(err, ErrPasswordLimited) || !errors.Is(err, ErrPasswordBusy) {
		t.Fatalf("work beyond the budget error = %v, want ErrPasswordLimited", err)
	}
	if _, err := HashPassword(WithClientLimits(t.Context(), limits, "other", ""), "password"); err != nil {
		t.Fatalf("another client = %v", err)
	}
	if len(limits.queued) != 0 {
		t.Fatalf("queue places still held: %v", limits.queued)
	}
}
