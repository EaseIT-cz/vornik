package chat

import (
	"sync"
	"time"
)

// health_breaker.go — the per-(route, model) circuit breaker state machine
// (LLD 2026-07-11-model-health-circuit-breaker §5). One mutex guards the
// whole breaker (state + rolling window + open timestamp); breakers are
// per-key so different models never contend, and calls on one key are already
// serialized enough by the queue layer that the lock is negligible.

// HealthConfig tunes the breaker (§9). Zero values are NOT usable defaults —
// use DefaultHealthConfig and override.
type HealthConfig struct {
	Window       time.Duration // rolling failure window
	MinSamples   int           // don't trip below this many failures in-window
	FailureRate  float64       // trip at/above this failure fraction (inclusive)
	OpenCooldown time.Duration // OPEN → HALF_OPEN after this; a usage limit holds longer (openHold)
}

// DefaultHealthConfig returns the §5 defaults.
func DefaultHealthConfig() HealthConfig {
	return HealthConfig{Window: time.Minute, MinSamples: 5, FailureRate: 0.5, OpenCooldown: 30 * time.Second}
}

// CircuitState is both the state and the Prometheus gauge value:
// closed=0, half-open=1, open=2 (§7). Exported so the executor-side
// agent-LLM breaker (internal/executor/agenthealth) can build a reject
// error carrying the state label.
type CircuitState int32

// Circuit breaker states. The numeric value is also the Prometheus gauge
// value (0 closed / 1 half-open / 2 open — LLD 2026-07-11 §7).
const (
	CircuitClosed   CircuitState = 0
	CircuitHalfOpen CircuitState = 1
	CircuitOpen     CircuitState = 2
)

// Label returns the human/Prometheus label for the state.
func (s CircuitState) Label() string {
	switch s {
	case CircuitOpen:
		return "open"
	case CircuitHalfOpen:
		return "half_open"
	default:
		return "closed"
	}
}

type breakerSample struct {
	t  time.Time
	ok bool
}

// Trip reasons. Two rules can open a circuit and an operator reading a trip
// needs to know which: a rate breach describes a share of recent traffic, a
// consecutive run describes a model that has stopped answering at all.
const (
	// TripReasonRate — the in-window failure RATE breached (§5.2).
	TripReasonRate = "rate"
	// TripReasonConsecutive — MinSamples calls in a row failed with no
	// intervening success, regardless of how far apart they were.
	TripReasonConsecutive = "consecutive"
	// TripReasonProbeFailed — the half-open probe failed, re-opening the
	// circuit. Neither rule was consulted: the probe IS the test. Named
	// rather than left at the previous trip's reason, which would have
	// counted every re-open as another instance of whatever opened it first
	// (review-20260904-bef3, suggestion 3).
	TripReasonProbeFailed = "probe_failed"
)

// TripReasonRemedy says what a trip reason means and what an operator should
// check, for the log line, the operator alert and the doctor line
// (outcome-quality LLD §S5 #16, GitHub #142). An empty or unknown reason maps
// to the empty string, so a caller can skip the suffix.
func TripReasonRemedy(reason string) string {
	switch reason {
	case TripReasonRate:
		return "a share of its recent calls failed: the provider is degraded; check its status page and the daemon's error log"
	case TripReasonConsecutive:
		return "every recent call failed: the endpoint has likely stopped answering; check that it is up and that its credential is still valid"
	case TripReasonProbeFailed:
		return "the recovery probe failed: the provider is still down; it probes again after the cooldown"
	}
	return ""
}

// Breaker is the per-(route, model) circuit-breaker state machine (LLD
// 2026-07-11-model-health-circuit-breaker §5). It has no Provider coupling —
// it just allows a call and folds its outcome — so the executor-side
// agent-LLM breaker reuses it directly. One mutex guards the whole breaker
// (state + rolling window + open timestamp); breakers are per-key so
// different models never contend.
type Breaker struct {
	cfg HealthConfig
	now func() time.Time

	mu       sync.Mutex
	ring     []breakerSample
	state    CircuitState
	openedAt time.Time
	// cooldown is how long this opening lasts before the probe: OpenCooldown,
	// or longer after a usage limit (openHold, GitHub #1252).
	cooldown time.Duration
	// consecutive counts failures since the last success. It exists because
	// the rolling window CANNOT see a slow model: samples are stamped at call
	// completion and evicted by age, so a model slower than
	// Window/(MinSamples-1) — 30s on the agent defaults — has its first
	// failure evicted before its third is recorded and can never accumulate
	// MinSamples. That is the regime the breaker was written for (the
	// 2026-07-11 incident was a model HANGING at 247-564s), and the window
	// was blind to exactly it. See
	// https://docs.vornik.io §3.
	//
	// It is per-breaker, and a breaker is per-model: a success from ANY caller
	// resets it, because what it protects is every caller of that model.
	consecutive int
	tripReason  string
}

// NewBreaker constructs a breaker. `now` may be nil (defaults to time.Now).
// Zero-value HealthConfig is NOT usable — use DefaultHealthConfig and override.
func NewBreaker(cfg HealthConfig, now func() time.Time) *Breaker {
	if now == nil {
		now = time.Now
	}
	return &Breaker{cfg: cfg, now: now}
}

// Allow decides whether a call may proceed. Returns permitted (may call
// upstream), probe (this caller is the single HALF_OPEN probe), and the
// current state (for the reject error / gauge). The single-permit property
// is structural: only the caller that flips OPEN→HALF_OPEN gets probe=true;
// every subsequent caller sees HALF_OPEN and is rejected until the probe's
// Record() resolves the state.
func (b *Breaker) Allow() (permitted, probe bool, state CircuitState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case CircuitClosed:
		return true, false, CircuitClosed
	case CircuitOpen:
		if b.now().Sub(b.openedAt) >= b.cooldown {
			b.state = CircuitHalfOpen
			return true, true, CircuitHalfOpen // this caller probes
		}
		return false, false, CircuitOpen
	default: // CircuitHalfOpen — a probe is already in flight
		return false, false, CircuitHalfOpen
	}
}

// AllowWithoutProbe is Allow for a best-effort caller: it is permitted only
// while the circuit is CLOSED and never flips OPEN→HALF_OPEN, so the probe is
// always taken by a caller whose budget is the real one (LLD
// 2026-07-11-model-health §5.3a).
func (b *Breaker) AllowWithoutProbe() (permitted bool, state CircuitState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state == CircuitClosed, b.state
}

// OpenSince returns the OPEN timestamp for the reject error (best-effort).
func (b *Breaker) OpenSince() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openedAt
}

// HalfOpenAt returns the breaker's state and, when it is OPEN, the moment
// the cooldown ends and the next Allow may probe, read together under the
// lock. For any other state the time is zero. Read by the retry hold
// (permanent-failure design §8.8.2 D1), which waits for that moment. It is
// never more than one cooldown from now, also when the clock stepped back.
func (b *Breaker) HalfOpenAt() (time.Time, CircuitState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != CircuitOpen {
		return time.Time{}, b.state
	}
	at := b.openedAt.Add(b.cooldown)
	if limit := b.now().Add(b.cooldown); at.After(limit) {
		at = limit
	}
	return at, b.state
}

// Snapshot returns the breaker's current state label and OPEN timestamp
// under the lock — the read path for the doctor's live-circuit line.
func (b *Breaker) Snapshot() (state string, openedAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.Label(), b.openedAt
}

// openLocked opens the circuit now, until the first probe after hold, which
// is at least OpenCooldown.
func (b *Breaker) openLocked(hold time.Duration, reason string) {
	b.state = CircuitOpen
	b.openedAt = b.now()
	b.cooldown = max(hold, b.cfg.OpenCooldown)
	b.tripReason = reason
}

// ReleaseProbe gives back a probe permit whose call never reached the model,
// so nothing was learned: the circuit is OPEN again for one OpenCooldown.
// Without it the circuit stays HALF_OPEN and rejects every call until the
// daemon restarts (GitHub #1252). A no-op in any other state.
func (b *Breaker) ReleaseProbe() CircuitState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == CircuitHalfOpen {
		b.openLocked(0, b.tripReason)
	}
	return b.state
}

// RecordErr folds a call's error into the breaker: an upstream infra failure
// counts as a failure, anything else as a success (§5.3). A failure that opens
// the circuit also says for how long (openHold).
func (b *Breaker) RecordErr(err error, probe bool) (state CircuitState, tripped, changed bool) {
	return b.record(!IsUpstreamInfraError(err), probe, openHold(err))
}

// Record is RecordErr for a caller that has only the outcome.
func (b *Breaker) Record(ok, probe bool) (state CircuitState, tripped, changed bool) {
	return b.record(ok, probe, 0)
}

// record folds a call outcome into the breaker and returns the resulting
// state, whether this call just tripped the circuit OPEN (for the trips
// counter), and whether the state changed at all (for the edge-triggered
// alert hook). A probe call resolves HALF_OPEN → CLOSED (ok) or OPEN (fail); a
// normal closed-state call appends to the window and may trip.
func (b *Breaker) record(ok, probe bool, hold time.Duration) (state CircuitState, tripped, changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prev := b.state
	if probe {
		if ok {
			b.state = CircuitClosed
			b.ring = b.ring[:0]
			// Clear the run too: a model that just answered a probe is
			// recovered, and leaving the pre-trip failures on the counter
			// would leave it one failure away from tripping again.
			b.consecutive = 0
			return CircuitClosed, false, prev != CircuitClosed
		}
		b.openLocked(hold, TripReasonProbeFailed)
		return CircuitOpen, true, prev != CircuitOpen // re-open counts as a trip
	}
	// Normal (closed-state) outcome.
	b.ring = append(b.ring, breakerSample{t: b.now(), ok: ok})
	b.evictLocked()
	if ok {
		b.consecutive = 0
	} else {
		b.consecutive++
	}
	if b.state == CircuitClosed && !ok {
		// Rate first, so a breach that satisfies both reports the rule that
		// has always described it.
		reason := ""
		switch {
		case b.breachedLocked():
			reason = TripReasonRate
		case b.cfg.MinSamples > 0 && b.consecutive >= b.cfg.MinSamples:
			reason = TripReasonConsecutive
		default:
			return b.state, false, false
		}
		b.openLocked(hold, reason)
		return CircuitOpen, true, true
	}
	return b.state, false, false
}

// TripReason returns why the circuit opened most recently — TripReasonRate or
// TripReasonConsecutive. Empty before the first trip.
func (b *Breaker) TripReason() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tripReason
}

// evictLocked drops window entries older than cfg.Window.
func (b *Breaker) evictLocked() {
	cutoff := b.now().Add(-b.cfg.Window)
	i := 0
	for i < len(b.ring) && b.ring[i].t.Before(cutoff) {
		i++
	}
	if i > 0 {
		b.ring = append(b.ring[:0], b.ring[i:]...)
	}
}

// breachedLocked reports whether the in-window failures meet BOTH the
// min-samples floor and the failure-rate threshold (§5.2).
func (b *Breaker) breachedLocked() bool {
	failures := 0
	for _, s := range b.ring {
		if !s.ok {
			failures++
		}
	}
	if failures < b.cfg.MinSamples {
		return false
	}
	total := len(b.ring)
	if total == 0 {
		return false
	}
	return float64(failures)/float64(total) >= b.cfg.FailureRate
}
