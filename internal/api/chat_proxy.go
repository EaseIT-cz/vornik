package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"vornik.io/vornik/internal/auditredact"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/textutil"
)

// maxChatProxyBodyBytes caps the size of an incoming chat-completions
// request to protect the daemon from a runaway agent shipping a
// multi-GB conversation. The dispatcher's own upstream cap is 32 MiB
// (internal/chat/client.go:maxChatResponseBytes); mirroring it here
// keeps the two ends in step.
const maxChatProxyBodyBytes = 32 * 1024 * 1024

// cacheRoleRe bounds a caller-supplied X-Vornik-Role before it becomes
// part of an OpenAI prompt_cache_key: a non-empty identifier ≤64 chars
// using only chars that are valid in OpenAI's prompt_cache_key AND free
// of the ':' key delimiter (so a crafted role can't alias another
// role's cache bucket). Real vornik roles ("researcher", "coder", …)
// all match; anything else is dropped rather than passed upstream.
var cacheRoleRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// validCacheRole reports whether role is safe to fold into a
// prompt_cache_key. Invalid → the caller skips cache-key steering.
func validCacheRole(role string) bool { return cacheRoleRe.MatchString(role) }

// cachingEnabled reports whether the daemon-wide prompt-cache kill-switch
// is on. Shared by the CacheStrategy default stamp and the OpenAI
// prompt_cache_key stamp so a single config knob (chat.prompt_cache_mode)
// governs ALL cache behaviour — empty / "off" disables both.
func (s *Server) cachingEnabled() bool {
	return s.promptCacheMode != "" && s.promptCacheMode != chat.CacheModeOff
}

// chatProxyCall is one prepared chat-proxy request: the decoded request, the
// context carrying every per-request option, the provider (model override
// applied) and what the response path needs to know about the caller.
type chatProxyCall struct {
	req            chat.ChatRequest
	ctx            context.Context
	provider       chat.Provider
	projectID      string
	executionID    string
	recordExchange bool
	// dialect is the wire format the client speaks (GitHub #964, §9.1).
	dialect chatDialect
}

// prepareChatProxyCall runs the request path both the buffered and the
// streamed reply share (OpenAI chat proxy design §3 steps 1 and 3 to 8, and
// §8.1, GitHub #959): the checks, the authorization, the model override and
// every option on the context. It returns false when it has already replied.
// One function for both, so the two paths cannot drift.
func (s *Server) prepareChatProxyCall(w http.ResponseWriter, r *http.Request, d chatDialect) (*chatProxyCall, bool) {
	req, ok := s.decodeChatProxyRequest(w, r, d)
	if !ok {
		return nil, false
	}
	ctx, projectID, ok := s.authorizeChatProxyProject(w, r, d)
	if !ok {
		return nil, false
	}
	executionID, recordExchange, ok := s.authorizeChatProxyTask(w, r)
	if !ok {
		return nil, false
	}
	if IsAgentKey(ctx) {
		model, refusal := s.agentStepModel(r, req.Model)
		if refusal != nil {
			d.errorReply(w, refusal.status, refusal.code, refusal.message)
			return nil, false
		}
		req.Model = model
	}
	// Per-request model override: when the client specifies a model
	// AND the Provider supports swapping one (chat.ModelOverridable),
	// route this request through a cloned Provider pinned to the
	// requested model. This is what lets a swarm role that un-comments
	// `model: claude-opus-4-6` in its YAML actually run on Opus while
	// everything else keeps running on whatever chat.model is.
	//
	// Always call WithModel when the client supplied one, even if it
	// equals the Provider's currently-reported Model(). For a Router,
	// Model() returns the *fallback's* pinned model — skipping the
	// override here when req.Model happened to match would short-
	// circuit prefix routing and dump the request straight onto the
	// fallback. Concretely: a request for "google/gemini-2.5-pro"
	// landed on the Bedrock fallback (with chat.model pinned there)
	// instead of being routed by the "google/" prefix to Vertex.
	//
	// Providers that don't implement ModelOverridable silently ignore
	// the request's model field and use their configured default.
	provider := s.chatProvider
	if req.Model != "" {
		if IsAgentKey(ctx) {
			// Agents route exactly as before (GitHub #1228, review 310a B3):
			// their recovery owns model failures.
			if o, ok := provider.(chat.ModelOverridable); ok {
				provider = o.WithModel(req.Model)
			}
		} else {
			// A client gets a listed model from the provider that lists it.
			provider = chat.ForModel(ctx, provider, req.Model)
		}
	}

	provider = d.fit(provider, &req)
	ctx = s.chatProxyOptions(ctx, r, &req, projectID)
	return &chatProxyCall{req: req, ctx: ctx, provider: provider, projectID: projectID,
		executionID: executionID, recordExchange: recordExchange, dialect: d}, true
}

// decodeChatProxyRequest is §3 step 1: the method, the provider, the body
// cap, the JSON and a non-empty messages list. False when it has replied.
func (s *Server) decodeChatProxyRequest(w http.ResponseWriter, r *http.Request, d chatDialect) (chat.ChatRequest, bool) {
	var req chat.ChatRequest
	if r.Method != http.MethodPost {
		d.errorReply(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return req, false
	}
	if s.chatProvider == nil {
		d.errorReply(w, http.StatusServiceUnavailable, "CHAT_NOT_CONFIGURED",
			"chat provider not wired; set chat.enabled + provider in config.yaml")
		return req, false
	}

	// LimitReader caps the body before we allocate; a broken agent
	// shipping a 10GB payload should hit EOF mid-read, not OOM the pod.
	body, err := io.ReadAll(io.LimitReader(r.Body, maxChatProxyBodyBytes+1))
	if err != nil {
		d.errorReply(w, http.StatusBadRequest, "READ_FAILED", err.Error())
		return req, false
	}
	if int64(len(body)) > maxChatProxyBodyBytes {
		d.errorReply(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE",
			fmt.Sprintf("request body exceeds %d bytes", maxChatProxyBodyBytes))
		return req, false
	}
	return d.decode(w, body)
}

// decodeOpenAIChatBody decodes a chat completions body (§3 step 1).
func (s *Server) decodeOpenAIChatBody(w http.ResponseWriter, body []byte) (chat.ChatRequest, bool) {
	var req chat.ChatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondError(w, http.StatusBadRequest, "INVALID_JSON",
			"request body is not valid JSON: "+err.Error())
		return req, false
	}
	if len(req.Messages) == 0 {
		respondError(w, http.StatusBadRequest, "EMPTY_MESSAGES",
			"messages must be a non-empty array")
		return req, false
	}
	return req, true
}

// authorizeChatProxyProject is §3 step 3: a caller who may spend the models
// (authorizeModelCall), and the priority of the X-Vornik-Project-ID it named
// on the context. False when it has replied.
func (s *Server) authorizeChatProxyProject(w http.ResponseWriter, r *http.Request, d chatDialect) (context.Context, string, bool) {
	ctx := r.Context()
	// Stamp Deprecation: true + rate-limited warn when the
	// client presents X-Vornik-Project-ID alongside a DB-backed
	// API key. The DB key's bound project wins for attribution
	// (cost_attribution.go); the header is silently ignored.
	// This surface tells the client to drop the redundant
	// header.
	s.maybeWarnLegacyHeaderShadowed(w, r)
	if !s.authorizeModelCall(w, r, d.errorReply) {
		return nil, "", false
	}
	projectID := r.Header.Get("X-Vornik-Project-ID")
	if projectID != "" {
		if s.projectRegistry != nil {
			if project := s.projectRegistry.GetProject(projectID); project != nil {
				ctx = chat.WithRequestPriority(ctx, project.DefaultPriority)
			}
		}
	}
	return ctx, projectID, true
}

// authorizeChatProxyTask is §3 step 4: a task or execution named in the
// headers must belong to a project the key may use (the cross-project IDOR
// guard); the execution's own project decides whether the exchange is
// recorded. False when it has replied.
func (s *Server) authorizeChatProxyTask(w http.ResponseWriter, r *http.Request) (string, bool, bool) {
	taskID, executionID := r.Header.Get("X-Vornik-Task-ID"), r.Header.Get("X-Vornik-Execution-ID")
	recordExchange := false
	if taskID != "" || executionID != "" {
		// Validate that the task / execution actually belong to a
		// project the caller is allowed to touch. Without this an
		// agent under project-A's key could pass a taskID belonging to
		// project-B and the OnQueued / OnStart hooks would happily
		// flip project-B's task state machine via UpdateStatus —
		// cross-project IDOR.
		if taskID != "" && s.taskRepo != nil {
			task, err := s.taskRepo.Get(r.Context(), taskID)
			if err != nil && !isNotFound(err) {
				refuseUnread(w, "the daemon could not read the task")
				return "", false, false
			}
			if err != nil || task == nil {
				respondError(w, http.StatusForbidden, "FORBIDDEN", "task not found or not accessible")
				return "", false, false
			}
			if !requestAllowsProject(r, task.ProjectID) {
				respondError(w, http.StatusForbidden, "FORBIDDEN", "task not found or not accessible")
				return "", false, false
			}
		}
		if executionID != "" && s.executionRepo != nil {
			exec, err := s.executionRepo.Get(r.Context(), executionID)
			if err != nil && !isNotFound(err) {
				refuseUnread(w, "the daemon could not read the execution")
				return "", false, false
			}
			if err != nil || exec == nil {
				respondError(w, http.StatusForbidden, "FORBIDDEN", "execution not found or not accessible")
				return "", false, false
			}
			if !requestAllowsProject(r, exec.ProjectID) {
				respondError(w, http.StatusForbidden, "FORBIDDEN", "execution not found or not accessible")
				return "", false, false
			}
			// Recording is decided here, on the execution's OWN project — the
			// authz-checked value, not the header — and read per request from
			// the registry snapshot (llm-exchange record/replay design §2.2).
			recordExchange = s.projectRecordsExchanges(exec.ProjectID)
		}
		// NOTE 2026-05-10: previously this wired chat.QueueHooks to
		// flip task.status QUEUED↔RUNNING based on chat-proxy queue
		// position. That was a CATEGORY ERROR — task.status is the
		// scheduler/lease source of truth (QUEUED = "available to
		// claim"; RUNNING = "leased by an executor"), not a chat
		// concurrency indicator. Setting status=QUEUED on a leased
		// task while the lease was still held caused RenewLease's
		// status guard `status IN (LEASED,RUNNING,WAITING_FOR_CHILDREN)`
		// to fail, returning ErrLeaseNotFound. After 3 consecutive
		// failures (3s) the executor escalated and cancelled the
		// execution. Live evidence: T-6f55 (the narodni-divadlo
		// research task) failed 3× this way mid-LLM-call on
		// 2026-05-10. Trigger tasks_lease_audit_after_update (v27)
		// caught a fresh occurrence on T-94fd within seconds. Hook
		// removed; chat-queue depth telemetry would belong in a
		// separate metric, not in task.status.
		_ = taskID
		_ = executionID
	}

	return executionID, recordExchange, true
}

// refuseUnread answers a call whose task or execution could not be read: with
// "not found" a short database failure ended the agent's step for good.
func refuseUnread(w http.ResponseWriter, what string) {
	refusal := modelCheckUnavailable(what)
	respondError(w, refusal.status, refusal.code, refusal.message)
}

// chatProxyOptions is §3 steps 6 to 8: the per-request options, the cache
// strategy and key, the fallback suppression and the call site, all on the
// context the provider call gets.
func (s *Server) chatProxyOptions(ctx context.Context, r *http.Request, req *chat.ChatRequest, projectID string) context.Context {
	// Per-request options (response_format, max_tokens) ride on the
	// context so providers that support them honour the request,
	// while providers that don't still see a no-op. Both fields are
	// directly off the OpenAI-shaped ChatRequest the agent harness
	// posts; without this propagation the Provider was ignoring them
	// (every Bedrock call used the construction-time max_tokens
	// regardless of what the role config asked for, observed
	// 2026-05-07).
	if req.ResponseFormat != nil && req.ResponseFormat.Type != "" {
		// Stamp the full struct so bedrock's json_schema path can
		// reach the schema body; the helper also stamps the Type
		// shorthand so providers that only check the kind keep
		// working unchanged.
		ctx = chat.WithRequestResponseFormatStruct(ctx, req.ResponseFormat)
	}
	if req.MaxTokens > 0 {
		ctx = chat.WithRequestMaxTokens(ctx, req.MaxTokens)
	}
	// The role's reasoning level (GitHub #869, reasoning control design B3).
	// The agent writes off as "none", the OpenAI-compatible spelling; the
	// proxy owns that seam and stamps it as off. Any other unknown value is
	// dropped by WithReasoningEffort, so the model keeps its default.
	if effort := req.ReasoningEffort; effort != "" {
		if effort == "none" {
			effort = chat.ReasoningEffortOff
		}
		ctx = chat.WithReasoningEffort(ctx, effort)
	}
	ctx = chat.WithReasoningBudget(ctx, req.ReasoningBudgetTokens) // GitHub #1259
	ctx = chat.WithRequestSampling(ctx, req)                       // GitHub #1277
	// The request's cache strategy, else the daemon's default. An "off" from
	// either stamps nothing, and a provider then does not cache (GitHub #1333).
	strategy := req.CacheStrategy
	if strategy == nil || strategy.Mode == "" {
		strategy = &chat.CacheStrategy{Mode: s.promptCacheMode}
	}
	ctx = chat.WithRequestCacheStrategy(ctx, strategy)
	ctx = s.promptCacheKeyContext(ctx, r, projectID, strategy.Mode != chat.CacheModeOff)
	// This is the agent-container entry: MODEL_UNHEALTHY on these calls is
	// owned by the executor's role modelFallback + both-down→PARK recovery, so
	// the router-level non-swarm FallbackProvider must NOT also fire here.
	// Marking the ctx keeps the two fallback mechanisms from overlapping (LLD
	// 2026-07-18-nonswarm-llm-fallback-design.md §4).
	ctx = chat.WithoutModelFallback(ctx)

	// Label the call by who accounts for it, decided by the same test as the
	// billing skip in recordChatAPIUsage (ledger-completeness design §13).
	if isInternalAgentRequest(r) {
		ctx = chat.WithDefaultCallSite(ctx, "agent.step")
	} else {
		ctx = chat.WithDefaultCallSite(ctx, "chat.external")
	}
	return ctx
}

// promptCacheKeyContext stamps the OpenAI prompt_cache_key of §3 step 6.
func (s *Server) promptCacheKeyContext(ctx context.Context, r *http.Request, projectID string, cachingAllowed bool) context.Context {
	// OpenAI auto-cache steering (BACKLOG "OpenAI-compat prompt_cache_key
	// passthrough"): derive a per-(project, role) cache key so requests
	// sharing an identical static prefix land on the same server-side
	// cache-affinity bucket upstream. The agent posts its role in
	// X-Vornik-Role; project comes from the already-resolved projectID.
	//
	// Wire isolation: the ctx value is read by the OpenAI-compatible
	// *chat.Client (doComplete, and its stream request) and by
	// chat.CodexSubscriptionClient (#1236). The Bedrock and Anthropic
	// clients do not read it, so the field cannot ride their wire.
	//
	// Gated on the same cachingEnabled() kill-switch as CacheStrategy
	// above so one config knob governs ALL cache behaviour — an operator
	// who turns caching off must not still steer OpenAI auto-caching.
	// A request with cache_strategy.mode "off" also suppresses the
	// stamp via cachingAllowed (GitHub #1333).
	//
	// The role is caller-supplied and NOT authz-checked, so it is
	// validated against a strict identifier charset before flowing into
	// OpenAI's own-validated prompt_cache_key field: a malformed role
	// would otherwise 400 every OpenAI-routed call (self-DoS) or alias
	// another role's bucket via an injected ':'. projectID is the
	// daemon-resolved, authz-checked value (not the raw header) and vornik
	// project IDs are themselves strict identifiers, so only the caller-
	// controlled role half needs guarding here.
	if cachingAllowed && s.cachingEnabled() && projectID != "" {
		role := r.Header.Get("X-Vornik-Role")
		switch {
		case role == "":
			// No role header (e.g. a pre-feature agent image) — no steering.
			// Absence is the normal degraded state, so nothing to log.
		case validCacheRole(role):
			ctx = chat.WithRequestPromptCacheKey(ctx, projectID+":"+role)
		default:
			// Drop-on-invalid keeps availability, but a role that keeps
			// failing validation silently loses cache steering — log it so
			// an unexpected agent role format is debuggable beyond a
			// hit-rate regression. Cap the logged value so an oversized
			// header can't bloat the log line.
			logged := role
			if len(logged) > 64 {
				logged = textutil.TruncateBytes(logged, 64) + "…"
			}
			s.logger.Debug().
				Str("role", logged).
				Msg("dropped malformed X-Vornik-Role from prompt_cache_key steering")
		}
	}

	return ctx
}

// ChatCompletions serves POST /v1/chat/completions and its /api/v1 alias,
// the OpenAI-compatible proxy agent containers and external clients use for
// a model (OpenAI chat proxy design). It forwards to the daemon's
// chat.Provider: one buffered JSON body, or, for stream:true, OpenAI
// server-sent events (§8, GitHub #959). A request's model routes through
// chat.ModelOverridable when the provider has one.
func (s *Server) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	s.serveChatDialect(w, r, openAIChatDialect{s})
}

// serveChatDialect is one chat proxy request in dialect d (GitHub #964,
// §9.1): the shared request path, then a buffered or a streamed reply.
func (s *Server) serveChatDialect(w http.ResponseWriter, r *http.Request, d chatDialect) {
	call, ok := s.prepareChatProxyCall(w, r, d)
	if !ok {
		return
	}
	if call.req.Stream {
		s.streamChatCompletion(w, r, call)
		return
	}
	s.serveBufferedChat(w, r, call)
}

// serveBufferedChat is the non-streaming reply: one provider call and one
// JSON body (OpenAI chat proxy design §3 step 9, §4, §5).
func (s *Server) serveBufferedChat(w http.ResponseWriter, r *http.Request, call *chatProxyCall) {
	req, ctx, provider := call.req, call.ctx, call.provider
	projectID, executionID, recordExchange := call.projectID, call.executionID, call.recordExchange

	// Pass through to whichever Provider is wired. CompleteWithTools
	// is the universal method — an empty tools slice makes it
	// equivalent to Complete(), so we always go through this path to
	// keep telemetry dimensions consistent.
	auditStart := time.Now()
	// Feature #3 Phase B follow-up: emit llm_call_started so the
	// live view shows "agent is thinking" for the duration of the
	// upstream call. Per-token streaming would be tighter, but
	// the agent runtime doesn't stream today (chat-proxy refuses
	// stream:true above), so coarse-grained start/finish is the
	// best v1 surface. Nil-safe when the publisher isn't wired.
	s.emitLLMCallStarted(ctx, executionID, req.Model)
	resp, err := provider.CompleteWithTools(ctx, req.Messages, req.Tools)
	if err != nil {
		s.replyChatProviderError(w, r, call, err, auditStart)
		return
	}
	if resp == nil {
		s.logger.Warn().
			Str("client_model", req.Model).
			Int("message_count", len(req.Messages)).
			Int("tool_count", len(req.Tools)).
			Msg("chat proxy: provider returned nil response")
		s.recordCallFailure(call.ctx, r, call.executionID, "PROVIDER_ERROR") // GitHub #996
		call.dialect.errorReply(w, http.StatusBadGateway, "PROVIDER_ERROR", "provider returned nil response")
		return
	}

	// Fill in Model on the response when the provider left it blank —
	// the agent container reads this for its own logs and gets upset
	// when it's empty. The Provider.Model() getter is the stable
	// per-instance default (post-override, if one was applied).
	if resp.Model == "" {
		resp.Model = provider.Model()
	}
	// Count a response cut off at the output cap, per role and route model
	// (GitHub #100; 09-agent-runtime-contract.md §8.4). Both labels are
	// bounded by the calling project's swarm (security review 2026-10-08):
	// the role header and the request's model are caller-supplied, so an
	// undeclared value is counted as "other", never as a new series.
	if len(resp.Choices) > 0 && resp.Choices[0].FinishReason == "length" {
		role, model := s.lengthCutoffLabels(projectID, r.Header.Get("X-Vornik-Role"), provider.Model())
		s.apiMetrics.RecordChatProxyLengthCutoff(role, model)
	}
	// Surface the context-budget tier to the client via response
	// header + bump the per-project counter. Computed off the actual
	// prompt-token count the upstream provider reported, divided by
	// the deployment's configured chatContextBudget. Disabled when
	// no budget is configured — header omitted, metric skipped, no
	// behavioural change to the legacy proxy contract.
	s.attachContextTier(w, projectID, resp)
	// 2026-05-16 OpenAI-SDK compat: openai-python's schema validator
	// rejects responses with id="" or object!="chat.completion" or
	// created==0 (the field is non-optional in newer SDKs). Providers
	// vary in which of these they set, so we backfill defensively.
	// The id format matches OpenAI's "chatcmpl-<nanos>" convention so
	// audit-log searches across multiple deployments stay readable.
	// MUST run before encode (mutates the response body).
	if resp.ID == "" {
		resp.ID = fmt.Sprintf("chatcmpl-vornik-%d", time.Now().UnixNano())
	}
	// How much the model wrote as reasoning, for the agent's output-cap
	// report (GitHub #869): a call that spent its cap thinking otherwise
	// reads as an empty answer. Provider-neutral: any provider that fills
	// ReasoningContent is measured.
	if len(resp.Choices) > 0 {
		resp.Usage.ReasoningBytes = len(resp.Choices[0].Message.ReasoningContent)
	}
	if resp.Object == "" {
		resp.Object = "chat.completion"
	}
	if resp.Created == 0 {
		resp.Created = time.Now().Unix()
	}

	// Art 50(2): mark the reply text (aimark_mark.go; Art 50 design §14.8).
	var mark *aiGenerated
	if compact := s.markOutput(ctx, r, chatResponseText(resp), "chat_api"); compact != "" {
		setMarkHeaders(w, compact)
		mark = &aiGenerated{Mark: compact}
	}
	out := call.dialect.bufferedBody(replyFor(r, resp), mark)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(out); err != nil {
		// Response already partially written — nothing more we can do
		// than log. The agent will see a truncated body and error out
		// on its end, which is an acceptable failure mode for an
		// unusual I/O error at this stage.
		s.logger.Warn().Err(err).Msg("chat proxy: failed to encode response")
	}

	// Telemetry is fire-and-forget AFTER the response is flushed.
	// recordChatAPIUsage + recordChatAPIAudit are blocking Postgres
	// writes and emitLLMCallFinished publishes to live pub/sub — none
	// of it must stall the client (these taps were added in Feature #3
	// and made external /api/chat + /v1/chat/completions calls feel
	// laggy because they ran pre-WriteHeader). Detached context because
	// r.Context() is cancelled the moment this handler returns; reading
	// r's headers from the goroutine is safe (net/http does not reuse
	// the Request after the handler returns). Regression-guarded by
	// TestChatCompletions_ResponseDoesNotWaitForSlowUsageSink.
	telemetryCtx := context.WithoutCancel(ctx)
	cost := s.computeChatCallCost(req.Model, resp)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error().Interface("panic", rec).Msg("chat proxy: telemetry goroutine panicked")
			}
		}()
		// Cost for external (non-agent) callers; internal agent calls
		// (X-Vornik-Task-ID / X-Vornik-Execution-ID) are skipped inside
		// the recorders and bill themselves via /api/v1/internal/llm-usage.
		s.recordChatAPIUsage(telemetryCtx, r, req.Model, resp)
		s.recordChatAPIAudit(telemetryCtx, r, auditStart, req.Model, req.Messages, resp, cost)
		s.emitLLMCallFinished(telemetryCtx, executionID, req.Model, resp, time.Since(auditStart))
		if recordExchange {
			s.recordLLMExchange(telemetryCtx, r, executionID, req, resp, nil, time.Since(auditStart))
		}
	}()
}

// (markChatProxyWorkQueued / markChatProxyWorkRunning removed
// 2026-05-10 — see the QueueHooks comment above for why.)

// computeChatCallCost returns the USD cost of one chat-proxy /
// ollama-proxy call using the daemon's pricing table. Returns 0
// when no pricing is configured, the response is nil, or the
// effective model isn't in the price list — matching
// recordChatAPIUsage's "cost row still lands with CostUSD=0" rule
// so operators see the token counts even without a price.
//
// `effectiveModel` is the post-resolution model name (resp.Model
// when set, else the requested model). Callers picked the right
// one before invoking this helper.
func (s *Server) computeChatCallCost(effectiveModel string, resp *chat.ChatResponse) float64 {
	if resp == nil {
		return 0
	}
	return llmspend.EffectiveCost(s.calculatedChatCallCost(effectiveModel, resp), resp.Usage.ProviderCostUSD)
}

// calculatedChatCallCost is tokens × price, whatever the provider said.
func (s *Server) calculatedChatCallCost(effectiveModel string, resp *chat.ChatResponse) float64 {
	table := s.pricingTableLoaded()
	if table == nil {
		return 0
	}
	return table.CostUSDWithCache(effectiveModel,
		resp.Usage.PromptTokens,
		resp.Usage.CompletionTokens,
		resp.Usage.CacheCreationTokens,
		resp.Usage.CacheReadTokens)
}

// pricingTableLoaded returns the daemon's pricing.Table, loading
// it once on first use. Used by the chat-proxy + Ollama-proxy
// usage recorders to compute per-call cost. Errors and missing
// paths are logged and treated as "no pricing" — the call still
// goes through, the cost row still lands, just with CostUSD=0
// so the operator sees the token counts even without a price.
func (s *Server) pricingTableLoaded() *pricing.Table {
	if s.pricingPath == "" {
		return nil
	}
	s.pricingTableOnce.Do(func() {
		t, err := pricing.Load(s.pricingPath)
		if err != nil {
			s.logger.Warn().Err(err).Str("path", s.pricingPath).
				Msg("chat proxy: pricing.yaml load failed — usage rows will carry CostUSD=0")
			return
		}
		s.pricingTableCache = t
	})
	return s.pricingTableCache
}

// replyFor is resp as this caller may see it: the provider's charge goes to an
// agent, which reports it to the ledger, and not to an outside caller, because
// it is what the operator pays (GitHub #1240). The credential decides: the task
// headers are the client's to set, and count only with auth off, where every
// caller is an administrator. resp itself is not changed.
func replyFor(r *http.Request, resp *chat.ChatResponse) *chat.ChatResponse {
	if resp.Usage.ProviderCostUSD == nil || executorAgentKey(r) ||
		(!IsAuthEnabledFromContext(r.Context()) && namesTaskOrExecution(r)) {
		return resp
	}
	out := *resp
	out.Usage.ProviderCostUSD = nil
	return &out
}

// serverPricing prices with the server's table, loaded on first use, so the
// recorders can be built before the pricing path is set.
type serverPricing struct{ s *Server }

func (p serverPricing) CostUSDWithCache(model string, prompt, completion, cacheCreation, cacheRead int) float64 {
	return p.s.pricingTableLoaded().CostUSDWithCache(model, prompt, completion, cacheCreation, cacheRead)
}

func (p serverPricing) Notional(model string) (notional, set bool) {
	return p.s.pricingTableLoaded().Notional(model)
}

// recordChatAPIUsage writes a TaskLLMUsage row for a third-party
// chat-proxy call. Mirrors dispatcher.Agent.recordLLMUsage but
// keyed off external-API attribution rather than dispatcher
// session.
//
//   - projectID: projectForCostAttribution; never empty, which would
//     fail the DB's NOT NULL constraint.
//   - sessionID: User-Agent fingerprint so audit queries can
//     group "Open WebUI traffic" vs "Python SDK" vs "curl".
//   - source: TaskLLMUsageSourceExternalAPI so the spend
//     dashboard can split external traffic from workflow steps.
//   - role: "external_api" — same convention as the dispatcher
//     uses "dispatcher".
//
// Internal swarm agent containers ALSO hit this proxy (every
// workflow step's LLM call routes through here), but they then
// flush a workflow_step row themselves via
// POST /api/v1/internal/llm-usage. To avoid double-billing, we
// skip recording here for an agent's own call: its key and its
// task headers together (isInternalAgentRequest). A header alone
// does not count, because any client can send one (GitHub #1701).
//
// Best-effort: a repo error or nil resp is a warn log + return.
// The chat response is already on its way to the client; we
// don't fail the request because the cost row didn't land.
func (s *Server) recordChatAPIUsage(ctx context.Context, r *http.Request, model string, resp *chat.ChatResponse) {
	if s.llmUsageRepo == nil || resp == nil {
		return
	}
	// Internal swarm call — agent's entrypoint.sh will flush a
	// workflow_step row, double-recording here would inflate the
	// cost dashboard.
	if isInternalAgentRequest(r) {
		return
	}
	if resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0 {
		// Some providers (notably claude-cli) don't surface token
		// counts. Record nothing rather than write a row with all
		// zeros that would skew per-call averages. Operators
		// reading raw counts will see the gap.
		return
	}
	projectID, attribution := projectForCostAttribution(ctx, r, s.externalAPIBillingProjectID)
	s.warnOnAnonymousAttribution(r, attribution)
	s.apiMetrics.RecordCostAttribution(attribution)
	effectiveModel := resp.Model
	if effectiveModel == "" {
		effectiveModel = model
	}
	costUSD := s.calculatedChatCallCost(effectiveModel, resp)
	// Bounded, not scanned: the caller's User-Agent (chat-audit design
	// §10.2.3, GitHub #414).
	sessionID := auditredact.BoundIdentity(r.Header.Get("User-Agent"))
	if sessionID == "" {
		sessionID = "unknown-client"
	}
	// An external caller has no task to inherit attribution from, so the key is
	// resolved directly and the turn is billed against a session.
	s.externalAPISpend.Record(ctx, llmspend.Input{
		ProjectID:           projectID,
		Model:               effectiveModel,
		PromptTokens:        resp.Usage.PromptTokens,
		CompletionTokens:    resp.Usage.CompletionTokens,
		CostUSD:             &costUSD,
		SessionID:           &sessionID,
		APIKeyID:            strPtr(APIKeyIDFromContext(ctx)),
		CacheCreationTokens: resp.Usage.CacheCreationTokens,
		CacheReadTokens:     resp.Usage.CacheReadTokens,
		ProviderCostUSD:     resp.Usage.ProviderCostUSD,
		Recipient:           s.recipientOf(resp, model),
	})
	s.observeChatCacheUsage(effectiveModel, "external_api",
		persistence.TaskLLMUsageSourceExternalAPI,
		cacheTokens{int64(resp.Usage.PromptTokens), int64(resp.Usage.CacheCreationTokens), int64(resp.Usage.CacheReadTokens)})
}

// recipientOf names who received the prompt: the client that made the call says
// so on its reply. A provider that does not is looked up by the model the
// caller asked for, never by the name in the reply, which a server is free to
// choose (GitHub #819).
func (s *Server) recipientOf(resp *chat.ChatResponse, requestedModel string) string {
	if resp.Recipient != "" {
		return resp.Recipient
	}
	return chat.RecipientFor(s.chatProvider, requestedModel)
}

// observeChatCacheUsage surfaces one recorded TaskLLMUsage row's
// prompt-cache token usage on Prometheus (audit N8). Computes the USD
// saved from the pricing table (read tokens served below full input
// rate) and what the writes cost above it. Nil-safe on both the metrics sink and the pricing table — a
// deployment without either still records the row, just without the
// Prometheus surface. Shared by the external-API proxy recorder and
// the internal workflow-step llm-usage handler so both traffic classes
// land on the same series (split by the source label).
// Takes the fields it needs rather than a ledger row: since billing moved into
// llmspend, the caller no longer builds a row to hand over, and reconstructing
// one purely to satisfy this signature would be a row that never reaches the
// ledger — an easy thing to mistake for a second write.
func (s *Server) observeChatCacheUsage(model, role, source string, n cacheTokens) {
	if s.chatCacheMetrics == nil || n == (cacheTokens{}) {
		return
	}
	u := chat.CacheUsage{Prompt: n.prompt, Creation: n.creation, Read: n.read}
	if table := s.pricingTableLoaded(); table != nil {
		u.SavedUSD = table.CacheSavingsUSD(model, int(n.read))
		u.SurchargeUSD = table.CacheWriteSurchargeUSD(model, int(n.creation))
	}
	s.chatCacheMetrics.ObserveCacheUsage(model, role, source, u)
}

// cacheTokens is a call's input: plain, written to the cache, read from it.
type cacheTokens struct{ prompt, creation, read int64 }

// cacheTotals is what one step has reported so far, and when.
type cacheTotals struct {
	cacheTokens
	at time.Time
}

// cacheTotalsKept is longer than any step runs between two reports.
const cacheTotalsKept = 24 * time.Hour

// observeCumulativeChatCacheUsage counts what a step's report adds to its last
// one. The agent reports running totals after each round, and the counters add
// (GitHub #1333). Totals that go down are a new series: the step started again.
func (s *Server) observeCumulativeChatCacheUsage(usageID, model, role, source string, total cacheTokens) {
	if s.chatCacheMetrics == nil || total == (cacheTokens{}) {
		return
	}
	now := time.Now()
	s.stepCacheMu.Lock()
	prev, seen := s.stepCacheTotals[usageID]
	if total.prompt < prev.prompt || total.creation < prev.creation || total.read < prev.read {
		prev = cacheTotals{}
	}
	if s.stepCacheTotals == nil {
		s.stepCacheTotals = map[string]cacheTotals{}
	}
	if !seen {
		for id, t := range s.stepCacheTotals {
			if now.Sub(t.at) > cacheTotalsKept {
				delete(s.stepCacheTotals, id)
			}
		}
	}
	s.stepCacheTotals[usageID] = cacheTotals{cacheTokens: total, at: now}
	s.stepCacheMu.Unlock()
	s.observeChatCacheUsage(model, role, source, cacheTokens{
		total.prompt - prev.prompt, total.creation - prev.creation, total.read - prev.read})
}

// replyChatProviderError is §4's provider-error reply on the buffered path:
// the recorded exchange, the shared mapping (providerErrorReply) and the
// call-finished event.
func (s *Server) replyChatProviderError(w http.ResponseWriter, r *http.Request, call *chatProxyCall, err error, auditStart time.Time) {
	req, ctx, executionID, recordExchange := call.req, call.ctx, call.executionID, call.recordExchange
	if recordExchange {
		// A replay of a step that met a provider error must reproduce it,
		// so the error envelope is the recorded response (design §2.2).
		s.recordLLMExchange(context.WithoutCancel(ctx), r, executionID, req, nil, err, time.Since(auditStart))
	}
	// One mapping from a provider error to the caller's reply, shared
	// with the Ollama-compatible layer (providerErrorReply; Ollama
	// compat design, change 2026-11-07, GitHub #667). Per class:
	// ROUTE_OVERFLOW 503 (the daemon refused to queue further, so HA
	// clients back off without misreading upstream availability);
	// MODEL_UNHEALTHY 503 (circuit open: the executor skips its retry
	// ladder and fails over); CONTEXT_OVERFLOW 400 (deterministic: the
	// agent compacts and retries, the infra ladder stays out, incident
	// 2026-07-12); UPSTREAM_RATE_LIMITED 429 (the provider refusing the
	// account, GitHub #665); PROVIDER_ERROR 502 for the rest. The
	// provider's own text is logged here and never forwarded: it echoes
	// routing info, account names, and occasionally credentials from
	// misconfigured auth middleware.
	status, code, msg := providerErrorReply(err)
	s.recordCallFailure(ctx, r, executionID, code) // GitHub #996
	s.logger.Warn().Err(err).
		Str("client_model", req.Model).
		Str("code", code).
		Int("message_count", len(req.Messages)).
		Int("tool_count", len(req.Tools)).
		Msg("chat proxy: provider error")
	// A queue overflow and an open circuit never reached the model, so
	// they emit no call-finished event, as before the shared mapping.
	if code != "ROUTE_OVERFLOW" && code != "MODEL_UNHEALTHY" {
		s.emitLLMCallFinishedErr(ctx, executionID, req.Model, err, time.Since(auditStart))
	}
	call.dialect.errorReply(w, status, code, msg)
}
