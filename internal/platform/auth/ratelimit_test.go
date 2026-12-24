package auth

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestLoginLimiterRejectedClientDoesNotConsumeAccountBudget(t *testing.T) {
	tests := []struct {
		name  string
		allow func(*loginLimiter, string, string, time.Time) bool
	}{
		{name: "login", allow: (*loginLimiter).allow},
		{name: "password reset", allow: (*loginLimiter).allowReset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limiter := newLoginLimiter()
			now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
			for i := 0; i < 20; i++ {
				if !tt.allow(limiter, fmt.Sprintf("other-%d", i), "flooder", now) {
					t.Fatalf("flooder warm-up attempt %d rejected", i+1)
				}
			}
			if tt.allow(limiter, "victim", "flooder", now) {
				t.Fatal("client over its own limit was allowed")
			}
			for i := 0; i < 5; i++ {
				if !tt.allow(limiter, "victim", fmt.Sprintf("well-behaved-%d", i), now) {
					t.Fatalf("well-behaved client %d lost shared target budget", i+1)
				}
			}
		})
	}
}

func TestLoginLimiterHarnessCapacity(t *testing.T) {
	limiter := newLoginLimiter()
	limiter.setLoginCapacity(50)
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	for attempt := 0; attempt < 50; attempt++ {
		if !limiter.allow("owner@example.test", "worker", now) {
			t.Fatalf("attempt %d rejected before configured capacity", attempt+1)
		}
	}
	if limiter.allow("owner@example.test", "worker", now) {
		t.Fatal("attempt beyond configured capacity was accepted")
	}
}

func TestLoginLimiterPairCannotExhaustSharedAccountBudget(t *testing.T) {
	limiter := newLoginLimiter()
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	for i := 0; i < accountClientCapacity; i++ {
		if !limiter.allow("victim", "attacker", now) {
			t.Fatalf("paired attempt %d rejected", i+1)
		}
	}
	if limiter.allow("victim", "attacker", now) {
		t.Fatal("attacker exceeded its account-client budget")
	}
	for _, client := range []string{"real-device", "another-device", "new-device"} {
		if !limiter.allow("victim", client, now) {
			t.Fatalf("%s was locked out by a different client", client)
		}
	}
}

func TestPruneBucketsEnforcesHardCap(t *testing.T) {
	const hardCap = 4096
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	buckets := make(map[string]bucket, hardCap+17)
	for i := 0; i < hardCap+17; i++ {
		buckets[fmt.Sprintf("key-%05d", i)] = bucket{tokens: 1, last: now.Add(time.Duration(i) * time.Nanosecond)}
	}

	pruneBuckets(buckets, now.Add(30*time.Second))

	if got := len(buckets); got != hardCap {
		t.Fatalf("bucket count = %d, want %d", got, hardCap)
	}
	if _, ok := buckets["key-00000"]; ok {
		t.Fatal("oldest bucket was not evicted")
	}
	if _, ok := buckets[fmt.Sprintf("key-%05d", hardCap+16)]; !ok {
		t.Fatal("newest bucket was evicted")
	}
}

func TestLoginLimiterAccountCeilingSlowsDistributedGuessing(t *testing.T) {
	limiter := newLoginLimiter()
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	for i := 0; i < accountCeilingPerMinute; i++ {
		if !limiter.allow("victim", fmt.Sprintf("client-%d", i), now) {
			t.Fatalf("attempt %d from a distinct client rejected before the ceiling", i+1)
		}
	}
	if limiter.allow("victim", "client-extra", now) {
		t.Fatal("account ceiling did not slow a distributed attack")
	}
	if !limiter.allow("victim", "client-extra", now.Add(2*time.Minute)) {
		t.Fatal("ceiling did not recover after the window")
	}
}

func TestLoginLimiterSingleClientCannotReachAccountCeiling(t *testing.T) {
	limiter := newLoginLimiter()
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 100; i++ {
		limiter.allow("victim", "attacker", now)
	}
	if !limiter.allow("victim", "real-user", now) {
		t.Fatal("one client locked the real user out of the account")
	}
}

func TestSecondFactorLimiterMapIsBounded(t *testing.T) {
	limiter := newSecondFactorLimiter(5, 5*time.Minute, 15*time.Minute)
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	for accountID := int64(1); accountID <= limiterBucketCap+17; accountID++ {
		attemptedAt := now.Add(time.Duration(accountID) * time.Nanosecond)
		attempt, allowed := limiter.begin(accountID, attemptedAt)
		if !allowed {
			t.Fatalf("account %d unexpectedly limited", accountID)
		}
		limiter.failed(attempt, attemptedAt)
	}
	if got := len(limiter.accounts); got != limiterBucketCap {
		t.Fatalf("second-factor account count = %d, want %d", got, limiterBucketCap)
	}
	if _, ok := limiter.accounts[1]; ok {
		t.Fatal("oldest second-factor account was not evicted")
	}
	if _, ok := limiter.accounts[limiterBucketCap+17]; !ok {
		t.Fatal("newest second-factor account was evicted")
	}
}

func TestSecondFactorLimiterReservesConcurrentAttemptBudget(t *testing.T) {
	limiter := newSecondFactorLimiter(5, 5*time.Minute, 15*time.Minute)
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	attempts := make([]*secondFactorAttempt, 5)
	for i := range attempts {
		var allowed bool
		attempts[i], allowed = limiter.begin(42, now)
		if !allowed {
			t.Fatalf("attempt %d rejected before budget was reserved", i+1)
		}
	}
	if _, allowed := limiter.begin(42, now); allowed {
		t.Fatal("sixth concurrent attempt exceeded the account budget")
	}
	limiter.succeeded(attempts[0])
	if _, allowed := limiter.begin(42, now); !allowed {
		t.Fatal("successful concurrent attempt did not reset the account budget")
	}
}

func TestSecondFactorLockIsNeverLongerThanItsLength(t *testing.T) {
	limiter := newSecondFactorLimiter(1, 5*time.Minute, 15*time.Minute)
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	attempt, allowed := limiter.begin(42, now)
	if !allowed || !limiter.failed(attempt, now) {
		t.Fatal("the failure did not lock the account")
	}
	// A request that read the clock before the failure of another one.
	if got := limiter.lockedFor(42, now.Add(-300*time.Millisecond)); got != 15*time.Minute {
		t.Fatalf("lockedFor with an older clock reading = %v, want 15m", got)
	}
	if got := limiter.lockedFor(42, now.Add(time.Minute)); got != 14*time.Minute {
		t.Fatalf("lockedFor after a minute = %v, want 14m", got)
	}
}

func TestLoginLimiterRefundNeverExceedsTheCapacity(t *testing.T) {
	limiter := newLoginLimiter()
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	limiter.refundPair("owner", "client") // nothing was taken
	if len(limiter.accountClient) != 0 {
		t.Fatal("a refund created a bucket")
	}
	if !limiter.allow("owner", "client", now) {
		t.Fatal("first attempt rejected")
	}
	for range 5 {
		limiter.refundPair("owner", "client")
	}
	allowed := 0
	for range 10 {
		if limiter.allow("owner", "client", now) {
			allowed++
		}
	}
	if allowed != accountClientCapacity {
		t.Fatalf("%d attempts, want %d", allowed, accountClientCapacity)
	}
}

func TestLoginLimiterKeepsShortKeysAndSeparateAccounts(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	long := strings.Repeat("a", 1<<20)
	for name, allow := range map[string]func(*loginLimiter, string, string, time.Time) bool{
		"login": (*loginLimiter).allow, "password reset": (*loginLimiter).allowReset,
	} {
		t.Run(name, func(t *testing.T) {
			limiter := newLoginLimiter()
			for _, account := range []string{long + "1", long + "2"} { // differ in the last character only
				for i := range accountClientCapacity + 1 {
					if got, want := allow(limiter, account, "client", now), i < accountClientCapacity; got != want {
						t.Fatalf("attempt %d: %v, want %v", i+1, got, want)
					}
				}
			}
			for _, accounts := range []map[string]bucket{limiter.account, limiter.resetAccount} {
				for key := range accounts {
					if len(key) > 64 {
						t.Errorf("an account key has %d bytes", len(key))
					}
				}
			}
			for _, pairs := range []map[accountClientKey]bucket{limiter.accountClient, limiter.resetAccountClient} {
				for key := range pairs {
					if len(key.account) > 64 {
						t.Errorf("a pair key has %d bytes", len(key.account))
					}
				}
			}
		})
	}
}
