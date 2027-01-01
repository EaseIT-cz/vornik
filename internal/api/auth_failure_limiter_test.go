package api

import (
	"fmt"
	"testing"
	"time"
)

func TestAuthFailureLimiter_LocksOutAfterThreshold(t *testing.T) {
	now := time.Now()
	l := newAuthFailureLimiter(5, time.Minute, 10*time.Minute)
	l.now = func() time.Time { return now }

	ip := "203.0.113.9"
	// 4 failures — still allowed.
	for i := 0; i < 4; i++ {
		l.RecordFailure(ip)
		if ok, _ := l.Allowed(ip); !ok {
			t.Fatalf("locked out after %d failures, want still allowed", i+1)
		}
	}
	// 5th crosses the threshold → locked.
	l.RecordFailure(ip)
	ok, retry := l.Allowed(ip)
	if ok {
		t.Fatal("must be locked out after 5 failures")
	}
	if retry <= 0 || retry > 10*time.Minute {
		t.Errorf("retry-after = %v, want (0, 10m]", retry)
	}

	// A different IP is unaffected.
	if ok, _ := l.Allowed("198.51.100.1"); !ok {
		t.Error("unrelated IP must not be locked")
	}

	// After the lockout elapses, allowed again.
	now = now.Add(11 * time.Minute)
	if ok, _ := l.Allowed(ip); !ok {
		t.Error("must be allowed again after lockout elapses")
	}
}

func TestAuthFailureLimiter_WindowResets(t *testing.T) {
	now := time.Now()
	l := newAuthFailureLimiter(5, time.Minute, 10*time.Minute)
	l.now = func() time.Time { return now }
	ip := "203.0.113.10"

	// 4 failures, then the window lapses → counter resets, no lockout.
	for i := 0; i < 4; i++ {
		l.RecordFailure(ip)
	}
	now = now.Add(2 * time.Minute) // window (1m) elapsed
	l.RecordFailure(ip)            // counts as 1 in a fresh window
	if ok, _ := l.Allowed(ip); !ok {
		t.Fatal("scattered failures across windows must not lock out")
	}
}

func TestAuthFailureLimiter_BoundedWithFreshAddresses(t *testing.T) {
	// GitHub #1651: with a stream of distinct fresh IPs the stale-prune
	// removed nothing, so the map grew without bound past 10000.
	now := time.Now()
	l := newAuthFailureLimiter(5, time.Minute, 10*time.Minute)
	l.now = func() time.Time { return now }
	l.maxBuckets = 100
	for i := 0; i < 150; i++ {
		l.RecordFailure(fmt.Sprintf("198.51.100.%d", i))
	}
	if len(l.buckets) > l.maxBuckets {
		t.Fatalf("buckets = %d, want <= %d", len(l.buckets), l.maxBuckets)
	}
}

// When every address is locked out, the lockouts that end soonest go first.
func TestAuthFailureLimiter_EvictsTheLockoutThatEndsSoonest_1651(t *testing.T) {
	now := time.Now()
	l := newAuthFailureLimiter(1, time.Minute, 10*time.Minute)
	l.now = func() time.Time { return now }
	l.maxBuckets = 10
	for i := 0; i < 11; i++ {
		l.RecordFailure(fmt.Sprintf("203.0.113.%d", i))
		now = now.Add(time.Second)
	}
	if len(l.buckets) != 9 {
		t.Fatalf("buckets = %d, want 9", len(l.buckets))
	}
	for i := 0; i < 11; i++ {
		if ok, _ := l.Allowed(fmt.Sprintf("203.0.113.%d", i)); ok != (i < 2) {
			t.Errorf("address %d: allowed = %v", i, ok)
		}
	}
}

// An entry that ran out makes room, so no fresh one has to go.
func TestAuthFailureLimiter_StaleEntriesGoBeforeFreshOnes_1651(t *testing.T) {
	now := time.Now()
	l := newAuthFailureLimiter(5, time.Minute, 10*time.Minute)
	l.now = func() time.Time { return now }
	l.maxBuckets = 10
	l.RecordFailure("192.0.2.1")
	now = now.Add(30 * time.Second)
	for i := 0; i < 9; i++ {
		l.RecordFailure(fmt.Sprintf("203.0.113.%d", i))
	}
	now = now.Add(31 * time.Second)
	l.RecordFailure("203.0.113.9")
	if _, stale := l.buckets["192.0.2.1"]; stale || len(l.buckets) != 10 {
		t.Fatalf("buckets = %d (stale one kept: %v), want the 10 fresh ones", len(l.buckets), stale)
	}
}

func TestAuthFailureLimiter_LockedBucketsSurviveEviction(t *testing.T) {
	// GitHub #1651: locked addresses keep their lockout when fresh ones
	// push the map over its limit.
	// Repeat: map iteration order is random, so one trial may pass by luck.
	for trial := 0; trial < 20; trial++ {
		now := time.Now()
		l := newAuthFailureLimiter(5, time.Minute, 10*time.Minute)
		l.now = func() time.Time { return now }
		l.maxBuckets = 100
		locked := make([]string, 0, 20)
		for i := 0; i < 20; i++ {
			ip := fmt.Sprintf("203.0.113.%d", i)
			locked = append(locked, ip)
			for j := 0; j < 5; j++ {
				l.RecordFailure(ip)
			}
			if ok, _ := l.Allowed(ip); ok {
				t.Fatalf("trial %d: %s not locked after threshold", trial, ip)
			}
		}
		for i := 0; i < 130; i++ {
			l.RecordFailure(fmt.Sprintf("198.51.100.%d", i))
		}
		if len(l.buckets) > l.maxBuckets {
			t.Fatalf("trial %d: buckets = %d, want <= %d", trial, len(l.buckets), l.maxBuckets)
		}
		for _, ip := range locked {
			if ok, _ := l.Allowed(ip); ok {
				t.Fatalf("trial %d: locked IP %s was evicted, lockout lost", trial, ip)
			}
		}
	}
}

func TestAuthFailureLimiter_NilSafe(t *testing.T) {
	var l *authFailureLimiter
	if ok, _ := l.Allowed("1.2.3.4"); !ok {
		t.Error("nil limiter must allow")
	}
	l.RecordFailure("1.2.3.4") // must not panic
	// empty IP is always allowed (unparseable RemoteAddr).
	l2 := newAuthFailureLimiter(1, time.Minute, time.Minute)
	l2.RecordFailure("")
	if ok, _ := l2.Allowed(""); !ok {
		t.Error("empty IP must be allowed (no key to track)")
	}
}
