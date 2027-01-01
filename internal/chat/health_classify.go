package chat

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// health_classify.go — the ONE shared "is this an upstream/provider infra
// failure?" predicate (LLD 2026-07-11-model-health-circuit-breaker §5.3). The
// circuit breaker (health_gate.go) counts breaker failures with it, and the
// executor's isInfraFailure delegates its shared markers to it, so the
// vocabulary that decides "the provider is down" lives in exactly one place.

// upstreamInfraMarkers are substring signatures of transport/upstream infra
// failures that surface as an error STRING (agent-emitted result.json errors,
// native-HTTP kernel errors) rather than a typed error. Kept in sync with the
// executor's historical infraFailureMarkers (which now delegates here).
// contextOverflowMarkers are substring signatures of "the prompt does not fit
// the model's context window" validation errors. These are DETERMINISTIC 400s:
// retrying the identical prompt can never succeed, so they must never classify
// as transient infra (incident 2026-07-12: glm-5 Bedrock ValidationException
// "maximum context length is 202752 tokens" was sanitized to PROVIDER_ERROR by
// the chat proxy and the executor burned the full 6-attempt infra ladder +
// model fallback per execution — ~12 container starts per deterministic
// failure, task_20260712145902_18667395d2826b72). Marker phrasings cover
// OpenAI-compat (zai/moonshot/minimax marketplace), Anthropic-on-Bedrock, and
// the chat proxy's own sanitized code.
var contextOverflowMarkers = []string{
	"maximum context length",                             // OpenAI-compat: "This model's maximum context length is N tokens..."
	"context_length_exceeded",                            // OpenAI-compat error code
	"Input is too long",                                  // Anthropic on Bedrock
	"input length and `max_tokens` exceed context limit", // Anthropic native
	"CONTEXT_OVERFLOW",                                   // chat proxy's sanitized code (agent-emitted result errors)
}

// IsContextOverflow reports whether err is a prompt-too-large validation
// rejection. Callers use it to fail fast (or compact and retry with a SMALLER
// prompt) instead of re-sending the identical oversized request.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, m := range contextOverflowMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

// templateRejectionMarkers are the text signatures of a model server refusing
// a request while rendering its chat template: a DETERMINISTIC request error
// (the same request fails the same way every time) from a model that is up,
// whatever the HTTP status (model-health breaker design, amendment 2026-12-05,
// GitHub #1014: a Qwen template's 500 opened the circuit on the qwen4 bench).
var templateRejectionMarkers = []string{
	"Jinja Exception",               // llama.cpp's template render error (measured)
	"jinja2.exceptions.",            // a Python server's (vLLM, TGI) render error class (inferred)
	"Conflicting thinking settings", // the Qwen template's own refusal, forwarded without the engine's prefix
	CodeTemplateRejected,            // the chat proxy's code, as an agent's error carries it
}

// CodeTemplateRejected is the chat proxy's code for a template rejection: HTTP
// 400 with a fixed message, never the provider's text (GitHub #1014).
const CodeTemplateRejected = "TEMPLATE_REJECTED"

// IsTemplateRejection reports whether err is a model server's refusal raised
// while rendering the chat template. It reads a typed GatewayError's message
// and body, and any error's text.
func IsTemplateRejection(err error) bool {
	if err == nil {
		return false
	}
	var ge *GatewayError
	if errors.As(err, &ge) && (containsAny(ge.Message, templateRejectionMarkers) || containsAny(ge.Body, templateRejectionMarkers)) {
		return true
	}
	return containsAny(err.Error(), templateRejectionMarkers)
}

var upstreamInfraMarkers = []string{
	// curl exit codes from the agent's chat-proxy call.
	"curl: (6)",  // DNS
	"curl: (7)",  // connection refused
	"curl: (28)", // timeout
	"curl: (35)", // TLS connect
	"curl: (52)", // empty reply / EOF
	"curl: (56)", // recv error
	// Gateway 5xx text (bedrock-access-gateway / vertex / claude-sub).
	"gateway error 502",
	"gateway error 503",
	"gateway error 504",
	// The chat-proxy's sanitized upstream-failure code.
	"PROVIDER_ERROR",
	// Connection-level errors that show up without a curl: prefix.
	"connection refused",
	"Connection refused",
	"no such host",
	"i/o timeout",
	// The throttling and quota markers live in rateLimitMarkers below;
	// IsUpstreamInfraError reads both lists, so every one is infra too.
}

// CodeUpstreamRateLimited is the chat proxy's code for an upstream usage or
// rate limit: HTTP 429 with a fixed message, never the provider's text
// (agent LLM health breaker design, amendment 2026-11-07, GitHub #665).
const CodeUpstreamRateLimited = "UPSTREAM_RATE_LIMITED"

// rateLimitMarkers are the text signatures of an upstream usage or rate
// limit. One list serves IsUpstreamRateLimited and IsUpstreamInfraError.
var rateLimitMarkers = []string{
	// Throttling and quota exhaustion arriving as TEXT rather than a typed
	// status. isInfraStatus already covers a typed 429, but an agent's
	// result.json carries the provider's body as a string, and these are the
	// phrasings Ollama Cloud, OpenAI-compat marketplaces and Bedrock use.
	//
	// Getting this wrong is worse than it looks: a quota wall makes EVERY
	// remaining call fail, so misfiling it as a task failure reports a total
	// collapse in agent quality at the exact moment the agents were never
	// asked anything. Added 2026-08-14 with the Ollama prepaid allowance at
	// 87.9% and two days to reset.
	"rate limit exceeded",
	"rate_limit_exceeded",
	"Too Many Requests",
	"quota exceeded",
	"quota_exceeded",
	"insufficient credits",
	"insufficient_quota",
	"usage limit",
	"ThrottlingException", // Bedrock
	CodeUpstreamRateLimited,
}

// IsUpstreamRateLimited reports whether err is the provider refusing the call
// for a usage or rate limit: a typed 429, or a rateLimitMarkers phrase in the
// text. The chat proxy answers CodeUpstreamRateLimited for it instead of the
// generic PROVIDER_ERROR, so the cause reaches the step's error_detail.
func IsUpstreamRateLimited(err error) bool {
	if err == nil {
		return false
	}
	var ge *GatewayError
	if errors.As(err, &ge) && ge.Status == 429 {
		return true
	}
	var rhe *retryableHTTPError
	if errors.As(err, &rhe) && rhe.StatusCode == 429 {
		return true
	}
	return containsAny(err.Error(), rateLimitMarkers)
}

// usageLimitMarkers are the text signatures of an allowance that is used up
// for minutes to days, as opposed to too many calls in the last seconds.
// "quota exceeded" is left out: Vertex says it of a per-minute limit too.
var usageLimitMarkers = []string{
	"usage limit", // Ollama Cloud, Codex, and the chat proxy's own message
	"usage_limit_reached",
	"insufficient credits",
	"insufficient_quota",
	"tokens per day", // Bedrock and OpenAI daily limits
	"requests per day",
}

// IsUsageLimit reports whether err says a provider's allowance is used up.
func IsUsageLimit(err error) bool {
	if err == nil {
		return false
	}
	var ge *GatewayError
	if errors.As(err, &ge) && containsAny(ge.Body, usageLimitMarkers) {
		return true
	}
	return containsAny(err.Error(), usageLimitMarkers)
}

const (
	// usageLimitHold is how long a circuit stays open after a usage limit
	// with no reset time (model-health design, "usage limits", GitHub #1252).
	usageLimitHold = 5 * time.Minute
	// maxOpenHold bounds a hold the provider asked for, so that credits the
	// operator buys meanwhile are noticed.
	maxOpenHold = time.Hour
)

// openHold is how long a circuit that err opens should stay open: the time the
// provider's 429 gave, else usageLimitHold for a usage limit, else 0 (the
// breaker's own OpenCooldown, which is also the least).
func openHold(err error) time.Duration {
	if d := retryAfterOf(err); d > 0 {
		return min(d, maxOpenHold)
	}
	if IsUsageLimit(err) {
		return usageLimitHold
	}
	return 0
}

// retryAfterOf is the wait a provider's 429 asked for, 0 when it gave none.
func retryAfterOf(err error) time.Duration {
	var ge *GatewayError
	if errors.As(err, &ge) && ge.Status == 429 {
		return ge.RetryAfter
	}
	var rhe *retryableHTTPError
	if errors.As(err, &rhe) && rhe.StatusCode == 429 {
		return rhe.RetryAfter
	}
	return 0
}

func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// IsUpstreamInfraError reports whether err represents a transport/upstream
// infrastructure failure — a "the provider/model is unhealthy" signal — as
// opposed to a client/request error (400/404), a model-QUALITY failure
// (shape/plausibility), or a caller cancellation.
//
// Classification (design §5.3):
//   - caller cancellation (context.Canceled) is NEVER an infra failure — the
//     caller walked away; checked FIRST so a cancel that also wraps a deadline
//     is treated as a cancel.
//   - context.DeadlineExceeded IS an infra failure — the model was too slow to
//     answer within the request budget.
//   - io.ErrUnexpectedEOF IS an infra failure: the answer was cut off.
//   - a typed *GatewayError / *retryableHTTPError with status 5xx, 429, or
//     401/403 (auth: infra-shaped and non-transient) is an infra failure;
//     400/404 (malformed/not-found — retrying won't help and it's not the
//     model being down) is not.
//   - otherwise, a substring match against upstreamInfraMarkers.
func IsUpstreamInfraError(err error) bool {
	if err == nil {
		return false
	}
	// A context-window overflow is a deterministic 400 — never infra,
	// even when a wrapping layer glued an infra-looking marker onto the
	// message (2026-07-12 incident, see contextOverflowMarkers).
	if IsContextOverflow(err) {
		return false
	}
	// So is a template render refusal, whatever its status (#1014).
	if IsTemplateRejection(err) {
		return false
	}
	// Cancel beats everything (including a co-wrapped deadline).
	if errors.Is(err, context.Canceled) {
		return false
	}
	// A connection lost in the middle of an answer, also in good order
	// (errStreamCut): the same outage as curl 52 and 56 above.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return isInfraStatus(ge.Status)
	}
	var rhe *retryableHTTPError
	if errors.As(err, &rhe) {
		return isInfraStatus(rhe.StatusCode)
	}
	msg := err.Error()
	return containsAny(msg, upstreamInfraMarkers) || containsAny(msg, rateLimitMarkers)
}

// isInfraStatus reports whether an HTTP status is a provider-health failure:
// 5xx (server down), 429 (throttled to the point of failure), or 401/403
// (revoked/expired credential — infra-shaped, non-transient). 4xx otherwise
// (400/404/…) is a request problem, not the model being down.
func isInfraStatus(code int) bool {
	return code >= 500 || code == 429 || code == 401 || code == 403
}
