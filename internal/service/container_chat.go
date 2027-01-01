package service

// Chat provider wiring extracted from container.go as part of the
// 2026-05-16 service-package split. All chat-related init paths
// (HTTP, Claude CLI, Codex CLI, router-of-sub-providers) live
// here so the daemon's chat surface is reviewable in one file
// instead of being interleaved with scheduler / telegram / etc.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/pricing"
	"vornik.io/vornik/internal/spawn"
	"vornik.io/vornik/internal/version"
)

// resolveChatHealthConfig turns the operator's chat.router.health block into
// a chat.HealthConfig + an enabled flag (LLD 2026-07-11-model-health §9).
// Absent block / nil Enabled → ON with defaults; explicit enabled:false →
// off. Zero/blank knobs fall back to the design defaults per-field.
func resolveChatHealthConfig(hc config.ChatHealthConfig) (chat.HealthConfig, bool) {
	if hc.Enabled != nil && !*hc.Enabled {
		return chat.HealthConfig{}, false
	}
	cfg := chat.DefaultHealthConfig()
	if d, err := time.ParseDuration(hc.Window); err == nil && d > 0 {
		cfg.Window = d
	}
	if hc.MinSamples > 0 {
		cfg.MinSamples = hc.MinSamples
	}
	if hc.FailureRate > 0 {
		cfg.FailureRate = hc.FailureRate
	}
	if d, err := time.ParseDuration(hc.OpenCooldown); err == nil && d > 0 {
		cfg.OpenCooldown = d
	}
	return cfg, true
}

// resolveAgentHealthConfig turns the operator's runtime.agent_llm.health
// block into a chat.HealthConfig + an enabled flag (LLD 2026-07-12-agent-llm-
// health-breaker §6). Absent block / nil Enabled → ON with AGENT defaults
// (MinSamples=3 — containers are expensive; see §5); explicit enabled:false
// → off. Zero/blank knobs fall back to the agent defaults per-field. Distinct
// from resolveChatHealthConfig because the agent path trips faster (3 vs 5
// sustained failures) — containers cost more than sub-second HTTP calls.
func resolveAgentHealthConfig(hc config.ChatHealthConfig) (chat.HealthConfig, bool) {
	if hc.Enabled != nil && !*hc.Enabled {
		return chat.HealthConfig{}, false
	}
	cfg := chat.DefaultHealthConfig()
	cfg.MinSamples = 3 // agent default (LLD §5); chat breaker keeps 5
	if d, err := time.ParseDuration(hc.Window); err == nil && d > 0 {
		cfg.Window = d
	}
	if hc.MinSamples > 0 {
		cfg.MinSamples = hc.MinSamples
	}
	if hc.FailureRate > 0 {
		cfg.FailureRate = hc.FailureRate
	}
	if d, err := time.ParseDuration(hc.OpenCooldown); err == nil && d > 0 {
		cfg.OpenCooldown = d
	}
	return cfg, true
}

// modelHealthStateChangeHook returns the edge-triggered callback the
// HealthGatedProvider fires on a circuit transition (LLD 2026-07-11-model-
// health §7): a loud log always, plus an operator alert when a model trips
// OPEN or recovers to CLOSED. Nil-safe on the notifier. Single-daemon here so
// no leader gate; the operator-alert notifier is already deduped/rate-capped,
// and a multi-replica leader gate is a tracked follow-up.
//
// reason is the trip reason on an open edge (empty otherwise); the log line
// and the alert name it with its remedy (outcome-quality LLD §S5 #16, GitHub
// #142).
func (c *Container) modelHealthStateChangeHook() func(route, model, state, reason string) {
	logger := c.Logger.With().Str("component", "chat").Str("subsystem", "model-health").Logger()
	return func(route, model, state, reason string) {
		ev := logger.Warn().Str("route", route).Str("model", model).Str("state", state)
		if reason != "" {
			ev = ev.Str("trip_reason", reason).Str("remedy", chat.TripReasonRemedy(reason))
		}
		ev.Msg("chat: model-health circuit state change")
		n := c.operatorAlertNotifier()
		if n == nil {
			return
		}
		if title, body, ok := modelCircuitAlert(route, model, state, reason); ok {
			n.NotifyOperator(context.Background(), title, body)
		}
	}
}

// modelCircuitAlert is the operator alert for a circuit transition: an open
// or a recovered circuit alerts, a half-open one does not. An open alert
// names the trip reason and its remedy when one is known.
func modelCircuitAlert(route, model, state, reason string) (title, body string, ok bool) {
	switch state {
	case "open":
		body = fmt.Sprintf("Model %q on route %q is failing hard — its circuit opened and requests are now routing to the fallback.", model, route)
		if remedy := chat.TripReasonRemedy(reason); remedy != "" {
			body += fmt.Sprintf(" Tripped by %s: %s.", reason, remedy)
		} else {
			body += " Investigate the provider."
		}
		body += " It will half-open probe automatically."
		return "⚠️ model circuit opened", body, true
	case "closed":
		return "✅ model circuit recovered",
			fmt.Sprintf("Model %q on route %q recovered — its circuit closed and normal routing resumed.", model, route), true
	}
	return "", "", false
}

func (c *Container) initChat() error {
	cfg := c.Config.Chat
	if !cfg.Enabled {
		c.Logger.Debug().Msg("chat client disabled in config")
		return nil
	}

	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	var err error
	switch provider {
	case "claude-cli":
		err = c.initChatClaudeCLI(cfg)
	case "codex-cli":
		err = c.initChatCodexCLI(cfg)
	case "router":
		err = c.initChatRouter(cfg)
	case "", "http", "openai":
		err = c.initChatHTTP(cfg)
	default:
		c.Logger.Warn().
			Str("provider", cfg.Provider).
			Msg("chat: unknown provider — falling back to http")
		err = c.initChatHTTP(cfg)
	}
	if err != nil {
		return err
	}
	c.decorateChatClient(cfg)
	return nil
}

// decorateChatClient wraps the resolved provider in c.ChatClient in the
// daemon's decorator chain, innermost first: the ceiling, the priority
// queue, the logging provider and the optional-work gate. Split out of
// initChat so the chain can be driven over a stub provider (GitHub #369).
func (c *Container) decorateChatClient(cfg config.ChatConfig) {
	// The ceiling answers the caller even when the provider never returns
	// (outcome-quality LLD §S8.9, GitHub #369 item 2). Inside the queue, so
	// queue wait is not provider time and a hung call frees its worker;
	// inside logging, so the abandon is logged and tallied.
	if c.ChatClient != nil {
		ceiling, grace := chat.CeilingFor(chatCallCeilingInputs(cfg))
		c.ChatClient = chat.NewCeilingProvider(c.ChatClient, ceiling, grace,
			c.Logger.With().Str("component", "chat").Str("layer", "ceiling").Logger())
		c.Logger.Info().Dur("ceiling", ceiling).Dur("grace", grace).
			Msg("chat call ceiling configured (abandons a call whose provider does not return after its context ends)")
	}
	if cfg.MaxConcurrentRequests > 0 && c.ChatClient != nil {
		c.ChatClient = chat.NewQueuedProvider(c.ChatClient, cfg.MaxConcurrentRequests)
		c.Logger.Info().
			Int("max_concurrent_requests", cfg.MaxConcurrentRequests).
			Msg("chat priority queue configured")
	}
	// Wrap the resolved provider (outermost, after the queue) so EVERY
	// LLM call — chat, the memetic architect, instinct distillation,
	// judges, summarisation, all of which take their provider from
	// c.ChatClient — emits a structured "llm call" line. Metadata logs
	// at INFO; the full prompt + response bodies log at DEBUG, which
	// VORNIK_LLM_LOG_CONTENT flips on for the dedicated "llm" logger
	// without flooding every other component to debug. This is the
	// observability the architect's "confidence 0.00" diagnosis needs:
	// without it there's no way to tell whether the model was queried
	// or what it actually returned.
	if c.ChatClient != nil {
		llmLog := c.Logger.With().Str("component", "llm").Logger()
		logContent := false
		if v := strings.TrimSpace(os.Getenv("VORNIK_LLM_LOG_CONTENT")); v != "" && v != "0" && v != "false" {
			llmLog = llmLog.Level(zerolog.DebugLevel)
			logContent = true
		}
		// Tally every call's outcome per (model, call_site) so `vornikctl doctor` can
		// answer "is a model failing right now". Added after 2026-07-30, where six
		// memory-pipeline models failed 100% for hours and doctor reported all models
		// healthy — those call sites are not swarm roles, so nothing enumerated them.
		// The wrapper is the one place every model call already passes through.
		if c.ChatCallStats == nil {
			c.ChatCallStats = chat.NewCallStats()
		}
		c.ChatClient = chat.NewLoggingProviderWithStats(c.ChatClient, llmLog, c.ChatCallStats)
		c.Logger.Info().
			Bool("log_content", logContent).
			Msg("chat call logging enabled")
	}
	c.ChatClient = wrapOptionalWork(c.ChatClient, cfg.OptionalWork, c.Logger)
}

// chatCallCeilingInputs returns the effective per-call timeout T (chat.timeout
// when it parses positive, else zero, which CeilingFor reads as
// chat.DefaultTimeout, as every provider does) and the largest route-queue
// wait Q of a router route with queue_depth > 0. Silent: chatCallTimeout
// already warns about a bad chat.timeout.
func chatCallCeilingInputs(cfg config.ChatConfig) (timeout, routeQueueWait time.Duration) {
	if d, err := time.ParseDuration(cfg.Timeout); err == nil && d > 0 {
		timeout = d
	}
	if strings.ToLower(strings.TrimSpace(cfg.Provider)) == "router" {
		for _, rc := range cfg.Router.Routes {
			if rc.QueueDepth > 0 {
				if q := time.Duration(rc.QueueTimeoutMs) * time.Millisecond; q > routeQueueWait {
					routeQueueWait = q
				}
			}
		}
		for _, ep := range cfg.Router.Endpoints { // GitHub #819
			if ep.QueueDepth > 0 {
				routeQueueWait = max(routeQueueWait, time.Duration(ep.QueueTimeoutMs)*time.Millisecond)
			}
		}
	}
	return timeout, routeQueueWait
}

// optionalWorkDisables reports whether the switch refuses optional work on
// model, so a resolved-state boot line (the reranker's) can say INERT instead
// of ACTIVE for a feature every call of which will be refused.
func optionalWorkDisables(cfg config.ChatOptionalWorkConfig, model string) bool {
	if cfg.Disabled {
		return true
	}
	for _, m := range cfg.DisabledModels {
		if m == model {
			return true
		}
	}
	return false
}

// wrapOptionalWork puts the optional-work gate OUTSIDE the logging provider,
// so a refused call makes no request, writes no "llm call" line and is no
// breaker sample (LLD 2026-07-11-model-health §5.3d). An unset config leaves
// the chain exactly as it was.
func wrapOptionalWork(client chat.Provider, cfg config.ChatOptionalWorkConfig, logger zerolog.Logger) chat.Provider {
	gcfg := chat.OptionalWorkConfig{Disabled: cfg.Disabled, DisabledModels: cfg.DisabledModels}
	if client == nil || gcfg.Empty() {
		return client
	}
	logger.Info().
		Bool("all_models", cfg.Disabled).
		Strs("models", cfg.DisabledModels).
		Msg("chat: optional LLM work disabled (narration, memory titles/classes/narratives, reranking degrade without the model)")
	// nil metrics HERE is deliberate, not a gap (#308): the registry does not
	// exist yet at initChat. wireComponentMetrics calls SetMetrics on the
	// finished client, and the gate, outermost, keeps them for its refusal
	// counter. TestOptionalWorkGate_RefusalCountsOnServedRegistry pins that.
	return chat.NewOptionalWorkGate(client, gcfg, nil)
}

// chatCallTimeout parses chat.timeout for the single-provider paths and
// reports whether to apply it. Only a positive value applies: the providers
// bound a call only when their timeout is positive, so passing "0s" through
// removed the per-call bound entirely. A non-positive value keeps the
// provider's default (chat.DefaultTimeout), as the router path already does,
// and is logged once here, at startup (GitHub #142,
// outcome-quality-design §S8 F2).
func chatCallTimeout(raw string, logger zerolog.Logger) (time.Duration, bool) {
	if raw == "" {
		return 0, false
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		logger.Warn().Err(err).Str("chat.timeout", raw).Dur("using", chat.DefaultTimeout).
			Msg("chat.timeout is not a duration; keeping the provider default")
		return 0, false
	}
	if d <= 0 {
		logger.Warn().Str("chat.timeout", raw).Dur("using", chat.DefaultTimeout).
			Msg("chat.timeout is not positive; keeping the provider default so every LLM call stays bounded")
		return 0, false
	}
	return d, true
}

// chatEnvFilesHint is where an install keeps the chat settings: the
// quickstart writes vornik.env, the setup flow writes secrets/chat.env.
const chatEnvFilesHint = "<configDir>/vornik.env or <configDir>/secrets/chat.env"

// initChatHTTP configures the default OpenAI-compatible HTTP client.
func (c *Container) initChatHTTP(cfg config.ChatConfig) error {
	// Each refusal names the setting and where it normally comes from, so a
	// key lost from an env file is fixed from the log line (#1036). Never a value.
	if cfg.Endpoint == "" {
		return fmt.Errorf("chat endpoint not configured: chat.endpoint is empty (normally ${CHAT_ENDPOINT} from %s); set it and restart", chatEnvFilesHint)
	}
	if cfg.APIKey == "" {
		return fmt.Errorf("chat API key not configured: chat.api_key is empty (normally ${VORNIK_CHAT_API_KEY} from %s); set it and restart", chatEnvFilesHint)
	}
	if cfg.Model == "" {
		return fmt.Errorf("chat model not configured: chat.model is empty (normally ${CHAT_MODEL} from %s); set it and restart", chatEnvFilesHint)
	}

	opts := []chat.ClientOption{}
	if timeout, ok := chatCallTimeout(cfg.Timeout, c.Logger); ok {
		opts = append(opts, chat.WithTimeout(timeout))
	}
	if cfg.ContextSize > 0 {
		opts = append(opts, chat.WithContextSize(cfg.ContextSize))
	}
	if cfg.MaxTokens > 0 {
		opts = append(opts, chat.WithMaxTokens(cfg.MaxTokens))
	}

	opts = append(opts, chat.WithSampling(modelSampling(c.Config)))
	c.ChatClient = chat.NewClient(cfg.Endpoint, cfg.APIKey, cfg.Model,
		append(opts, chat.WithLogger(c.Logger.With().Str("component", "chat").Logger()))...,
	)
	// Not built through SubProviders.Add, so the recipient is stamped here
	// (GDPR design §4.24, code review ef7c F2).
	chat.StampRecipient(c.ChatClient, chat.KindRecipient("http", cfg.Endpoint, ""))
	// The model's level and thinking cap for the daemon's own calls, as the
	// router does for its routes (GitHub #1259).
	if defaults := reasoningDefaults(c.Config); len(defaults) > 0 {
		c.ChatClient = chat.NewReasoningDefaultProvider(c.ChatClient, defaults)
	}
	c.Logger.Info().
		Str("provider", "http").
		Str("endpoint", cfg.Endpoint).
		Str("model", cfg.Model).
		Int("max_history", cfg.MaxHistory).
		Int("context_size", cfg.ContextSize).
		Int("max_tokens", cfg.MaxTokens).
		Msg("chat client configured")
	return nil
}

// initChatClaudeCLI configures the subprocess-backed Claude CLI
// provider. Endpoint + api_key from the config are ignored — the
// `claude` CLI's own credential store (normally ~/.claude/…) is the
// source of truth.
//
// Model falls back to "" when unset so Claude Code's session default
// is used; operators on a subscription that exposes multiple models
// can set cfg.Model to pick a specific one.
func (c *Container) initChatClaudeCLI(cfg config.ChatConfig) error {
	opts := []chat.CLIOption{
		chat.WithCLILogger(c.Logger.With().Str("component", "chat").Str("provider", "claude-cli").Logger()),
	}
	// The program is minted here, from config (process-spawn law, reading 3;
	// S1b-2): chat.cli_binary, or "claude" on PATH when it is empty.
	opts = append(opts, chat.WithCLIBinary(spawn.NewConfiguredCommand(fallbackNonEmpty(cfg.CLIBinary, "claude"))))
	if timeout, ok := chatCallTimeout(cfg.Timeout, c.Logger); ok {
		opts = append(opts, chat.WithCLITimeout(timeout))
	}

	c.ChatClient = chat.NewCLIClient(cfg.Model, opts...)
	chat.StampRecipient(c.ChatClient, chat.KindRecipient("claude-cli", "", "")) // GDPR design §4.24
	c.Logger.Info().
		Str("provider", "claude-cli").
		Str("binary", fallbackNonEmpty(cfg.CLIBinary, "claude")).
		Str("model", fallbackNonEmpty(cfg.Model, "(session default)")).
		Msg("chat client configured")
	return nil
}

// fallbackNonEmpty is a tiny helper for log messages — shows a
// human-readable placeholder when a value is empty (indicating the
// CLI's default will be used).
func fallbackNonEmpty(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// chatModelCatalogFromPricing builds a []chat.ModelInfo by filtering
// pricing.yaml entries with the given predicate. Used to seed the
// model-list catalog on chat sub-providers that have no upstream
// /v1/models endpoint (Claude/Codex subscription + CLI surfaces).
// Returns nil when the pricing table is empty or unconfigured — the
// caller then leaves the provider's catalog unset and ListModels
// returns nil rather than a misleading empty list.
func chatModelCatalogFromPricing(table *pricing.Table, match func(string) bool, ownedBy string) []chat.ModelInfo {
	if table == nil {
		return nil
	}
	ids := table.IDs()
	if len(ids) == 0 {
		return nil
	}
	out := make([]chat.ModelInfo, 0, len(ids))
	for _, id := range ids {
		if !match(id) {
			continue
		}
		out = append(out, chat.ModelInfo{ID: id, Source: "pricing", OwnedBy: ownedBy})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// isAnthropicModelID matches Claude/Anthropic model IDs as they appear
// in pricing.yaml. Today every Anthropic native ID starts with
// "claude-" (claude-opus-*, claude-sonnet-*, claude-haiku-*); the
// daemon's own LLD pins this convention. Bedrock-routed Claude IDs
// (anthropic.claude-* on Bedrock) are deliberately excluded — those
// belong to the Bedrock sub-provider's catalog, not the
// subscription/CLI surfaces.
func isAnthropicModelID(id string) bool {
	return strings.HasPrefix(id, "claude-")
}

// isOpenAIModelID matches the OpenAI native model IDs the Codex
// subscription / Codex CLI surfaces will accept. Covers the gpt-*
// family (gpt-5*, gpt-5.4*, gpt-5-codex, …) plus the o<digit>-*
// reasoning/deep-research naming (o3-deep-research, o4-mini-…).
// Excludes Bedrock-routed openai.* IDs for the same reason as
// isAnthropicModelID.
func isOpenAIModelID(id string) bool {
	if strings.HasPrefix(id, "gpt-") {
		return true
	}
	// o<digit>-… — first char 'o', second char a digit, then '-'.
	if len(id) >= 3 && id[0] == 'o' && id[1] >= '0' && id[1] <= '9' {
		// Walk past the leading digits to the first non-digit; that
		// must be '-' for the ID to be a reasoning-family identifier.
		i := 1
		for i < len(id) && id[i] >= '0' && id[i] <= '9' {
			i++
		}
		return i < len(id) && id[i] == '-'
	}
	return false
}

// isVertexModelID matches Vertex AI / Gemini IDs. The Vertex
// OpenAI-compat surface requires the "<publisher>/<model>" shape,
// so every Vertex entry in pricing.yaml carries the "google/" prefix.
// Anything else (gemini-* without the prefix) won't route through
// Vertex and is filtered out.
//
// OpenRouter free-tier models also carry the "google/" publisher
// prefix (e.g. "google/gemma-4-26b-a4b-it:free") but route to the
// openrouter sub-provider via the ":free" SUFFIX route, which takes
// precedence over any prefix route (see Router.providerFor). The
// catalog must mirror that precedence — otherwise a ":free" model the
// daemon actually sends to OpenRouter shows up mis-attributed under
// vertex in `vornikctl models` / GET /api/v1/models. Excluding it here
// keeps the discovery catalog consistent with where requests really
// go; OpenRouter surfaces these via its own live /v1/models list.
func isVertexModelID(id string) bool {
	return strings.HasPrefix(id, "google/") && !chat.IsFreeModel(id)
}

// isBedrockModelID matches pricing.yaml entries that aren't claimed
// by any other sub-provider — Bedrock-shaped IDs use a "<vendor>.<model>"
// convention (anthropic.*, qwen.*, openai.gpt-oss-*, etc.) so the
// rule is just "not Anthropic-native, not OpenAI-native, not Vertex".
// Used to seed the fallback catalog when ListFoundationModels fails
// (typically missing IAM permission).
func isBedrockModelID(id string) bool {
	if id == "" {
		return false
	}
	// OpenRouter ":free" models belong to the openrouter sub-provider
	// (suffix route). Without this guard they'd no longer match
	// isVertexModelID (which now excludes ":free") and would fall
	// through to the Bedrock fallback catalog — trading a vertex
	// mis-attribution for a worse bedrock one.
	if chat.IsFreeModel(id) {
		return false
	}
	if isAnthropicModelID(id) || isOpenAIModelID(id) || isVertexModelID(id) {
		return false
	}
	return true
}

// initChatCodexCLI configures the subprocess-backed Codex CLI provider.
// Mirrors initChatClaudeCLI for the sister CLI. Under ChatGPT-account
// auth cfg.Model MUST be empty (codex ignores it); under OpenAI
// API-key auth it's passed via `-m`.
func (c *Container) initChatCodexCLI(cfg config.ChatConfig) error {
	opts := []chat.CodexOption{
		chat.WithCodexLogger(c.Logger.With().Str("component", "chat").Str("provider", "codex-cli").Logger()),
	}
	// The program is minted here, from config (process-spawn law, reading 3;
	// S1b-2): chat.cli_binary, or "codex" on PATH when it is empty.
	opts = append(opts, chat.WithCodexBinary(spawn.NewConfiguredCommand(fallbackNonEmpty(cfg.CLIBinary, "codex"))))
	if timeout, ok := chatCallTimeout(cfg.Timeout, c.Logger); ok {
		opts = append(opts, chat.WithCodexTimeout(timeout))
	}

	c.ChatClient = chat.NewCodexCLIClient(cfg.Model, opts...)
	chat.StampRecipient(c.ChatClient, chat.KindRecipient("codex-cli", "", "")) // GDPR design §4.24
	c.Logger.Info().
		Str("provider", "codex-cli").
		Str("binary", fallbackNonEmpty(cfg.CLIBinary, "codex")).
		Str("model", fallbackNonEmpty(cfg.Model, "(CLI default)")).
		Msg("chat client configured")
	return nil
}

// initChatRouter builds a chat.Router composing multiple sub-providers
// and dispatching by model prefix. Operators flip Provider to "router"
// when they want agent containers to mix Claude-tier and Codex-tier
// calls in the same swarm — each role's `model:` string picks the
// backend automatically.
func (c *Container) initChatRouter(cfg config.ChatConfig) error {
	rcfg := cfg.Router

	// Build each enabled sub-provider. Skipping disabled blocks is
	// fine — the routes-validation step below flags any route that
	// names a disabled kind.
	// Registered only through Add, which refuses a kind with no
	// reasoning-table entry, so every provider declares how it maps the
	// reasoning levels (GitHub #869, reasoning control design B4).
	subSet := chat.NewSubProviders()
	// Per-model chat-template reasoning variables for the OpenAI-compatible
	// clients (GitHub #869): from runtime.agent_llm.model_limits.
	reasoningVars := chat.WithReasoningTemplateVariables(reasoningTemplateVariables(c.Config))
	// Per-model sampling for the same clients (GitHub #1041).
	samplingOpt := chat.WithSampling(modelSampling(c.Config))
	timeout := time.Duration(0)
	if cfg.Timeout != "" {
		if t, err := time.ParseDuration(cfg.Timeout); err == nil {
			timeout = t
		}
	}

	// Pre-build the model catalogs for sub-providers without a
	// real /v1/models endpoint. pricing.yaml doubles as the
	// operator-curated catalog — every entry there is a model the
	// daemon is ready to bill, so it's the right source of truth.
	// Predicates separate the catalog by vendor naming convention:
	// claude-* / gpt-*+o<digit>-* / google/* / everything else
	// (vendor.model — Bedrock).
	anthropicCatalog := chatModelCatalogFromPricing(c.pricingTable, isAnthropicModelID, "anthropic")
	openaiCatalog := chatModelCatalogFromPricing(c.pricingTable, isOpenAIModelID, "openai")
	vertexCatalog := chatModelCatalogFromPricing(c.pricingTable, isVertexModelID, "google")
	bedrockFallbackCatalog := chatModelCatalogFromPricing(c.pricingTable, isBedrockModelID, "")

	if rcfg.ClaudeCLI.Enabled {
		opts := []chat.CLIOption{
			chat.WithCLILogger(c.Logger.With().Str("component", "chat").Str("provider", "claude-cli").Logger()),
		}
		// Minted from config (process-spawn law, reading 3; S1b-2).
		opts = append(opts, chat.WithCLIBinary(spawn.NewConfiguredCommand(fallbackNonEmpty(rcfg.ClaudeCLI.Binary, "claude"))))
		if timeout > 0 {
			opts = append(opts, chat.WithCLITimeout(timeout))
		}
		if rcfg.ClaudeCLI.EffortLevel != "" {
			opts = append(opts, chat.WithCLIEffortLevel(rcfg.ClaudeCLI.EffortLevel))
		}
		if len(anthropicCatalog) > 0 {
			opts = append(opts, chat.WithCLIModelCatalog(anthropicCatalog))
		}
		if err := subSet.Add("claude-cli", chat.NewCLIClient(rcfg.ClaudeCLI.Model, opts...), chat.KindRecipient("claude-cli", "", "")); err != nil {
			return err
		}
	}
	if rcfg.CodexCLI.Enabled {
		opts := []chat.CodexOption{
			chat.WithCodexLogger(c.Logger.With().Str("component", "chat").Str("provider", "codex-cli").Logger()),
		}
		// Minted from config (process-spawn law, reading 3; S1b-2).
		opts = append(opts, chat.WithCodexBinary(spawn.NewConfiguredCommand(fallbackNonEmpty(rcfg.CodexCLI.Binary, "codex"))))
		if timeout > 0 {
			opts = append(opts, chat.WithCodexTimeout(timeout))
		}
		if len(openaiCatalog) > 0 {
			opts = append(opts, chat.WithCodexModelCatalog(openaiCatalog))
		}
		if err := subSet.Add("codex-cli", chat.NewCodexCLIClient(rcfg.CodexCLI.Model, opts...), chat.KindRecipient("codex-cli", "", "")); err != nil {
			return err
		}
	}
	if rcfg.CodexSubscription.Enabled {
		opts := []chat.CodexSubscriptionOption{
			chat.WithCodexSubscriptionLogger(c.Logger.With().Str("component", "chat").Str("provider", "codex-subscription").Logger()),
		}
		if rcfg.CodexSubscription.AuthPath != "" {
			opts = append(opts, chat.WithCodexSubscriptionAuthPath(rcfg.CodexSubscription.AuthPath))
		}
		if timeout > 0 {
			opts = append(opts, chat.WithCodexSubscriptionTimeout(timeout))
		}
		if rcfg.CodexSubscription.EffortLevel != "" {
			opts = append(opts, chat.WithCodexSubscriptionEffortLevel(rcfg.CodexSubscription.EffortLevel))
		}
		if len(openaiCatalog) > 0 {
			opts = append(opts, chat.WithCodexSubscriptionModelCatalog(openaiCatalog))
		}
		if err := subSet.Add("codex-subscription", chat.NewCodexSubscriptionClient(rcfg.CodexSubscription.Model, opts...), chat.KindRecipient("codex-subscription", "", "")); err != nil {
			return err
		}
	}
	if rcfg.ClaudeSubscription.Enabled {
		opts := []chat.ClaudeSubscriptionOption{
			chat.WithClaudeSubscriptionLogger(c.Logger.With().Str("component", "chat").Str("provider", "claude-subscription").Logger()),
		}
		if rcfg.ClaudeSubscription.AuthPath != "" {
			opts = append(opts, chat.WithClaudeSubscriptionAuthPath(rcfg.ClaudeSubscription.AuthPath))
		}
		if timeout > 0 {
			opts = append(opts, chat.WithClaudeSubscriptionTimeout(timeout))
		}
		if rcfg.ClaudeSubscription.MaxTokens > 0 {
			opts = append(opts, chat.WithClaudeSubscriptionMaxTokens(rcfg.ClaudeSubscription.MaxTokens))
		}
		if rcfg.ClaudeSubscription.ThinkingBudget > 0 {
			opts = append(opts, chat.WithClaudeSubscriptionThinkingBudget(rcfg.ClaudeSubscription.ThinkingBudget))
		}
		if rcfg.ClaudeSubscription.UserAgent != "" {
			opts = append(opts, chat.WithClaudeSubscriptionUserAgent(rcfg.ClaudeSubscription.UserAgent))
		}
		if len(anthropicCatalog) > 0 {
			opts = append(opts, chat.WithClaudeSubscriptionModelCatalog(anthropicCatalog))
		}
		if err := subSet.Add("claude-subscription", chat.NewClaudeSubscriptionClient(rcfg.ClaudeSubscription.Model, opts...), chat.KindRecipient("claude-subscription", "", "")); err != nil {
			return err
		}
	}
	if rcfg.Anthropic.Enabled {
		if rcfg.Anthropic.APIKey == "" {
			return fmt.Errorf("chat.router.anthropic: api_key is required when anthropic sub-provider is enabled")
		}
		endpoint, _, _ := routerSubEndpoint(cfg, "anthropic")
		opts := []chat.AnthropicOption{
			chat.WithAnthropicLogger(c.Logger.With().Str("component", "chat").Str("provider", "anthropic").Logger()),
			chat.WithAnthropicMaxTokens(cfg.RouteMaxTokens("anthropic")),
			chat.WithAnthropicModelCatalog(anthropicCatalog),
		}
		if timeout > 0 {
			opts = append(opts, chat.WithAnthropicTimeout(timeout))
		}
		if err := subSet.Add("anthropic", chat.NewAnthropicClient(endpoint, rcfg.Anthropic.APIKey, rcfg.Anthropic.Model, opts...), chat.KindRecipient("anthropic", endpoint, "")); err != nil {
			return err
		}
	}
	if rcfg.HTTP.Enabled {
		rcfg.HTTP.Endpoint, _, _ = routerSubEndpoint(cfg, "http")
		if rcfg.HTTP.APIKey == "" {
			rcfg.HTTP.APIKey = cfg.APIKey
		}
		if rcfg.HTTP.Endpoint == "" || rcfg.HTTP.APIKey == "" {
			return fmt.Errorf("chat.router.http: endpoint and api_key are required when http sub-provider is enabled")
		}
		// model is optional: chat.model promotes to the fallback at
		// startup, and prefix-routed requests pin via WithModel — so an
		// empty router.http.model is fine as long as one of those paths
		// supplies one. Naked calls with no override and no chat.model
		// fail at request time with ErrEmptyModel.
		if rcfg.HTTP.Model == "" && cfg.Model == "" {
			c.Logger.Warn().Msg("chat.router.http: model unset and chat.model unset — naked http calls will fail with ErrEmptyModel")
		}
		opts := []chat.ClientOption{
			chat.WithLogger(c.Logger.With().Str("component", "chat").Str("provider", "http").Logger()),
		}
		if timeout > 0 {
			opts = append(opts, chat.WithTimeout(timeout))
		}
		// Cap output tokens. Without this the request goes out with
		// max_tokens omitted; bedrock-access-gateway then substitutes
		// the model's hard max output (e.g. 128k for glm-5), which
		// collapses the usable input budget and triggers
		// "maximum context length exceeded" on legitimate prompts.
		// Per-subprovider override via chat.router.http.max_tokens
		// wins over the chat-level default.
		httpMaxTokens := cfg.RouteMaxTokens("http")
		if httpMaxTokens > 0 {
			opts = append(opts, chat.WithMaxTokens(httpMaxTokens))
		}
		opts = append(opts, reasoningVars, samplingOpt)
		if err := subSet.Add("http", chat.NewClient(rcfg.HTTP.Endpoint, rcfg.HTTP.APIKey, rcfg.HTTP.Model, opts...), chat.KindRecipient("http", rcfg.HTTP.Endpoint, "")); err != nil {
			return err
		}
	}
	if err := c.addNamedEndpoints(cfg, subSet, timeout, reasoningVars, samplingOpt); err != nil {
		return err
	}
	if rcfg.Vertex.Enabled {
		if rcfg.Vertex.APIKey == "" || rcfg.Vertex.ProjectID == "" {
			return fmt.Errorf("chat.router.vertex: api_key and project_id are required when vertex sub-provider is enabled")
		}
		if rcfg.Vertex.Model == "" && cfg.Model == "" {
			c.Logger.Warn().Msg("chat.router.vertex: model unset and chat.model unset — naked vertex calls will fail with ErrEmptyModel")
		}
		endpoint, _, _ := routerSubEndpoint(cfg, "vertex")
		opts := []chat.ClientOption{
			chat.WithLogger(c.Logger.With().Str("component", "chat").Str("provider", "vertex").Logger()),
			// Vertex's OpenAI-compat surface rejects the Bearer header unless
			// the value is a GCP OAuth access token. API keys go in
			// `X-Goog-Api-Key` with no prefix — the HTTP body is otherwise
			// identical to every other OpenAI-compat endpoint.
			chat.WithAuthHeader("X-Goog-Api-Key", ""),
			// Google's OpenAI page lists no level above high and no
			// thinking cap beside a level (GitHub #1259).
			chat.WithReasoningCeiling(chat.ReasoningEffortHigh),
			chat.WithoutReasoningBudget(),
		}
		// Vertex's openapi surface only implements /v1/chat/completions
		// — /v1/models 404s with Google's HTML error page. Always pin
		// a static catalog (even an empty one) so the model-discovery
		// surface never falls through to that 404; source the contents
		// from pricing.yaml entries with the "google/" publisher prefix.
		// All Vertex IDs MUST carry the "google/" publisher prefix or
		// the OpenAI-compat surface rejects them with "Malformed
		// publisher model … expected '<publisher>/<model>'".
		opts = append(opts, chat.WithStaticModelList(vertexCatalog))
		if len(vertexCatalog) == 0 {
			c.Logger.Warn().Msg("chat.router.vertex: no google/* entries in pricing.yaml — model discovery for vertex will return an empty list")
		}
		if timeout > 0 {
			opts = append(opts, chat.WithTimeout(timeout))
		}
		if rcfg.Vertex.MaxTokens > 0 {
			opts = append(opts, chat.WithMaxTokens(rcfg.Vertex.MaxTokens))
		}
		opts = append(opts, reasoningVars, samplingOpt)
		if err := subSet.Add("vertex", chat.NewClient(endpoint, rcfg.Vertex.APIKey, rcfg.Vertex.Model, opts...), chat.KindRecipient("vertex", endpoint, "")); err != nil {
			return err
		}
	}
	if rcfg.OpenRouter.Enabled {
		if rcfg.OpenRouter.APIKey == "" {
			return fmt.Errorf("chat.router.openrouter: api_key is required when openrouter sub-provider is enabled")
		}
		if rcfg.OpenRouter.Model == "" && cfg.Model == "" {
			c.Logger.Warn().Msg("chat.router.openrouter: model unset and chat.model unset — naked openrouter calls will fail with ErrEmptyModel")
		}
		endpoint, _, _ := routerSubEndpoint(cfg, "openrouter")
		opts := []chat.ClientOption{
			chat.WithLogger(c.Logger.With().Str("component", "chat").Str("provider", "openrouter").Logger()),
			// App-attribution headers. Default to identifying vornik by
			// name + build version (NOT a website URL) so the daemon
			// shows up coherently in OpenRouter's analytics without
			// advertising a domain. Operators override per config.
			chat.WithExtraHeaders(openRouterAttributionHeaders(c.Version(), rcfg.OpenRouter.Referer, rcfg.OpenRouter.Title)),
			chat.WithOpenRouterCaching(),
			// Its cap and a level exclude each other (GitHub #1259).
			chat.WithoutReasoningBudget(),
		}
		// free_only: surface only zero-cost models in discovery so
		// `vornikctl models list` against OpenRouter's 300+ catalogue is
		// actionable, matching the guard applied to completions below.
		if rcfg.OpenRouter.FreeOnly {
			opts = append(opts, chat.WithModelListFilter(func(m chat.ModelInfo) bool {
				return chat.IsFreeModel(m.ID)
			}))
		}
		if timeout > 0 {
			opts = append(opts, chat.WithTimeout(timeout))
		}
		orMaxTokens := cfg.RouteMaxTokens("openrouter")
		if orMaxTokens > 0 {
			opts = append(opts, chat.WithMaxTokens(orMaxTokens))
		}
		opts = append(opts, reasoningVars, samplingOpt)
		var orProvider chat.Provider = chat.NewClient(endpoint, rcfg.OpenRouter.APIKey, rcfg.OpenRouter.Model, opts...)
		// free_only: hard-guard against accidental paid spend. Reject any
		// non-":free" model before it hits the wire. Opt-in — default
		// false leaves paid models reachable.
		if rcfg.OpenRouter.FreeOnly {
			orProvider = chat.NewFreeOnlyProvider(orProvider)
		}
		if err := subSet.Add("openrouter", orProvider, chat.KindRecipient("openrouter", endpoint, "")); err != nil {
			return err
		}
	}
	if rcfg.OllamaCloud.Enabled {
		if rcfg.OllamaCloud.APIKey == "" {
			return fmt.Errorf("chat.router.ollama_cloud: api_key is required when ollama_cloud sub-provider is enabled")
		}
		if rcfg.OllamaCloud.Model == "" && cfg.Model == "" {
			c.Logger.Warn().Msg("chat.router.ollama_cloud: model unset and chat.model unset — naked ollama_cloud calls will fail with ErrEmptyModel")
		}
		endpoint, _, _ := routerSubEndpoint(cfg, "ollama_cloud")
		opts := []chat.ClientOption{
			chat.WithLogger(c.Logger.With().Str("component", "chat").Str("provider", "ollama_cloud").Logger()),
			chat.WithoutReasoningBudget(), // no such field (GitHub #1259)
		}
		if timeout > 0 {
			opts = append(opts, chat.WithTimeout(timeout))
		}
		maxTokens := cfg.RouteMaxTokens("ollama_cloud")
		if maxTokens > 0 {
			opts = append(opts, chat.WithMaxTokens(maxTokens))
		}
		opts = append(opts, reasoningVars, samplingOpt)
		if err := subSet.Add("ollama_cloud", chat.NewClient(endpoint, rcfg.OllamaCloud.APIKey, rcfg.OllamaCloud.Model, opts...), chat.KindRecipient("ollama_cloud", endpoint, "")); err != nil {
			return err
		}
	}
	if rcfg.Bedrock.Enabled {
		if rcfg.Bedrock.Region == "" {
			return fmt.Errorf("chat.router.bedrock: region is required when bedrock sub-provider is enabled")
		}
		if rcfg.Bedrock.Model == "" && cfg.Model == "" {
			c.Logger.Warn().Msg("chat.router.bedrock: model unset and chat.model unset — naked bedrock calls will fail with ErrEmptyModel")
		}
		bedrockOpts := []chat.BedrockOption{
			chat.WithBedrockLogger(c.Logger.With().Str("component", "chat").Str("provider", "bedrock").Logger()),
			// Live discovery via the bedrock control plane —
			// ListFoundationModels gets the operator the live catalog
			// for the region, cached for 24h. Falls back to the
			// pricing-derived list if the call errors (missing IAM
			// permission, transient outage).
			chat.WithBedrockLiveCatalog(24 * time.Hour),
			// A model served only through an inference profile uses the
			// regional one; global only on opt-in (GitHub #1037).
			chat.WithBedrockGlobalInferenceProfiles(rcfg.Bedrock.AllowGlobalInferenceProfiles),
		}
		if len(bedrockFallbackCatalog) > 0 {
			bedrockOpts = append(bedrockOpts, chat.WithBedrockStaticModelList(bedrockFallbackCatalog))
		}
		if timeout > 0 {
			bedrockOpts = append(bedrockOpts, chat.WithBedrockTimeout(timeout))
		}
		// Cap output tokens — same reasoning as the http sub-provider:
		// without it Bedrock applies the model's hard max output
		// (often 128k+) which collapses the input budget on
		// long-context models. chat.router.bedrock.max_tokens wins
		// over the chat-level default.
		bedrockMaxTokens := cfg.RouteMaxTokens("bedrock")
		if bedrockMaxTokens > 0 {
			bedrockOpts = append(bedrockOpts, chat.WithBedrockMaxTokens(bedrockMaxTokens))
		}
		bedrockClient, err := chat.NewBedrockProvider(context.Background(), rcfg.Bedrock.Region, rcfg.Bedrock.Model, bedrockOpts...)
		if err != nil {
			return fmt.Errorf("chat.router.bedrock: %w", err)
		}
		if err := subSet.Add("bedrock", bedrockClient, chat.KindRecipient("bedrock", "", rcfg.Bedrock.Region)); err != nil {
			return err
		}
	}

	subs := subSet.Map()
	if len(subs) == 0 {
		return fmt.Errorf("chat.router: no sub-providers enabled (set router.claude_cli.enabled / claude_subscription.enabled / anthropic.enabled / codex_cli.enabled / codex_subscription.enabled / http.enabled / vertex.enabled / bedrock.enabled, or add an entry to router.endpoints)")
	}

	// Default sub-provider — the fallback for requests that don't
	// match any route, and the dispatcher's own default.
	defaultKind := rcfg.Default
	if defaultKind == "" {
		// Pick a sensible default when operator didn't specify:
		// prefer http (our Bedrock gateway) → claude-subscription →
		// codex-subscription → claude-cli → codex-cli. http first
		// because the current deployment leans on it heavily; the
		// subscription paths are there for plan-billed calls.
		// ollama_cloud is listed last (before the CLI subprocess kinds)
		// deliberately — see ChatOllamaCloudSubConfig: it has no
		// auto-added default route, so it should never become an
		// *implicit* daemon-wide default either. An operator who wants
		// it must set router.default: ollama_cloud explicitly.
		// anthropic is last: adding a paid key must not move calls away from
		// a provider that already serves them (#1237).
		for _, k := range []string{"http", "claude-subscription", "codex-subscription", "vertex", "openrouter", "ollama_cloud", "claude-cli", "codex-cli", "anthropic"} {
			if _, ok := subs[k]; ok {
				defaultKind = k
				break
			}
		}
	}
	if defaultKind == "" {
		// A named endpoint is never picked implicitly (GitHub #819).
		return fmt.Errorf("chat.router: only named endpoints are configured; set chat.router.default (enabled: %s)", strings.Join(slices.Sorted(maps.Keys(subs)), ", "))
	}
	fallback, ok := subs[defaultKind]
	if !ok {
		return fmt.Errorf("chat.router.default=%q names a sub-provider that isn't enabled", defaultKind)
	}

	// Promote top-level chat.model to the fallback's effective default.
	// Without this, chat.model was silently ignored under provider=router
	// — operators set it, the dispatcher's non-WithModel calls landed on
	// the fallback, and the fallback ran whatever its router.<sub>.model
	// happened to be. Pinning the fallback via WithModel keeps the route
	// table's references to the unpinned sub-provider intact (per-prefix
	// requests still go through WithModel(req.Model) and ignore this
	// pin) but gives autonomy / telegram / dispatcher calls a single
	// source of truth for "what does the global default model mean".
	// router.<sub>.model remains the build-time default for each sub-
	// provider, used when chat.model is empty and no per-request override
	// is supplied.
	fallbackPinSource := "router.sub.model"
	if cfg.Model != "" {
		if o, ok := fallback.(chat.ModelOverridable); ok {
			fallback = o.WithModel(cfg.Model)
			fallbackPinSource = "chat.model"
		}
	}

	// Routes. When operator left the list empty, install a sensible
	// default table. The claude-* prefix prefers claude-subscription
	// when enabled, falls back to claude-cli otherwise — that way
	// upgrading to the direct-API provider is a one-line config
	// change, and existing CLI-only deployments keep working
	// unchanged. Same logic applied to codex-* prefixes.
	//
	// 2026-05-28 (B-11): sparse operator routes used to silently fall
	// through to the default sub-provider for un-routed prefixes. A
	// fresh install with routes:[{prefix:"google/",kind:"vertex"}]
	// would send "openai.gpt-oss-120b-1:0" to Vertex, which rejects
	// the Bedrock-shape model ID with a 400. Operator never had a
	// chance to know what prefixes the system expects. Now defaults
	// are APPENDED to the operator's routes (operator wins on
	// duplicate prefix; the first match in the merged list is what
	// the router uses) so any enabled sub-provider gets its canonical
	// prefixes covered even when the operator's routes list is short.
	routeConfigs := rcfg.Routes
	if len(routeConfigs) == 0 {
		routeConfigs = defaultRouterRoutesForSubs(subs)
	} else {
		routeConfigs = mergeWithDefaultRoutes(routeConfigs, defaultRouterRoutesForSubs(subs))
	}

	var routes []chat.Route
	for i, rc := range routeConfigs {
		sub, ok := subs[rc.Kind]
		if !ok {
			c.Logger.Warn().
				Str("route_prefix", rc.Prefix).
				Str("route_kind", rc.Kind).
				Msg("chat.router: route names a sub-provider that isn't enabled — dropping")
			continue
		}
		// Only the operator's own routes: a built-in one behind them is meant
		// to give way.
		if i < len(rcfg.Routes) && rc.Suffix == "" {
			if earlier, ok := shadowingRoute(routes, rc.Prefix); ok {
				c.Logger.Warn().
					Str("route_prefix", rc.Prefix).
					Str("route_kind", rc.Kind).
					Str("earlier_prefix", earlier.Prefix).
					Str("earlier_kind", earlier.Name).
					Msg("chat.router: route is never used, because an earlier route matches every model it names; put the longer prefix first")
			}
		}
		// Per-route bounded queue (hardening sub-item 4). When the
		// operator configured queue_depth > 0, wrap the sub-provider
		// in a depth-N semaphore so autonomy bursts don't slam the
		// upstream; drop-at-cap surfaces as *chat.RouteOverflowError
		// which the chat-proxy maps to HTTP 503. depth ≤ 0 keeps
		// the legacy fire-all-in-parallel path.
		if rc.QueueDepth > 0 {
			timeout := time.Duration(rc.QueueTimeoutMs) * time.Millisecond
			// observabilityRegistry() returns a concrete *prometheus.Registry
			// that is nil during early startup (observability inits after
			// chat). Pass it as a true-nil prometheus.Registerer interface
			// rather than a typed-nil pointer, so the route-queue metrics
			// constructor's nil-guard works and we don't crash-loop the
			// daemon (regression: 2026-06-03). route-queue metrics for
			// startup-built routes are simply absent; throttling still works.
			var reg prometheus.Registerer
			if r := c.observabilityRegistry(); r != nil {
				reg = r
			}
			sub = chat.NewBoundedRouteProvider(sub, rc.Kind, rc.QueueDepth, timeout, reg)
		}
		if rc.StripPrefix {
			sub = chat.NewStripPrefixProvider(sub, rc.Prefix)
		}
		routes = append(routes, chat.Route{Prefix: rc.Prefix, Suffix: rc.Suffix, Provider: sub, Name: rc.Kind})
	}

	// A model's model_limits reasoning level reaches the daemon's own chat
	// calls too (reasoning control design, amendment 2026-12-05, GitHub
	// #1017): a call that carries no level gets the model's. Unconditional,
	// inside the health gate when that is on, so the chain is
	// (gate ->) reasoning default -> bounded queue -> sub-provider.
	// GitHub #1228: an enabled kind with no route gets a serving instance,
	// wrapped below like a route's provider, so a client call pinned to it by
	// listing passes the same reasoning defaults and health gate. It has no
	// queue, as an unrouted call has none.
	serving := servingInstancesForUnroutedKinds(subs, routes, defaultKind)
	if err := checkClientListProviders(rcfg.ClientListProviders, subs); err != nil {
		return err
	}
	if defaults := reasoningDefaults(c.Config); len(defaults) > 0 {
		for i := range routes {
			routes[i].Provider = chat.NewReasoningDefaultProvider(routes[i].Provider, defaults)
		}
		fallback = chat.NewReasoningDefaultProvider(fallback, defaults)
		for k, p := range serving {
			serving[k] = chat.NewReasoningDefaultProvider(p, defaults)
		}
	}

	// Model-health circuit breaker (LLD 2026-07-11-model-health): wrap each
	// route's provider AND the fallback in a HealthGatedProvider sharing ONE
	// registry, so every (route, model) across the router has exactly one
	// breaker. A model that fails hard fast-rejects with *ModelUnhealthyError
	// (chat-proxy → 503 MODEL_UNHEALTHY; executor → immediate fail-over).
	// Disabled → no wrap (byte-for-byte today's chain).
	if healthCfg, ok := resolveChatHealthConfig(rcfg.Health); ok {
		reg := &sync.Map{}
		onChange := c.modelHealthStateChangeHook()
		wrap := func(p chat.Provider, name string) chat.Provider {
			gated := chat.NewHealthGatedProvider(p, name, reg, healthCfg)
			if hg, isGate := gated.(*chat.HealthGatedProvider); isGate {
				return hg.WithStateChangeHook(onChange)
			}
			return gated
		}
		for i := range routes {
			routes[i].Provider = wrap(routes[i].Provider, routes[i].Name)
		}
		fallbackName := "fallback"
		if _, named := config.NamedEndpointKind(defaultKind); named {
			fallbackName = defaultKind // one breaker per endpoint (GitHub #819)
		}
		fallback = wrap(fallback, fallbackName)
		for k, p := range serving {
			serving[k] = wrap(p, k) // the one registry: one breaker per (kind, model)
		}
		c.Logger.Info().Msg("chat: model-health circuit breaker enabled")
	}

	router, err := chat.NewRouter(fallback, routes,
		chat.WithRouterLogger(c.Logger.With().Str("component", "chat").Str("provider", "router").Logger()),
		// Pass the named sub-provider map so router.ListModels can
		// enumerate every enabled provider — even ones that aren't
		// referenced by an explicit route.
		chat.WithRouterSubs(subs),
		// The serving instances of enabled kinds with no route (#1228).
		chat.WithRouterServing(serving),
		// Label the fallback so the unrouted-model dispatch path
		// can decide whether to forward the request's model name.
		// bedrock/http/vertex honour the request; CLI kinds ignore
		// it (they refuse arbitrary model IDs).
		chat.WithRouterFallbackName(defaultKind),
		// chat.model takes its own prefix route when that is not
		// router.default (nonswarm-llm-fallback design §11.2(a), #620).
		chat.WithRouterDefaultModel(cfg.Model),
	)
	if err != nil {
		return fmt.Errorf("chat.router: %w", err)
	}
	// A chat.model with no usable twin fails every chat turn in a quota
	// outage; say so at startup (design §11.2(b), #620). The doctor's
	// chat_model_fallback check reports the same findings.
	for _, f := range chat.ModelFallbackFindings(cfg.Model, cfg.Router.ModelFallbacks, router.RouteOf) {
		c.Logger.Warn().Str("chat_model", cfg.Model).Msg("chat: " + f)
	}
	// Non-swarm model fallback (LLD 2026-07-18-nonswarm-llm-fallback-design.md):
	// wrap the router so an in-daemon caller (dispatcher/autonomy/wizard +
	// pinned workers) hitting an open circuit (MODEL_UNHEALTHY) retries once on
	// the configured per-model twin, then auto-returns to the primary when its
	// circuit recloses. Agent calls are scoped out via WithoutModelFallback (set
	// by the chat proxy). Only wrap when a map is configured — otherwise the
	// router is used directly (no extra layer).
	if len(cfg.Router.ModelFallbacks) > 0 {
		c.ChatClient = chat.NewFallbackProvider(router, cfg.Router.ModelFallbacks,
			c.Logger.With().Str("component", "chat").Str("provider", "fallback").Logger())
	} else {
		c.ChatClient = router
	}
	c.chatRouter = router

	enabledKinds := make([]string, 0, len(subs))
	for k := range subs {
		enabledKinds = append(enabledKinds, k)
	}
	c.Logger.Info().
		Str("provider", "router").
		Str("default", defaultKind).
		Strs("enabled_subs", enabledKinds).
		Int("routes", len(routes)).
		Str("fallback_model", fallback.Model()).
		Str("fallback_pin_source", fallbackPinSource).
		Str("default_model_route", router.DefaultModelRoute()).
		Msg("chat client configured")
	return nil
}

// defaultRouterRoutesForSubs returns a model-prefix → sub-provider
// table built against the currently-enabled sub-providers. Each
// prefix picks the first candidate that's actually registered, so
// the operator doesn't get a dropped-route warning just because
// they haven't flipped every provider on.
//
// Claude models prefer the direct API; the CLI subprocess is the
// fallback. Codex models follow the same logic. Entries whose
// candidates are all disabled are omitted — whichever default the
// fallback provider exposes handles them.
func defaultRouterRoutesForSubs(subs map[string]chat.Provider) []config.ChatRouteConfig {
	var out []config.ChatRouteConfig
	add := func(prefix string, candidates ...string) {
		for _, k := range candidates {
			if _, ok := subs[k]; ok {
				out = append(out, config.ChatRouteConfig{Prefix: prefix, Kind: k})
				return
			}
		}
	}
	// OpenRouter free-tier routing comes FIRST so the ":free" suffix
	// route is evaluated ahead of any vendor-prefix route below (e.g.
	// "google/" → vertex). The router gives suffix matches precedence
	// regardless of order, but keeping them first also makes the
	// rendered route table read intuitively. openrouter/ covers
	// openrouter/auto and OpenRouter-namespaced IDs.
	if _, ok := subs["openrouter"]; ok {
		out = append(out,
			config.ChatRouteConfig{Suffix: chat.FreeModelSuffix, Kind: "openrouter"},
			config.ChatRouteConfig{Prefix: "openrouter/", Kind: "openrouter"},
		)
	}
	// Subscription / CLI providers — preferred over generic Bedrock
	// for matching prefixes (Anthropic + OpenAI native).
	// A plan (the subscription, or the CLI signed in to one) keeps claude- when
	// an API key is added, so the key never moves its calls to paid use by
	// itself (#1237).
	add("claude-", "claude-subscription", "claude-cli", "anthropic", "anthropic.")
	add("gpt-", "codex-subscription", "codex-cli")
	add("o3-", "codex-subscription", "codex-cli")
	add("o4-", "codex-subscription", "codex-cli")
	add("codex", "codex-subscription", "codex-cli")
	// Vertex prefixes.
	add("gemini-", "vertex")
	add("google/", "vertex")
	// Bedrock publisher prefixes. The Bedrock model-ID convention is
	// "<publisher>.<model>-<version>:<inference-profile>" — e.g.
	// "openai.gpt-oss-120b-1:0", "anthropic.claude-sonnet-4-5",
	// "amazon.nova-pro-v1:0". Every publisher Bedrock supports gets
	// a default route so fresh installs don't trip on the "Malformed
	// publisher model" 400 that Vertex returns for cross-namespace
	// model IDs (observed 2026-05-28 on companion-rag-ingest task
	// where sparse routes sent openai.gpt-oss-120b-1:0 to Vertex).
	add("amazon.", "bedrock")
	add("anthropic.", "bedrock")
	add("cohere.", "bedrock")
	add("deepseek.", "bedrock")
	add("global.", "bedrock") // cross-region inference profiles
	add("meta.", "bedrock")
	add("minimax.", "bedrock")
	add("mistral.", "bedrock")
	add("moonshot.", "bedrock")
	add("moonshotai.", "bedrock")
	add("nvidia.", "bedrock")
	add("openai.", "bedrock")
	add("qwen.", "bedrock")
	add("stability.", "bedrock")
	add("writer.", "bedrock")
	add("zai.", "bedrock")
	// Deliberately NO default route for "ollama_cloud" here, even when
	// it's enabled. Ollama Cloud's catalogue re-hosts other vendors'
	// models under their own bare names — e.g. "gpt-oss" (collides
	// with the "gpt-" default above → codex-subscription) and
	// "gemini-3-flash-preview" (collides with "gemini-" → vertex,
	// literally Google's own model under Google's own name). A
	// hardcoded default here would risk silently stealing traffic from
	// real GPT/Gemini requests the next time Ollama Cloud adds a
	// rehosted family with a colliding prefix. Operators reach
	// ollama_cloud via router.default or explicit router.routes
	// entries instead — see ChatOllamaCloudSubConfig and
	// https://docs.vornik.io §2.2/§4.
	return out
}

// mergeWithDefaultRoutes returns user routes first, then appends
// every default route whose prefix isn't already covered by a user
// route. First-match-wins semantics in the router mean user routes
// take precedence on duplicate prefixes; defaults fill the gaps.
//
// Kept as a free function so the merge logic is testable without
// booting the whole chat sub-system.
func mergeWithDefaultRoutes(user, defaults []config.ChatRouteConfig) []config.ChatRouteConfig {
	// Key on the (prefix, suffix) pair, not prefix alone: suffix routes
	// (OpenRouter's ":free") all carry Prefix=="" and would collide with
	// a legacy empty-prefix catch-all under a prefix-only key, dropping
	// one of them. The NUL separator can't appear in a model string so
	// the composite key is unambiguous.
	key := func(r config.ChatRouteConfig) string { return r.Prefix + "\x00" + r.Suffix }
	seen := make(map[string]struct{}, len(user))
	for _, r := range user {
		seen[key(r)] = struct{}{}
	}
	merged := make([]config.ChatRouteConfig, 0, len(user)+len(defaults))
	merged = append(merged, user...)
	for _, d := range defaults {
		if _, ok := seen[key(d)]; ok {
			continue
		}
		merged = append(merged, d)
	}
	return merged
}

// openRouterAttributionHeaders builds the HTTP-Referer / X-Title pair
// OpenRouter uses for app attribution. Defaults identify vornik by name +
// build version (no website URL, per operator preference): referer
// "vornik/<version>", title "vornik". Operator config overrides either.
//
// buildVersion is the daemon's live version; it used to be version.Default,
// which meant every deployment attributed itself to the same stale constant in
// OpenRouter's analytics regardless of what was actually running. Empty falls
// back to the constant, which is all an unidentifiable build can honestly say.
func openRouterAttributionHeaders(buildVersion, referer, title string) map[string]string {
	if referer == "" {
		v := strings.TrimSpace(buildVersion)
		if v == "" {
			v = version.Default
		}
		referer = "vornik/" + v
	}
	if title == "" {
		title = "vornik"
	}
	return map[string]string{
		"HTTP-Referer": referer,
		"X-Title":      title,
	}
}

func (c *Container) waitForChatProviderReady(ctx context.Context) {
	if c.ChatClient == nil {
		return
	}
	pg, ok := c.ChatClient.(chat.Pinger)
	if !ok {
		c.Logger.Debug().Msg("chat readiness gate: provider does not implement Pinger — skipping")
		return
	}
	const totalBudget = 30 * time.Second
	deadline := time.Now().Add(totalBudget)
	delay := 250 * time.Millisecond
	const maxDelay = 4 * time.Second
	attempt := 0
	for {
		attempt++
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := pg.Ping(probeCtx)
		cancel()
		if err == nil {
			c.Logger.Info().Int("attempt", attempt).Msg("chat readiness gate: provider ready")
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			c.Logger.Warn().Err(err).Int("attempt", attempt).Dur("budget", totalBudget).
				Msg("chat readiness gate: provider not ready within budget — proceeding (infra-retry will catch first-call failures)")
			return
		}
		c.Logger.Debug().Err(err).Int("attempt", attempt).Dur("next_delay", delay).
			Msg("chat readiness gate: ping failed, will retry")
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay < maxDelay {
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
}

// routerSubEndpoint is chat.RouterSubEndpoint: the endpoint a router
// sub-provider of kind calls. The resolution moved to internal/chat so the
// Art 15 report reads it in the same place (GDPR design §4.22, #470).
func routerSubEndpoint(cfg config.ChatConfig, kind string) (endpoint string, cli, ok bool) {
	return chat.RouterSubEndpoint(cfg, kind)
}

// reasoningTemplateVariables maps each model with a
// reasoning_template_variable to that variable (GitHub #869, reasoning
// control design B4). Nil when the config sets none.
// reasoningDefaults maps each model to its model_limits level and cap, for
// the router's reasoning-default decorator (GitHub #1017).
func reasoningDefaults(cfg *config.Config) map[string]chat.ReasoningDefault {
	if cfg == nil {
		return nil
	}
	var out map[string]chat.ReasoningDefault
	for model, limit := range cfg.Runtime.AgentLLM.ModelLimits {
		level, _ := config.ModelReasoningLevel(limit.Reasoning) // an unknown one is ignored; executorModelLimits logs it
		if level == "" && limit.ReasoningBudgetTokens == 0 {
			continue
		}
		if out == nil {
			out = map[string]chat.ReasoningDefault{}
		}
		out[model] = chat.ReasoningDefault{Level: level, BudgetTokens: limit.ReasoningBudgetTokens}
	}
	return out
}

// modelSampling is runtime.agent_llm.model_limits' sampling blocks, per
// model, for the OpenAI-compatible clients (GitHub #1041). Nil when none.
func modelSampling(cfg *config.Config) map[string]chat.Sampling {
	if cfg == nil {
		return nil
	}
	var out map[string]chat.Sampling
	for model, limit := range cfg.Runtime.AgentLLM.ModelLimits {
		s := limit.Sampling
		if s.IsZero() {
			continue
		}
		if out == nil {
			out = map[string]chat.Sampling{}
		}
		out[model] = chat.Sampling{
			Temperature: s.Temperature, TopP: s.TopP, TopK: s.TopK, MinP: s.MinP,
			PresencePenalty: s.PresencePenalty, FrequencyPenalty: s.FrequencyPenalty,
			RepetitionPenalty: s.RepetitionPenalty,
		}
	}
	return out
}

func reasoningTemplateVariables(cfg *config.Config) map[string]string {
	if cfg == nil {
		return nil
	}
	var out map[string]string
	for model, limit := range cfg.Runtime.AgentLLM.ModelLimits {
		if limit.ReasoningTemplateVariable == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[model] = limit.ReasoningTemplateVariable
	}
	return out
}

// servingInstancesForUnroutedKinds returns the bare sub-provider of each
// enabled kind that neither a route nor router.default serves (GitHub
// #1228). The caller wraps them as it wraps routes.
func servingInstancesForUnroutedKinds(subs map[string]chat.Provider, routes []chat.Route, defaultKind string) map[string]chat.Provider {
	routed := map[string]bool{defaultKind: true}
	for _, r := range routes {
		routed[r.Name] = true
	}
	out := map[string]chat.Provider{}
	for kind, sub := range subs {
		if !routed[kind] && sub != nil {
			out[kind] = sub
		}
	}
	return out
}

// shadowingRoute is the first route that takes every model prefix would match:
// the router uses the first matching prefix, not the longest (GitHub #819).
func shadowingRoute(routes []chat.Route, prefix string) (chat.Route, bool) {
	for _, r := range routes {
		catchAll := r.Prefix == "" && r.Suffix == ""
		if catchAll || (r.Prefix != "" && strings.HasPrefix(prefix, r.Prefix)) {
			return r, true
		}
	}
	return chat.Route{}, false
}

// checkClientListProviders refuses a client_list_providers name that is not
// an enabled sub-provider, naming the enabled ones (GitHub #1228).
func checkClientListProviders(names []string, subs map[string]chat.Provider) error {
	for _, n := range names {
		if _, ok := subs[n]; !ok {
			return fmt.Errorf("chat.router.client_list_providers: %q is not an enabled sub-provider (enabled: %s)", n, strings.Join(slices.Sorted(maps.Keys(subs)), ", "))
		}
	}
	return nil
}

// addNamedEndpoints builds one client per entry of chat.router.endpoints
// (GitHub #819). Each uses its own key or none, never chat.api_key (#620), and
// has one queue for all of its calls.
func (c *Container) addNamedEndpoints(cfg config.ChatConfig, subSet *chat.SubProviders, timeout time.Duration, shared ...chat.ClientOption) error {
	for _, name := range cfg.Router.EndpointNames() {
		kind, ep := config.EndpointKind(name), cfg.Router.Endpoints[name]
		opts := append([]chat.ClientOption{
			chat.WithLogger(c.Logger.With().Str("component", "chat").Str("provider", kind).Logger()),
		}, shared...)
		if timeout > 0 {
			opts = append(opts, chat.WithTimeout(timeout))
		}
		if n := cfg.RouteMaxTokens(kind); n > 0 {
			opts = append(opts, chat.WithMaxTokens(n))
		}
		var p chat.Provider = chat.NewClient(ep.Endpoint, ep.APIKey, ep.Model, opts...)
		if ep.QueueDepth > 0 {
			var reg prometheus.Registerer // a true nil before observability starts, as for a route's queue
			if r := c.observabilityRegistry(); r != nil {
				reg = r
			}
			p = chat.NewBoundedRouteProvider(p, kind, ep.QueueDepth, time.Duration(ep.QueueTimeoutMs)*time.Millisecond, reg)
		}
		if err := subSet.Add(kind, p, chat.KindRecipient("http", ep.Endpoint, "")); err != nil {
			return err
		}
		c.Logger.Info().Str("endpoint", config.EndpointPath(name)).Bool("api_key_set", ep.APIKey != "").
			Int("queue_depth", ep.QueueDepth).Msg("chat.router: named endpoint ready")
	}
	return nil
}
