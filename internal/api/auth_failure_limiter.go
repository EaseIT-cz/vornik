package api

import (
	"maps"
	"slices"
	"sync"
	"time"
)

// authFailureLimiter is a per-client-IP brute-force lockout for API-key auth.
// The throughput limiters (PerIPLimiter / APIKeyLimiter) bound request RATE
// but don't react to repeated AUTH FAILURES — so an attacker rotating guesses
// under the rate cap could grind the static admin key. This limiter counts
// consecutive auth failures per IP within a sliding window and locks the IP
// out for a cooldown once the threshold is crossed.
//
// Window-based (no success-reset needed): a legitimate client that fat-fingers
// a few times within the window stays well under the threshold, so it's never
// locked; only a sustained guessing run trips it. Nil-safe — a nil limiter
// disables the lockout (tests / deployments that opt out).
type authFailureLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*authFailureBucket
	maxFailures int
	maxBuckets  int
	window      time.Duration
	lockout     time.Duration
	now         func() time.Time
	lastPrune   time.Time
}

type authFailureBucket struct {
	count       int
	windowStart time.Time
	lockedUntil time.Time
}

// newAuthFailureLimiter builds a limiter. Sensible defaults if args are
// non-positive: 15 failures / 5 min → 15 min lockout.
func newAuthFailureLimiter(maxFailures int, window, lockout time.Duration) *authFailureLimiter {
	if maxFailures <= 0 {
		maxFailures = 15
	}
	if window <= 0 {
		window = 5 * time.Minute
	}
	if lockout <= 0 {
		lockout = 15 * time.Minute
	}
	return &authFailureLimiter{
		buckets:     map[string]*authFailureBucket{},
		maxFailures: maxFailures,
		maxBuckets:  10000,
		window:      window,
		lockout:     lockout,
		now:         time.Now,
	}
}

// Allowed reports whether the IP may attempt auth (false ⇒ currently locked
// out). retryAfter is the remaining lockout when blocked.
func (l *authFailureLimiter) Allowed(ip string) (allowed bool, retryAfter time.Duration) {
	if l == nil || ip == "" {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[ip]
	if b == nil {
		return true, 0
	}
	now := l.now()
	if now.Before(b.lockedUntil) {
		return false, b.lockedUntil.Sub(now)
	}
	return true, 0
}

// RecordFailure registers one auth failure for the IP and locks the IP out
// when the per-window threshold is crossed.
func (l *authFailureLimiter) RecordFailure(ip string) {
	if l == nil || ip == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[ip]
	if b == nil {
		b = &authFailureBucket{windowStart: now}
		l.buckets[ip] = b
	}
	// Already locked — extend nothing; the lockout runs to completion.
	if now.Before(b.lockedUntil) {
		return
	}
	// New window?
	if now.Sub(b.windowStart) > l.window {
		b.count = 0
		b.windowStart = now
	}
	b.count++
	if b.count >= l.maxFailures {
		b.lockedUntil = now.Add(l.lockout)
		b.count = 0
		b.windowStart = now
	}
	// Stale entries go at most once per window, so a stream of failures does
	// not pay a walk of the whole map, under the lock, on every call.
	if now.Sub(l.lastPrune) >= l.window {
		l.lastPrune = now
		for k, v := range l.buckets {
			if now.After(v.lockedUntil) && now.Sub(v.windowStart) > l.window {
				delete(l.buckets, k)
			}
		}
	}
	if len(l.buckets) > l.maxBuckets {
		l.evict(now)
	}
}

// evict takes the map down to 90% of its limit, so the next eviction is a
// tenth of the limit away (GitHub #1651). The oldest addresses that are not
// locked out go first; a locked one goes only when no other is left, the one
// that ends soonest first.
func (l *authFailureLimiter) evict(now time.Time) {
	ips := slices.Collect(maps.Keys(l.buckets))
	slices.SortFunc(ips, func(a, b string) int {
		x, y := l.buckets[a], l.buckets[b]
		xLocked, yLocked := now.Before(x.lockedUntil), now.Before(y.lockedUntil)
		switch {
		case xLocked && yLocked:
			return x.lockedUntil.Compare(y.lockedUntil)
		case xLocked:
			return 1
		case yLocked:
			return -1
		}
		return x.windowStart.Compare(y.windowStart)
	})
	for _, ip := range ips[:len(ips)-l.maxBuckets*9/10] {
		delete(l.buckets, ip)
	}
}
