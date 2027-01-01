// Package agenthealth is the executor-side per-model circuit breaker for
// agent-container LLM calls (LLD 2026-07-12-agent-llm-health-breaker).
//
// The chat-router breaker (internal/chat HealthGatedProvider) gates LLM calls
// that flow through the daemon chat proxy. Agent containers in topology 1
// (the shipped default — `agent_llm.endpoint` empty → inherits the upstream
// gateway URL) curl the upstream DIRECTLY, bypassing that breaker, so a sick
// model burns the full infra-retry ladder per step (the 2026-07-12
// ~12-container-starts incident). This breaker sits in the executor, fed by
// agent-container call outcomes (the post-hoc result.json error string), and
// fast-fails-over to the role's modelFallback via the existing
// chat.IsModelUnhealthyFailure (skip-the-ladder) + isModelShapedFailure
// (trigger fallback) paths — no new fallback logic.
//
// It reuses chat.Breaker (the state machine; the 2nd breaker — a 3rd consumer
// triggers extraction to a shared internal/circuit package per the
// centralize-on-recurrence rule). Keyed by MODEL only (the agent path uses a
// single endpoint; design §3). Default-on; nil-safe metrics; enabled:false is
// a passthrough.
package agenthealth

import (
	"errors"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
)

// Config tunes the agent-LLM breaker. Reuses chat.HealthConfig; zero values
// are NOT usable — use chat.DefaultHealthConfig and override. The agent
// default (LLD §5/§6) is MinSamples=3, FailureRate=0.5, OpenCooldown=30s,
// Window=1m (containers are expensive — see §5 rationale).
type Config struct {
	Health  chat.HealthConfig
	Enabled bool
	Now     func() time.Time // injectable clock; nil → time.Now
}

// MetricsSink is the narrow observability seam (nil-safe: a nil sink is a
// no-op, the breaker still gates — LLD §12 B1). The executor wires a sink that
// wraps its vornik_agent_model_health_state gauge + _trips_total counter.
type MetricsSink interface {
	SetStateGauge(model string, state chat.CircuitState)
	// IncTrips counts one circuit-open transition. The reason
	// (chat.TripReasonRate / chat.TripReasonConsecutive) is a label because
	// the two rules describe different conditions — a share of recent traffic
	// versus a model that has stopped answering at all — and the trip that
	// finally catches a SLOW model would otherwise be indistinguishable from
	// the ones that were already firing.
	IncTrips(model, reason string)
}

// Registry holds the per-model agent-LLM circuit breakers. One shared
// *sync.Map across all agent steps + WithModel clones (LLD §4).
type Registry struct {
	cfg     Config
	reg     *sync.Map // model → *chat.Breaker
	metrics MetricsSink
	logger  zerolog.Logger
}

// NewRegistry constructs a registry. When Enabled is false the registry's
// Gate/Record are passthroughs (byte-identical to today) and the underlying
// sync.Map is unused.
func NewRegistry(cfg Config) *Registry {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Registry{cfg: cfg, reg: &sync.Map{}, logger: zerolog.Nop()}
}

// SetMetrics stores the observability sink (nil-safe). Call once at the
// executor's SetMetrics timing.
func (r *Registry) SetMetrics(m MetricsSink) { r.metrics = m }

// SetLogger stores the logger a trip is reported on (outcome-quality LLD §S5
// #16, GitHub #142: a trip used to be counted and logged nowhere). Call once,
// beside SetMetrics.
func (r *Registry) SetLogger(l zerolog.Logger) {
	if r != nil {
		r.logger = l
	}
}

// ModelHealthSnapshot returns the live state of every agent-LLM breaker,
// implementing chat.ModelHealthReporter so the doctor surfaces the agent
// breaker through the SAME interface as the chat-router breaker. Route is the
// constant "agent" (this breaker is not per-route). Iteration is point-in-time
// per breaker (each Snapshot is atomic; state may shift across the Range) —
// acceptable for a diagnostic read. Nil-safe.
func (r *Registry) ModelHealthSnapshot() []chat.ModelHealthSnapshot {
	if r == nil || r.reg == nil {
		return nil
	}
	var out []chat.ModelHealthSnapshot
	r.reg.Range(func(k, v any) bool {
		model, _ := k.(string)
		b, ok := v.(*chat.Breaker)
		if !ok {
			return true
		}
		state, openedAt := b.Snapshot()
		retryAt, _ := b.HalfOpenAt()
		snap := chat.ModelHealthSnapshot{
			Route:     "agent",
			Model:     model,
			State:     state,
			OpenSince: openedAt,
			RetryAt:   retryAt,
		}
		if state != chat.CircuitClosed.Label() {
			snap.TripReason = b.TripReason()
		}
		out = append(out, snap)
		return true
	})
	return out
}

// Registry implements chat.ModelHealthReporter (consumed by the doctor).
var _ chat.ModelHealthReporter = (*Registry)(nil)

func (r *Registry) breakerFor(model string) *chat.Breaker {
	if v, ok := r.reg.Load(model); ok {
		return v.(*chat.Breaker)
	}
	actual, _ := r.reg.LoadOrStore(model, chat.NewBreaker(r.cfg.Health, r.cfg.Now))
	return actual.(*chat.Breaker)
}

// Gate is the pre-call check (LLD §4). It consumes the single HALF_OPEN probe
// permit when the circuit is due to probe (so half-open actually probes — a
// non-consuming peek would strand the circuit half-open forever). Returns:
//   - permitted: the caller may start the container;
//   - probe: this caller is the half-open probe (pass to Record so the probe
//     outcome resolves the state);
//   - reject: a *chat.ModelUnhealthyError when not permitted (carries
//     "MODEL_UNHEALTHY", so isModelUnhealthyFailure fast-exits the infra
//     ladder and isModelShapedFailure triggers the role's modelFallback).
//
// Passthrough (no-op) when the registry is nil, disabled, or the model is
// empty: (true, false, nil).
func (r *Registry) Gate(model string) (permitted, probe bool, reject error) {
	if r == nil || !r.cfg.Enabled || model == "" {
		return true, false, nil
	}
	b := r.breakerFor(model)
	permitted, probe, state := b.Allow()
	r.setGauge(model, state)
	if !permitted {
		retryAt, _ := b.HalfOpenAt()
		return false, false, &chat.ModelUnhealthyError{
			Route:     "agent",
			Model:     model,
			State:     state.Label(),
			OpenSince: b.OpenSince(),
			RetryAt:   retryAt,
		}
	}
	return true, probe, nil
}

// Record folds a call outcome into the model's breaker (LLD §4 classification).
//
// Abstains (no vote) when err is a chat-breaker MODEL_UNHEALTHY reject
// (topology-2 isolation — the chat breaker owns that signal; double-counting
// would trip the agent breaker on a reject it never made a real call for).
// context.Canceled is abstain (caller gave up) and context.DeadlineExceeded is
// a failure — both fall out of chat.IsUpstreamInfraError, which excludes
// Canceled and includes DeadlineExceeded (LLD §12 I10).
//
// A nil err or a shape/content error (model reachable, bad output) counts as
// success; an upstream infra failure (PROVIDER_ERROR, 5xx, timeout) counts as
// a failure. No-op when the registry is nil, disabled, or the model is empty.
func (r *Registry) Record(model string, probe bool, err error) {
	// Counted before the guards, so the doctor sees a direct call's template
	// rejection even with this breaker disabled (GitHub #1014).
	if model != "" && chat.IsTemplateRejection(err) {
		chat.NoteTemplateRejection(model)
	}
	if r == nil || !r.cfg.Enabled || model == "" {
		return
	}
	if chat.IsModelUnhealthyFailure(err) {
		r.Abstain(model, probe)
		return
	}
	b := r.breakerFor(model)
	newState, tripped, _ := b.RecordErr(err, probe)
	r.setGauge(model, newState)
	if tripped {
		// TripReason is read after Record releases its lock. A concurrent
		// re-trip could in principle move the label, but only through a full
		// probe cycle (the circuit is OPEN from the line above until a probe
		// succeeds), so the window is not reachable in practice — and the
		// circuit STATE, which is what gates calls, is authoritative either
		// way. Reviewed 2026-09-04 (review-20260904-bef3, finding 3).
		reason := b.TripReason()
		r.incTrips(model, reason)
		r.logger.Warn().Str("component", "agent-health").Str("model", model).
			Str("trip_reason", reason).Str("remedy", chat.TripReasonRemedy(reason)).
			Msg("agent model circuit opened: agent steps on this model fail over to the role's modelFallback until a probe succeeds")
	}
}

// Abstain ends a permitted call that says nothing about the model: it was
// rejected by the chat breaker, or its container never started. It casts no
// vote, and a probe gives its permit back (chat.Breaker.ReleaseProbe).
func (r *Registry) Abstain(model string, probe bool) {
	if r == nil || !r.cfg.Enabled || model == "" || !probe {
		return
	}
	r.setGauge(model, r.breakerFor(model).ReleaseProbe())
}

func (r *Registry) setGauge(model string, s chat.CircuitState) {
	if r != nil && r.metrics != nil {
		r.metrics.SetStateGauge(model, s)
	}
}

func (r *Registry) incTrips(model, reason string) {
	if r != nil && r.metrics != nil {
		r.metrics.IncTrips(model, reason)
	}
}

// The basis of a NextAdmission answer, for the log line that reports a hold.
const (
	// AdmissionHalfOpenAt: the model's circuit is OPEN and the answer is the
	// end of its cooldown, when the next caller probes.
	AdmissionHalfOpenAt = "half_open_at"
	// AdmissionProbeInFlight: the circuit is HALF_OPEN, a probe is running
	// and its outcome is unknown; the answer is one cooldown from now.
	AdmissionProbeInFlight = "probe_in_flight"
	// AdmissionBackoff: the failure carries the MODEL_UNHEALTHY marker but
	// no circuit of this registry names its time (the typed error was
	// flattened to text, it came from the chat-router breaker, or this
	// registry has no breaker for the model); the answer is one cooldown
	// from now.
	AdmissionBackoff = "backoff"
)

// NextAdmission answers when a call that failed with err can next be
// admitted, for the retry hold (permanent-failure design §8.8.2 D1, GitHub
// #363): a retry dispatched before then meets the same open circuit.
//
// ok is false — no hold — when the registry is nil or disabled, when err is
// not a MODEL_UNHEALTHY failure (chat.IsModelUnhealthyFailure, the shared
// predicate), when the model's circuit is CLOSED now, or when the answer is
// not after now. For this registry's own circuit the time is read from the
// breaker as it stands, not from the error, which a failed probe may have
// overtaken; it is one cooldown at most, and a usage limit's cooldown is up to
// an hour (GitHub #1252). A chat route's circuit is not readable here, so its
// typed error's RetryAt is used. Every other answer is one OpenCooldown. It
// never creates a breaker.
func (r *Registry) NextAdmission(err error) (at time.Time, basis string, ok bool) {
	if r == nil || !r.cfg.Enabled || !chat.IsModelUnhealthyFailure(err) {
		return time.Time{}, "", false
	}
	now := r.cfg.Now()
	at, basis = now.Add(r.cfg.Health.OpenCooldown), AdmissionBackoff
	var mue *chat.ModelUnhealthyError
	typed := errors.As(err, &mue)
	if typed && mue.Route != "agent" && mue.RetryAt.After(now) {
		at, basis = mue.RetryAt, AdmissionHalfOpenAt
	}
	if typed && mue.Route == "agent" {
		if v, found := r.reg.Load(mue.Model); found {
			if b, isBreaker := v.(*chat.Breaker); isBreaker {
				halfOpen, state := b.HalfOpenAt()
				switch state {
				case chat.CircuitClosed:
					return time.Time{}, "", false
				case chat.CircuitOpen:
					at, basis = halfOpen, AdmissionHalfOpenAt
				default:
					basis = AdmissionProbeInFlight
				}
			}
		}
	}
	if !at.After(now) {
		return time.Time{}, "", false
	}
	return at, basis, true
}
