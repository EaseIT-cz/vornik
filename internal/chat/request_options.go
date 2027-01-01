package chat

import (
	"context"

	"vornik.io/vornik/internal/registry"
)

// Per-request options threaded through context.Context. The
// chat-proxy reads the corresponding fields off the incoming
// ChatRequest and stamps the context before calling the Provider;
// providers consult the helpers below in their complete-path so
// the values land on the wire to the upstream backend.
//
// Why context-values instead of new Provider methods: the Provider
// interface is consumed by autonomy / dispatcher / the chat proxy,
// each with different threading models. Adding a CompleteOptions
// struct would force every existing caller to update. Context-
// values are additive — old callers ignore them, new providers opt
// in by reading them.

type responseFormatContextKey struct{}
type maxTokensContextKey struct{}

// WithRequestResponseFormat annotates ctx with the type-only
// per-request OpenAI-style response_format directive (e.g.
// "json_object"). For the typed json_schema variant, use
// WithRequestResponseFormatStruct instead — that one carries the
// full struct including the schema body.
//
// The pair (string accessor + struct accessor) lets simple
// providers ignore the schema and just check the Type ("is
// it json_object?") while bedrock's strict-tool path reads the
// full struct via ResponseFormatStructFromContext.
func WithRequestResponseFormat(ctx context.Context, format string) context.Context {
	if format == "" {
		return ctx
	}
	return context.WithValue(ctx, responseFormatContextKey{}, format)
}

// WithRequestResponseFormatStruct stamps the full ResponseFormat
// (including any json_schema body) onto ctx. Stamps the Type
// shorthand too so callers using the simple accessor see the
// directive without having to switch on the struct.
func WithRequestResponseFormatStruct(ctx context.Context, rf *ResponseFormat) context.Context {
	if rf == nil || rf.Type == "" {
		return ctx
	}
	ctx = context.WithValue(ctx, responseFormatContextKey{}, rf.Type)
	ctx = context.WithValue(ctx, responseFormatStructKey{}, rf)
	return ctx
}

type responseFormatStructKey struct{}

// ResponseFormatFromContext returns the per-request response_format
// type shorthand (e.g. "json_object" / "json_schema") set by
// WithRequestResponseFormat or WithRequestResponseFormatStruct, or
// "" when absent.
func ResponseFormatFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(responseFormatContextKey{}).(string); ok {
		return v
	}
	return ""
}

// ResponseFormatStructFromContext returns the full ResponseFormat
// struct when one was stamped via WithRequestResponseFormatStruct,
// or nil. Use this when you need the json_schema body — providers
// that only care about the type should keep using the string
// accessor.
func ResponseFormatStructFromContext(ctx context.Context) *ResponseFormat {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(responseFormatStructKey{}).(*ResponseFormat); ok {
		return v
	}
	return nil
}

// WithRequestMaxTokens annotates ctx with a per-request output-token cap.
// Operators set chat.router.<sub>.max_tokens (else chat.max_tokens) as the
// route's ceiling; the per-request value may lower it, never raise it
// (EffectiveMaxTokens: the smaller wins on Client, the Claude subscription
// client and Bedrock; GitHub #100, #291; 09-agent-runtime-contract.md §8.4).
// No Bedrock model is exempt. codex-subscription sends no cap and ignores the
// value. 0 leaves the field unset (meaning "use the Provider default");
// negatives are coerced to 0 so a malformed payload doesn't accidentally
// raise the cap.
func WithRequestMaxTokens(ctx context.Context, maxTokens int) context.Context {
	if maxTokens <= 0 {
		return ctx
	}
	return context.WithValue(ctx, maxTokensContextKey{}, maxTokens)
}

// EffectiveMaxTokens is the output cap every capping client sends: the
// per-request value (MaxTokensFromContext) clamped to the route's
// construction-time cap, so a role may lower the operator's ceiling but not
// raise it. With no per-request value it is routeCap (0 = omit the field);
// with no route cap (routeCap <= 0) it is the per-request value.
// Client, the Claude subscription client and Bedrock all call it (GitHub
// #100, #291); see https://docs.vornik.io §8.4.
func EffectiveMaxTokens(ctx context.Context, routeCap int) int {
	req := MaxTokensFromContext(ctx)
	switch {
	case req <= 0:
		return routeCap
	case routeCap <= 0:
		return req
	case req < routeCap:
		return req
	default:
		return routeCap
	}
}

// MaxTokensFromContext returns the per-request max_tokens cap set
// by WithRequestMaxTokens, or 0 when absent. Providers should treat 0 as
// "no per-request override; use the construction-time default".
func MaxTokensFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if v, ok := ctx.Value(maxTokensContextKey{}).(int); ok && v > 0 {
		return v
	}
	return 0
}

type reasoningEffortContextKey struct{}

// WithReasoningEffort annotates ctx with a per-request reasoning-effort hint
// for models that expose one (the gpt-oss family, o-series, and similar).
// Accepted values are config.ReasoningLevels; anything else is ignored so a
// typo cannot silently change behaviour.
//
// It exists because a reasoning model treats the output-token budget as a
// budget for THINKING first and answering second. The knowledge-graph
// extractor measured 1332 finish_reason=length against 978 stop over 24h and
// returned empty content 83.3% of the time — the model spent the whole
// allowance reasoning about a structured-extraction task that needs very
// little of it. Raising the cap made each failure twice as expensive without
// making it less likely (measured: it then consumed all 16384). Capping the
// reasoning instead is the lever that addresses the cause.
//
// Providers that have no notion of reasoning effort ignore this.
func WithReasoningEffort(ctx context.Context, effort string) context.Context {
	// One list of levels for the whole daemon: registry.ValidReasoningLevel,
	// which also validates a role's and a model's setting (GitHub #869).
	if effort == "" || !registry.ValidReasoningLevel(effort) {
		return ctx
	}
	return context.WithValue(ctx, reasoningEffortContextKey{}, effort)
}

// Reasoning-effort levels accepted by WithReasoningEffort.
const (
	// ReasoningEffortOff asks for no reasoning. Before GitHub #869 the
	// allowlist dropped it, so an "off" never reached a provider.
	ReasoningEffortOff    = "off"
	ReasoningEffortLow    = "low"
	ReasoningEffortMedium = "medium"
	ReasoningEffortHigh   = "high"
	// GitHub #1259. A model may treat neighbouring levels as the same.
	ReasoningEffortXHigh = "xhigh"
	ReasoningEffortMax   = "max"
)

// ReasoningEffortFromContext returns the per-request reasoning effort, or ""
// when unset. Providers should treat "" as "leave the model's default alone".
func ReasoningEffortFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(reasoningEffortContextKey{}).(string); ok {
		return v
	}
	return ""
}

type reasoningBudgetContextKey struct{}

// WithReasoningBudget annotates ctx with a cap on thinking, in tokens
// (GitHub #1259). 0 or less is no cap. Providers with no such field ignore
// it (reasoning_table.go says which).
func WithReasoningBudget(ctx context.Context, tokens int) context.Context {
	if tokens <= 0 {
		return ctx
	}
	return context.WithValue(ctx, reasoningBudgetContextKey{}, tokens)
}

// ReasoningBudgetFromContext returns the request's thinking cap, or 0 when
// there is none. At level off there is nothing to cap, so it is 0 there too.
func ReasoningBudgetFromContext(ctx context.Context) int {
	if ctx == nil || ReasoningEffortFromContext(ctx) == ReasoningEffortOff {
		return 0
	}
	v, _ := ctx.Value(reasoningBudgetContextKey{}).(int)
	return v
}

type samplingContextKey struct{}

// WithRequestSampling annotates ctx with the sampling fields a proxied caller
// set, so they win over the model's configured sampling (GitHub #1277: the
// proxy decoded them and they went nowhere). OpenAI-compatible providers send
// them; the others ignore them, as they do the configured ones (#1041).
func WithRequestSampling(ctx context.Context, req *ChatRequest) context.Context {
	s := Sampling{Temperature: req.Temperature, TopP: req.TopP, MinP: req.MinP,
		PresencePenalty: req.PresencePenalty, FrequencyPenalty: req.FrequencyPenalty,
		RepetitionPenalty: req.RepetitionPenalty, TopK: req.TopK}
	if s == (Sampling{}) {
		return ctx
	}
	return context.WithValue(ctx, samplingContextKey{}, s)
}

func requestSampling(ctx context.Context) Sampling {
	s, _ := ctx.Value(samplingContextKey{}).(Sampling)
	return s
}

type callSiteContextKey struct{}

// WithCallSite annotates ctx with a short label identifying the
// subsystem issuing an LLM call (e.g. "memetic.architect",
// "instinct.distiller", "chat.proxy", "judge"). The LoggingProvider
// reads it so every completion line is attributable to the code path
// that made the call — without it, built-in callers (the architect,
// instinct distillation) are indistinguishable from chat traffic in
// the log. Empty label is a no-op; unset reads back as "" and the
// logger falls back to "unknown".
func WithCallSite(ctx context.Context, site string) context.Context {
	if site == "" {
		return ctx
	}
	return context.WithValue(ctx, callSiteContextKey{}, site)
}

// WithDefaultCallSite labels ctx with site only when it carries no label yet,
// so a caller's own, more specific label wins. For entry points that label
// everything they forward (the chat proxy, the dispatcher; ledger-completeness
// design §13).
func WithDefaultCallSite(ctx context.Context, site string) context.Context {
	if CallSiteFromContext(ctx) != "" {
		return ctx
	}
	return WithCallSite(ctx, site)
}

// CallSiteFromContext returns the call-site label set by WithCallSite,
// or "" when absent.
func CallSiteFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(callSiteContextKey{}).(string); ok {
		return v
	}
	return ""
}

type cacheStrategyContextKey struct{}

// WithRequestCacheStrategy stamps the prompt-cache directive onto
// ctx. The chat-proxy reads CacheStrategy off the inbound
// ChatRequest and calls this before invoking the Provider;
// providers consult CacheStrategyFromContext in their converter
// path so the cache pragma lands on the wire to Bedrock / Anthropic.
//
// Nil / off strategy is a no-op (the converter falls through to
// the non-caching path).
func WithRequestCacheStrategy(ctx context.Context, s *CacheStrategy) context.Context {
	if s == nil || s.Mode == "" || s.Mode == CacheModeOff {
		return ctx
	}
	return context.WithValue(ctx, cacheStrategyContextKey{}, s)
}

// CacheStrategyFromContext returns the per-request prompt-cache
// directive set by WithRequestCacheStrategy, or nil when absent.
// Providers without native cache support ignore this; the
// Bedrock + Anthropic converters consume it to insert
// CachePointBlock / cache_control respectively, and the OpenRouter
// client to insert cache_control for the models that need it.
func CacheStrategyFromContext(ctx context.Context) *CacheStrategy {
	if ctx == nil {
		return nil
	}
	if v, ok := ctx.Value(cacheStrategyContextKey{}).(*CacheStrategy); ok {
		return v
	}
	return nil
}

type promptCacheKeyContextKey struct{}

// WithRequestPromptCacheKey stamps an OpenAI `prompt_cache_key` onto
// ctx. Unlike CacheStrategy (which inserts explicit cache_control /
// CachePoint annotations for Anthropic + Bedrock Claude/Nova), this is
// a steering hint for providers that auto-cache server-side on the
// static prefix — OpenAI-family models cache prefixes >1024 tokens
// automatically and route requests sharing a `prompt_cache_key` to the
// same cache-affinity bucket, lifting hit-rate for identical (role,
// project) prefixes. The chat-proxy derives the key from the request's
// project + role headers and calls this before invoking the Provider;
// the OpenAI-compatible *Client and the Codex subscription client send
// it, Bedrock and Anthropic do not.
//
// Empty key is a no-op (the converter falls through to no key).
func WithRequestPromptCacheKey(ctx context.Context, key string) context.Context {
	if key == "" {
		return ctx
	}
	return context.WithValue(ctx, promptCacheKeyContextKey{}, key)
}

// PromptCacheKeyFromContext returns the per-request prompt_cache_key set
// by WithRequestPromptCacheKey, or "" when absent. Providers that don't
// support OpenAI auto-cache steering ignore this.
func PromptCacheKeyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(promptCacheKeyContextKey{}).(string); ok {
		return v
	}
	return ""
}

type bestEffortContextKey struct{}

// WithBestEffort marks ctx as carrying OPTIONAL work under a deadline its
// caller set for itself (a narration line, a memory title). The model-health
// breaker does not count that deadline running out as a model failure, and
// such a call never takes the half-open probe (LLD
// 2026-07-11-model-health-circuit-breaker §5.3a). Task traffic must never
// carry the mark: internal/architecture allowlists the packages that may call
// this.
func WithBestEffort(ctx context.Context) context.Context {
	return context.WithValue(ctx, bestEffortContextKey{}, true)
}

// IsBestEffort reports whether ctx was marked by WithBestEffort.
func IsBestEffort(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(bestEffortContextKey{}).(bool)
	return v
}

// RetryAllowed is the check an attempt loop makes before another attempt: nil
// while ctx is live, ctx.Err() once it is done. A retry on a spent context
// cannot succeed and only logs a retry that never happens (LLD
// 2026-07-11-model-health-circuit-breaker §5.3b).
func RetryAllowed(ctx context.Context) error {
	return ctx.Err()
}

// openAIReasoningEffort is the OpenAI-compatible wire value for the request's
// reasoning level (reasoning control design B4, GitHub #869): the level
// itself, "none" for off, and "" (the field omitted) when no level is set, so
// a request without one is sent exactly as before.
func openAIReasoningEffort(ctx context.Context) string {
	switch effort := ReasoningEffortFromContext(ctx); effort {
	case ReasoningEffortOff:
		return "none"
	default:
		return effort
	}
}
