package chat

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds Prometheus metrics for the chat/LLM client.
//
// Queue* fields cover the shared bounded worker pool installed by
// NewQueuedProvider when chat.max_concurrent_requests > 0. They are
// global (unlabelled) because the queue is per-daemon, not per-model
// — when calls fan into the queue we've already lost the model
// distinction; what matters is whether the queue itself is the
// bottleneck. The QueueCallsTotal counter carries an "outcome" label
// (started|canceled|timeout) so operators can read the cancel rate without
// scraping logs.
type Metrics struct {
	RequestsTotal   *prometheus.CounterVec
	RequestDuration *prometheus.HistogramVec
	TokensUsed      *prometheus.CounterVec
	ErrorsTotal     *prometheus.CounterVec

	QueueDepth       prometheus.Gauge
	QueueInFlight    prometheus.Gauge
	QueueWaitSeconds prometheus.Histogram
	QueueCallsTotal  *prometheus.CounterVec

	// Prompt-cache observability (audit N8, §3.3). The per-call cache
	// token counts already land in task_llm_usage and the spend UI, but
	// no Prometheus series exposed them — operators tuning cache
	// breakpoints had a DB query, not a Grafana panel. Labelled by
	// model + role (dispatcher / external_api / a workflow step role) +
	// source (external_api / workflow_step) so the cache rate can be
	// split by traffic class.
	CacheCreationTokensTotal *prometheus.CounterVec
	CacheReadTokensTotal     *prometheus.CounterVec
	// CacheHitRatio is the share of all input tokens read from the cache,
	// read / (plain input + creation + read), for a (model, role) pair, set
	// as a gauge from running totals: the spend page's formula (GitHub
	// #1330). A collapse toward 0 flags a cache-busting prompt change.
	CacheHitRatio *prometheus.GaugeVec
	// CacheDollarsSavedTotal accumulates the USD value of serving input
	// tokens from cache instead of at full input rate, per (model,
	// role). Computed from the pricing table at observation time.
	CacheDollarsSavedTotal *prometheus.CounterVec
	// CacheWriteSurchargeDollarsTotal is what cache writes cost above plain
	// input. A counter cannot fall, so it stands beside the savings instead
	// of being subtracted from them.
	CacheWriteSurchargeDollarsTotal *prometheus.CounterVec

	// SubscriptionTokenRefreshTotal counts OAuth token-refresh
	// outcomes for the subscription providers (2026-06-07 review:
	// refresh failures previously collapsed into generic request
	// errors with no breakdown, and codex quarantine transitions
	// were invisible). provider = claude | codex; outcome =
	// success | failure | invalid_grant_recovered (claude adopted a
	// concurrent CLI's on-disk rotation) | quarantined (codex dead
	// refresh token — only a re-login recovers) | lock_timeout (another
	// process held the refresh lock until the wait ran out; outcome-quality
	// LLD §S7 #10).
	SubscriptionTokenRefreshTotal *prometheus.CounterVec

	// ModelHealthState is the live circuit-breaker state per (route, model):
	// 0=closed, 1=half-open, 2=open (LLD 2026-07-11-model-health §7).
	ModelHealthState *prometheus.GaugeVec
	// ModelHealthTrips counts circuit-open transitions (closed→open and a
	// failed half-open probe re-opening) per (route, model).
	ModelHealthTrips *prometheus.CounterVec
	// BestEffortDeadlines counts best-effort calls (WithBestEffort) that ran
	// out their caller's own deadline. Those are not breaker samples (LLD
	// 2026-07-11-model-health §5.3a), so this is where a slow backend starving
	// an optional feature shows. It counts deadlines only, not MODEL_UNHEALTHY
	// rejections by an OPEN circuit (those show on ModelHealthState).
	BestEffortDeadlines *prometheus.CounterVec
	// OptionalWorkRefused counts best-effort calls refused, without a
	// network call, because the operator switched optional work off for the
	// model (LLD 2026-07-11-model-health §5.3d).
	OptionalWorkRefused *prometheus.CounterVec
	// ReasoningRequests counts requests that carried a reasoning level on
	// the OpenAI-compatible routes, by what happened (GitHub #869): sent,
	// approximated (a lower level, #1259), refused or learned (#1015). Other routes are not counted; the reasoning table declares
	// what they do.
	ReasoningRequests *prometheus.CounterVec
	// ModelFallbackTotal counts router-level non-swarm model fallbacks (the
	// FallbackProvider retried an unhealthy primary on its configured twin).
	// Label names mirror vornik_executor_model_fallback_total for cross-source
	// dashboard aggregation.
	ModelFallbackTotal *prometheus.CounterVec
	// CallsAbandonedTotal counts calls the CeilingProvider abandoned because
	// the provider did not return after its context ended, per (model,
	// cause): ceiling | caller_deadline | caller_cancelled. AbandonedCallsInFlight
	// is how many of those calls' goroutines have not yet returned: the
	// leak, measured (outcome-quality LLD §S8.9, GitHub #369).
	CallsAbandonedTotal    *prometheus.CounterVec
	AbandonedCallsInFlight prometheus.Gauge

	cacheRatioMu    sync.Mutex
	cacheRatioState map[string]*cacheRatioState
}

// RecordSubscriptionTokenRefresh increments the token-refresh outcome
// counter. Nil-safe on the receiver so auth managers can call it
// unconditionally (metrics are wired only in full-daemon setups).
func (m *Metrics) RecordSubscriptionTokenRefresh(provider, outcome string) {
	if m == nil || m.SubscriptionTokenRefreshTotal == nil {
		return
	}
	m.SubscriptionTokenRefreshTotal.WithLabelValues(provider, outcome).Inc()
}

// RecordReasoning counts one request that carried a reasoning level.
// Nil-safe, like the other recorders.
func (m *Metrics) RecordReasoning(model, requested string, applied ReasoningSupport) {
	if m == nil || m.ReasoningRequests == nil || requested == "" {
		return
	}
	m.ReasoningRequests.WithLabelValues(model, requested, string(applied)).Inc()
}

// RecordModelFallback counts one router-level non-swarm model fallback. Nil-safe
// (the FallbackProvider may hold a nil *Metrics in tests / unwired deployments).
func (m *Metrics) RecordModelFallback(primaryModel, fallbackModel string) {
	if m == nil || m.ModelFallbackTotal == nil {
		return
	}
	m.ModelFallbackTotal.WithLabelValues(primaryModel, fallbackModel).Inc()
}

// cacheRatioState tracks the running read and whole-input token totals per
// (model, role) so CacheHitRatio can be recomputed on each observation
// without re-scraping. Guarded by cacheRatioMu.
type cacheRatioState struct {
	read, input float64
}

// CacheUsage is what one recorded call adds to the prompt-cache figures. The
// three token counts are disjoint; Prompt is plain input.
type CacheUsage struct {
	Prompt, Creation, Read int64
	SavedUSD, SurchargeUSD float64
}

// NewMetrics creates and registers chat metrics.
func NewMetrics(reg *prometheus.Registry) *Metrics {
	m := &Metrics{
		RequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "requests_total",
			Help:      "Total LLM chat completion requests.",
		}, []string{"model", "status"}),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "request_duration_seconds",
			Help:      "LLM chat completion request duration.",
			Buckets:   []float64{0.5, 1, 2, 5, 10, 30, 60, 120, 300},
		}, []string{"model"}),
		TokensUsed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "tokens_used_total",
			Help:      "Total LLM tokens consumed.",
		}, []string{"model", "type"}), // type: prompt, completion
		ErrorsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "errors_total",
			Help:      "Total LLM chat completion errors.",
		}, []string{"model", "error_type"}),
		QueueDepth: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "queue_depth",
			Help:      "Number of LLM calls currently waiting in the priority queue.",
		}),
		QueueInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "queue_in_flight",
			Help:      "Number of LLM calls currently executing (popped from the queue, not yet returned).",
		}),
		QueueWaitSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "queue_wait_seconds",
			Help:      "Time an LLM call spent waiting in the priority queue before a worker picked it up.",
			Buckets:   []float64{0.001, 0.01, 0.1, 0.5, 1, 2, 5, 10, 30, 60, 120},
		}),
		QueueCallsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "queue_calls_total",
			Help:      "LLM calls that left the priority queue, by outcome (started=worker picked up; canceled=caller cancelled before start; timeout=deadline expired before start).",
		}, []string{"outcome"}),
		CacheCreationTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "cache_creation_tokens_total",
			Help:      "Input tokens written to the provider prompt cache, by model, role and source.",
		}, []string{"model", "role", "source"}),
		CacheReadTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "cache_read_tokens_total",
			Help:      "Input tokens served from the provider prompt cache, by model, role and source.",
		}, []string{"model", "role", "source"}),
		CacheHitRatio: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "cache_hit_ratio",
			Help:      "Share of all input tokens read from the provider prompt cache since the daemon started, read/(plain input+creation+read), by model and role.",
		}, []string{"model", "role"}),
		CacheDollarsSavedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "cache_dollars_saved_total",
			Help:      "Cumulative USD saved by serving input tokens from cache instead of at full input rate, by model and role. Subtract cache_write_surcharge_dollars_total for the net saving.",
		}, []string{"model", "role"}),
		CacheWriteSurchargeDollarsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "cache_write_surcharge_dollars_total",
			Help:      "Cumulative USD that writing input tokens to the provider prompt cache cost above the plain input rate, by model and role.",
		}, []string{"model", "role"}),
		ModelHealthState: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "model_health_state",
			Help:      "Circuit-breaker state per (route, model): 0=closed, 1=half-open, 2=open.",
		}, []string{"route", "model"}),
		ModelHealthTrips: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "model_health_trips_total",
			Help:      "Circuit-open transitions per (route, model), by reason (rate, consecutive, probe_failed).",
		}, []string{"route", "model", "reason"}),
		BestEffortDeadlines: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "best_effort_deadline_total",
			Help:      "Best-effort calls that ran out their caller's own deadline, per (route, model, call_site). Not counted by the model-health breaker.",
		}, []string{"route", "model", "call_site"}),
		OptionalWorkRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "optional_work_refused_total",
			Help:      "Best-effort calls refused without a network call because optional work is disabled for the model, per (model, call_site).",
		}, []string{"model", "call_site"}),
		ReasoningRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "reasoning_requests_total",
			Help:      "Requests that carried a reasoning level, per (model, requested, applied), counted on the OpenAI-compatible routes (http, openrouter, ollama_cloud, vertex): applied = sent | approximated (a lower level) | refused | learned.",
		}, []string{"model", "requested", "applied"}),
		ModelFallbackTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "model_fallback_total",
			Help:      "Router-level non-swarm model fallbacks (unhealthy primary retried on its configured twin).",
		}, []string{"primary_model", "fallback_model"}),
		SubscriptionTokenRefreshTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "subscription_token_refresh_total",
			Help: "Subscription-provider OAuth token-refresh outcomes. outcome = success | failure | " +
				"invalid_grant_recovered (claude adopted a concurrent CLI's rotation) | quarantined (codex dead token) | " +
				"lock_timeout (another process held the refresh lock until the wait ran out).",
		}, []string{"provider", "outcome"}),
		CallsAbandonedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "calls_abandoned_total",
			Help:      "LLM calls abandoned because the provider did not return after its context ended, per (model, cause): ceiling | caller_deadline | caller_cancelled.",
		}, []string{"model", "cause"}),
		AbandonedCallsInFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "vornik",
			Subsystem: "chat",
			Name:      "abandoned_calls_in_flight",
			Help:      "Abandoned LLM calls whose provider call has not yet returned (goroutines held by a provider that ignores its context).",
		}),
		cacheRatioState: map[string]*cacheRatioState{},
	}
	reg.MustRegister(
		m.RequestsTotal, m.RequestDuration, m.TokensUsed, m.ErrorsTotal,
		m.QueueDepth, m.QueueInFlight, m.QueueWaitSeconds, m.QueueCallsTotal,
		m.CacheCreationTokensTotal, m.CacheReadTokensTotal,
		m.CacheHitRatio, m.CacheDollarsSavedTotal, m.CacheWriteSurchargeDollarsTotal,
		m.SubscriptionTokenRefreshTotal,
		m.ModelHealthState, m.ModelHealthTrips, m.BestEffortDeadlines, m.OptionalWorkRefused, m.ReasoningRequests, m.ModelFallbackTotal,
		m.CallsAbandonedTotal, m.AbandonedCallsInFlight,
	)
	return m
}

// ObserveCacheUsage records one chat call's prompt-cache token usage:
// it adds the creation/read token counts to their counters (labelled
// model/role/source), recomputes the running cache-hit ratio gauge for
// the (model, role) pair, and adds the dollars to their counters. A call
// that used no cache still counts in the ratio.
//
// Nil-safe: the api chat-proxy / llm-usage handler call this on every
// recorded usage row, including in deployments / tests where chat
// metrics were never wired.
func (m *Metrics) ObserveCacheUsage(model, role, source string, u CacheUsage) {
	if m == nil {
		return
	}
	if model == "" {
		model = "unknown"
	}
	if role == "" {
		role = "unknown"
	}
	if source == "" {
		source = "unknown"
	}
	if m.CacheCreationTokensTotal != nil && u.Creation > 0 {
		m.CacheCreationTokensTotal.WithLabelValues(model, role, source).Add(float64(u.Creation))
	}
	if m.CacheReadTokensTotal != nil && u.Read > 0 {
		m.CacheReadTokensTotal.WithLabelValues(model, role, source).Add(float64(u.Read))
	}
	if m.CacheDollarsSavedTotal != nil && u.SavedUSD > 0 {
		m.CacheDollarsSavedTotal.WithLabelValues(model, role).Add(u.SavedUSD)
	}
	if m.CacheWriteSurchargeDollarsTotal != nil && u.SurchargeUSD > 0 {
		m.CacheWriteSurchargeDollarsTotal.WithLabelValues(model, role).Add(u.SurchargeUSD)
	}
	// Recompute the (model, role) hit ratio from running totals. The
	// gauge is a ratio, not a cumulative sum, so it can't be derived
	// from the counters alone without a PromQL rate() — we keep the
	// running totals here so the panel reads a stable lifetime ratio.
	if input := u.Prompt + u.Creation + u.Read; m.CacheHitRatio != nil && input > 0 {
		key := model + "\x00" + role
		m.cacheRatioMu.Lock()
		st := m.cacheRatioState[key]
		if st == nil {
			st = &cacheRatioState{}
			m.cacheRatioState[key] = st
		}
		st.input += float64(input)
		st.read += float64(u.Read)
		ratio := st.read / st.input
		m.cacheRatioMu.Unlock()
		m.CacheHitRatio.WithLabelValues(model, role).Set(ratio)
	}
}
