package authz

import (
	"testing"
	"time"
)

// GitHub #1641: claimLimiter.allow filtered expired timestamps out of
// l.hits[keyID] but kept the map entry, so an id whose attempts had all
// expired stayed in the map forever. Touching the map must evict ids
// whose entries are fully expired, at the production limit
// (ClaimAttemptLimit), not only under a forced limit.
func TestClaimLimiter_ExpiredIDLeavesMap(t *testing.T) {
	l := newClaimLimiter()
	now := time.Date(2026, 12, 29, 21, 12, 0, 0, time.UTC)
	l.nowFunc = func() time.Time { return now }

	if !l.allow("akey_old") {
		t.Fatal("first attempt must be allowed")
	}
	if !l.allow("akey_stale") {
		t.Fatal("first attempt must be allowed")
	}
	// akey_mixed gets one attempt now and one inside the next window.
	if !l.allow("akey_mixed") {
		t.Fatal("first attempt must be allowed")
	}

	// Advance past the window so the first attempts expire, then record
	// a fresh attempt for akey_mixed.
	now = now.Add(ClaimAttemptWindow + time.Minute)
	if !l.allow("akey_mixed") {
		t.Fatal("attempt after the window must be allowed")
	}

	// Touching the map (this call) must evict the fully-expired ids,
	// while akey_mixed keeps only its fresh attempt.
	if !l.allow("akey_fresh") {
		t.Fatal("first attempt must be allowed")
	}
	for _, id := range []string{"akey_old", "akey_stale"} {
		if v, present := l.hits[id]; present {
			t.Fatalf("%s must leave hits once all its attempts expired, got %v", id, v)
		}
	}
	if got := l.hits["akey_mixed"]; len(got) != 1 || !got[0].Equal(now) {
		t.Fatalf("akey_mixed must keep only the fresh attempt, got %v", got)
	}
	if got := l.hits["akey_fresh"]; len(got) != 1 {
		t.Fatalf("akey_fresh must have one attempt, got %v", got)
	}
}

// The window still bounds: 10 attempts inside it are allowed, the 11th
// refused, and once the window passes the bucket admits again with only
// the fresh attempt recorded.
func TestClaimLimiter_WindowBoundUnchanged(t *testing.T) {
	l := newClaimLimiter()
	now := time.Date(2026, 12, 29, 21, 12, 0, 0, time.UTC)
	l.nowFunc = func() time.Time { return now }
	for i := 0; i < ClaimAttemptLimit; i++ {
		if !l.allow("akey_target") {
			t.Fatalf("attempt %d must be allowed", i+1)
		}
	}
	if l.allow("akey_target") {
		t.Fatal("the 11th attempt inside the window must be refused")
	}
	now = now.Add(ClaimAttemptWindow + time.Minute)
	if !l.allow("akey_target") {
		t.Fatal("an attempt after the window must be allowed again")
	}
	if got := len(l.hits["akey_target"]); got != 1 {
		t.Fatalf("expired attempts must be filtered, hits=%v", l.hits["akey_target"])
	}
}
