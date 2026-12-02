package api

import (
	"net/http/httptest"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/ratelimit"
)

// freezeRateLimitClock pins the limiter's clock to one instant for the test,
// so a burst is counted without refills however slow the runner is (#970).
func freezeRateLimitClock(t *testing.T) {
	t.Helper()
	fixed := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	prev := rateLimitNow
	rateLimitNow = func() time.Time { return fixed }
	t.Cleanup(func() { rateLimitNow = prev })
}

// GitHub #970, found at e2e-lane (main's push CI, run 46576726602, and the
// full CI on 36bb446ac, run 46807134299): the #847/#792 burst tests read the
// wall clock, so a slow runner refilled a token mid-test and a burst of 50
// admitted 51. The limiter now reads rateLimitNow.
func TestRateLimitClock970_TheLimiterReadsTheSeam(t *testing.T) {
	rps, burst := 5, 10
	key := &persistence.APIKey{ID: "k970", RateLimitRPS: &rps, RateLimitBurst: &burst}
	count := func() int {
		lim := ratelimit.NewAPIKeyLimiter()
		n := 0
		for i := 0; i < 30; i++ {
			if !enforceKeyRateLimit(httptest.NewRecorder(), lim, nil, key) {
				n++
			}
		}
		return n
	}
	freezeRateLimitClock(t)
	if n := count(); n != burst {
		t.Fatalf("a frozen clock admitted %d, want exactly the burst %d", n, burst)
	}
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rateLimitNow = func() time.Time { now = now.Add(time.Hour); return now }
	if n := count(); n != 30 {
		t.Fatalf("a clock that jumps an hour per call admitted %d of 30: the limiter does not read the seam", n)
	}
}
