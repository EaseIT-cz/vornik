package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	bedrockctltypes "github.com/aws/aws-sdk-go-v2/service/bedrock/types"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	bedrockdoc "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"
	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/ctxerr"
)

// BedrockProvider talks directly to AWS Bedrock's Converse API using
// the AWS SDK v2's default credential chain (env vars / shared
// credentials / IAM role). It's the native replacement for the
// LiteLLM-style proxy that previously fronted Bedrock through the
// `http` sub-provider.
//
// Phase 2 scope: full text + tool-call Converse. Tools translate
// from the OpenAI function-call shape into Bedrock's toolConfig
// and ToolUseBlock results are surfaced as Message.ToolCalls.
// CompleteWithToolsStream still falls back to a single-chunk
// non-streaming Converse (Phase 3 wires ConverseStream); callers
// using the streaming entry point get the same result wrapped in
// one onText call.
type BedrockProvider struct {
	recipientTag // GDPR design §4.24: who receives the prompt
	model        string
	region       string
	maxTokens    int
	timeout      time.Duration

	client    bedrockRuntimeClient
	logger    zerolog.Logger
	metricsMu sync.Mutex
	metrics   *Metrics

	// staticModelList is the fallback catalog used when live
	// catalog discovery is disabled or fails. Typically derived
	// from pricing.yaml at the container layer.
	staticModelList []ModelInfo

	// liveCatalog controls live ListFoundationModels discovery via
	// the bedrock (control-plane) API. When non-nil the provider
	// queries Bedrock once at startup and caches the result for
	// liveCatalogTTL; misses or stale entries fall back to
	// staticModelList. nil disables live discovery entirely (the
	// historical behaviour).
	liveCatalog *bedrockLiveCatalog

	// profiles resolves inference profiles for models Bedrock serves only
	// through one (GitHub #1037); shared by WithModel clones.
	profiles            *bedrockProfiles
	allowGlobalProfiles bool
}

// bedrockLiveCatalog holds the cached output of ListFoundationModels
// and the bedrock control-plane client used to refresh it. Methods
// on *BedrockProvider lock catalogMu while reading/writing.
type bedrockLiveCatalog struct {
	client    bedrockControlClient
	ttl       time.Duration
	mu        sync.Mutex
	models    []ModelInfo
	expiresAt time.Time
	lastErr   error
}

// bedrockRuntimeClient is the subset of *bedrockruntime.Client the
// provider calls. The seam exists so the provider can guard the SDK
// calls behind panic recovery and so tests can inject a client that
// panics — reproducing the aws-sdk-go-v2 deserialize-middleware nil-deref
// observed on context-cancel during a daemon SIGTERM redeploy
// (2026-06-19; crash through ResponseErrorWrapper.HandleDeserialize) —
// to assert the provider converts that panic into an error instead of
// taking the whole daemon down. *bedrockruntime.Client satisfies it.
type bedrockRuntimeClient interface {
	Converse(ctx context.Context, params *bedrockruntime.ConverseInput, optFns ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error)
	ConverseStream(ctx context.Context, params *bedrockruntime.ConverseStreamInput, optFns ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error)
}

// BedrockOption configures a BedrockProvider at construction time.
type BedrockOption func(*BedrockProvider)

// WithBedrockMaxTokens caps inferenceConfig.maxTokens for every
// Converse call. 0 leaves the field unset, letting the model's hard
// max apply (Bedrock typically allows the per-model hard cap, often
// 128k+, which collapses the input budget on long-context models).
// Match this to chat.max_tokens in the daemon config.
func WithBedrockMaxTokens(n int) BedrockOption {
	return func(p *BedrockProvider) { p.maxTokens = n }
}

// WithBedrockTimeout overrides the per-request timeout. Defaults to
// chat.DefaultTimeout (5 minutes). Bedrock Converse is non-streaming,
// so this is the wall-clock cap for the whole request — set higher
// than the model's typical p99 generation time.
func WithBedrockTimeout(d time.Duration) BedrockOption {
	return func(p *BedrockProvider) {
		if d > 0 {
			p.timeout = d
		}
	}
}

// WithBedrockLogger wires a zerolog logger for request/response
// telemetry. Without one, the provider is silent (no zerolog default
// — that would be a hidden global dependency).
func WithBedrockLogger(l zerolog.Logger) BedrockOption {
	return func(p *BedrockProvider) { p.logger = l }
}

// WithBedrockStaticModelList populates ListModels with a curated set
// to use as a fallback when live discovery is disabled or fails.
// Typically derived from pricing.yaml at the container layer.
func WithBedrockStaticModelList(models []ModelInfo) BedrockOption {
	return func(p *BedrockProvider) { p.staticModelList = models }
}

// WithBedrockLiveCatalog enables live model-discovery via Bedrock's
// ListFoundationModels API. The first ListModels call queries the
// control plane in the provider's region and caches the result for
// ttl (capped at 24h; defaults to 24h when ttl <= 0). Failures
// (typically missing bedrock:ListFoundationModels IAM permission or
// unreachable endpoint) fall back to the static catalog. Each refresh
// is logged at debug level so operators can confirm the cache
// behaviour without a wall of info-level entries.
func WithBedrockLiveCatalog(ttl time.Duration) BedrockOption {
	return func(p *BedrockProvider) {
		if ttl <= 0 || ttl > 24*time.Hour {
			ttl = 24 * time.Hour
		}
		p.liveCatalog = &bedrockLiveCatalog{ttl: ttl}
	}
}

// WithBedrockGlobalInferenceProfiles allows a global inference profile when
// no regional one holds a model. A global profile sends the prompt to any AWS
// region, so it is off unless the operator opts in (GitHub #1037).
func WithBedrockGlobalInferenceProfiles(allow bool) BedrockOption {
	return func(p *BedrockProvider) { p.allowGlobalProfiles = allow }
}

// NewBedrockProvider builds a BedrockProvider for the given AWS
// region + default model. Credentials are resolved at call time via
// the SDK's default chain; the constructor itself doesn't fail if
// credentials are missing — the first Converse call surfaces the
// auth error.
//
// Region is required (e.g. "us-east-1"). Empty model is allowed at
// construction time as long as every Complete call goes through
// WithModel(); naked Complete on an empty model returns ErrEmptyModel.
func NewBedrockProvider(ctx context.Context, region, model string, opts ...BedrockOption) (*BedrockProvider, error) {
	if region == "" {
		return nil, fmt.Errorf("bedrock: region is required")
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("bedrock: load aws config: %w", err)
	}
	p := &BedrockProvider{
		model:   model,
		region:  region,
		timeout: DefaultTimeout,
		client:  bedrockruntime.NewFromConfig(cfg),
	}
	for _, opt := range opts {
		opt(p)
	}
	// Live catalog enabled by an option above — build the control-
	// plane client off the same aws.Config the runtime client uses,
	// so credentials, region, and shared retry policy all stay in
	// sync. Cheap (no network call here).
	ctl := bedrock.NewFromConfig(cfg)
	if p.liveCatalog != nil {
		p.liveCatalog.client = ctl
	}
	p.profiles = &bedrockProfiles{client: ctl, region: region, allowGlobal: p.allowGlobalProfiles, logger: p.logger, now: time.Now}
	return p, nil
}

// Model returns the currently-pinned default model. Empty when the
// provider was constructed without a default and per-request
// WithModel routing is the only path.
func (p *BedrockProvider) Model() string { return p.model }

// SetMetrics wires (or re-wires) the Prometheus metrics sink after
// construction. Goroutine-safe: callers can swap this concurrently
// with active Converse calls (the next call sees the new sink).
func (p *BedrockProvider) SetMetrics(m *Metrics) {
	p.metricsMu.Lock()
	p.metrics = m
	p.metricsMu.Unlock()
}

// WithModel returns a shallow-copied provider pinned to model. The
// underlying SDK client is shared (reusing the credential cache +
// HTTP connection pool) so per-request model overrides are cheap.
//
// Implements ModelOverridable so the chat router can dispatch
// per-call model selection without reconstructing the credential
// chain on every request.
//
// We can't `clone := *p` because BedrockProvider embeds a sync.Mutex
// and copying a Mutex value is unsafe (govet copylocks). Build the
// clone field-by-field with a fresh Mutex; the clone's metrics
// pointer is read once under the source's lock to avoid racing with
// SetMetrics. The clone's static model list shares the underlying
// slice (read-only post-construction).
func (p *BedrockProvider) WithModel(model string) Provider {
	p.metricsMu.Lock()
	metricsSnap := p.metrics
	p.metricsMu.Unlock()
	clone := &BedrockProvider{
		recipientTag:    p.recipientTag,
		model:           model,
		region:          p.region,
		maxTokens:       p.maxTokens,
		timeout:         p.timeout,
		client:          p.client,
		logger:          p.logger,
		metrics:         metricsSnap,
		staticModelList: p.staticModelList,
		// Share the same liveCatalog pointer — the cache is per-
		// provider, not per-clone, so a 24h cache populated by one
		// caller is reused by every WithModel-derived sibling.
		liveCatalog:         p.liveCatalog,
		profiles:            p.profiles,
		allowGlobalProfiles: p.allowGlobalProfiles,
	}
	return clone
}

// ListModels returns the Bedrock model catalog. When live discovery
// was enabled at construction (WithBedrockLiveCatalog), the provider
// queries Bedrock's ListFoundationModels API once and caches the
// result for the configured TTL — subsequent calls return cached
// rows without a network round-trip. If the live call fails (typically
// missing bedrock:ListFoundationModels IAM permission or a temporary
// service outage), the provider falls back to the static catalog so
// the model picker still shows something useful.
//
// Returns nil + no error when neither live nor static is configured.
func (p *BedrockProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if p.liveCatalog != nil {
		if live, err := p.fetchLiveCatalog(ctx); err == nil && len(live) > 0 {
			return live, nil
		}
		// Fall through to static when live failed or returned empty.
	}
	if len(p.staticModelList) == 0 {
		return nil, nil
	}
	out := make([]ModelInfo, len(p.staticModelList))
	copy(out, p.staticModelList)
	for i := range out {
		out[i].Provider = "bedrock"
		if out[i].Source == "" {
			out[i].Source = "static"
		}
	}
	return out, nil
}

// fetchLiveCatalog returns the live Bedrock catalog, hitting the
// ListFoundationModels API at most once per TTL window. Concurrent
// callers serialize on the catalog mutex; the slow path (the actual
// SDK call) runs under the lock so only one network round-trip
// happens per refresh — at the cost of briefly serializing several
// concurrent /api/v1/models requests after a cache expiry. Acceptable
// because operators typically hit /api/v1/models interactively.
func (p *BedrockProvider) fetchLiveCatalog(ctx context.Context) ([]ModelInfo, error) {
	lc := p.liveCatalog
	if lc == nil || lc.client == nil {
		return nil, fmt.Errorf("bedrock: live catalog not configured")
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if time.Now().Before(lc.expiresAt) && len(lc.models) > 0 {
		out := make([]ModelInfo, len(lc.models))
		copy(out, lc.models)
		return out, nil
	}
	// Per-request timeout: ListFoundationModels is usually <1s but
	// inherits the caller ctx's deadline. Bound it independently so
	// a slow control-plane response doesn't block /api/v1/models
	// indefinitely.
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := lc.client.ListFoundationModels(callCtx, &bedrock.ListFoundationModelsInput{
		// No filters — we want every foundation model the account
		// can see in this region, including in-progress ones the
		// model picker should surface (marked LEGACY etc. via the
		// status field on each summary, which we don't expose
		// today but could later).
	})
	if err != nil {
		lc.lastErr = err
		p.logger.Warn().Err(err).Str("region", p.region).Msg("bedrock: ListFoundationModels failed, falling back to static catalog")
		return nil, err
	}
	var profiles map[string]string // read only if a summary needs it
	models := make([]ModelInfo, 0, len(resp.ModelSummaries))
	for _, s := range resp.ModelSummaries {
		id := aws.ToString(s.ModelId)
		if id == "" {
			continue
		}
		// Skip non-text models (image/embedding) for the chat-list
		// surface — they aren't routable through Converse anyway.
		if !supportsTextChat(s) {
			continue
		}
		// List only what can be invoked (GitHub #1037): not legacy, and on
		// demand or through a usable inference profile. This drops the
		// context-window variant IDs and provisioned-only models.
		if isLegacy(s) {
			continue
		}
		if !supportsOnDemand(s) {
			if profiles == nil && p.profiles != nil {
				profiles = p.profiles.profileTable(callCtx)
			}
			if profiles[id] == "" {
				continue
			}
		}
		models = append(models, ModelInfo{
			ID:       id,
			Provider: "bedrock",
			Source:   "live",
			OwnedBy:  aws.ToString(s.ProviderName),
		})
	}
	lc.models = models
	lc.expiresAt = time.Now().Add(lc.ttl)
	lc.lastErr = nil
	p.logger.Debug().Int("count", len(models)).Str("region", p.region).Time("expires_at", lc.expiresAt).Msg("bedrock: live catalog refreshed")
	out := make([]ModelInfo, len(models))
	copy(out, models)
	return out, nil
}

// isLegacy reports a model Bedrock has marked LEGACY (GitHub #1037).
func isLegacy(s bedrockctltypes.FoundationModelSummary) bool {
	return s.ModelLifecycle != nil && s.ModelLifecycle.Status == bedrockctltypes.FoundationModelLifecycleStatusLegacy
}

// supportsOnDemand reports a model invocable by its base ID (GitHub #1037).
func supportsOnDemand(s bedrockctltypes.FoundationModelSummary) bool {
	for _, t := range s.InferenceTypesSupported {
		if t == bedrockctltypes.InferenceTypeOnDemand {
			return true
		}
	}
	return false
}

// supportsTextChat returns true when the Bedrock model summary
// advertises TEXT in its input AND output modalities. Filters out
// embedding-only and image-generation entries that the Converse API
// won't accept anyway — the alternative is the model picker showing
// IDs that fail the moment you select them.
func supportsTextChat(s bedrockctltypes.FoundationModelSummary) bool {
	hasIn, hasOut := false, false
	for _, m := range s.InputModalities {
		if m == bedrockctltypes.ModelModalityText {
			hasIn = true
			break
		}
	}
	for _, m := range s.OutputModalities {
		if m == bedrockctltypes.ModelModalityText {
			hasOut = true
			break
		}
	}
	return hasIn && hasOut
}

// Complete runs a chat completion with no tools available. Maps the
// OpenAI-shaped messages to Bedrock Converse, calls the SDK, and
// translates the response back. Cost metrics land via the parsed
// TokenUsage so the executor's spend dashboard stays accurate.
func (p *BedrockProvider) Complete(ctx context.Context, messages []Message) (*ChatResponse, error) {
	return p.sent(p.complete(ctx, messages, nil))
}

// CompleteWithTools translates the OpenAI tools into Bedrock's
// toolConfig.tools and exposes the model's ToolUseBlock responses as
// Message.ToolCalls. The dispatcher's tool-call loop keys off
// ToolCalls being non-empty, not the FinishReason — a model that
// emits both text + a tool call gets both surfaced.
func (p *BedrockProvider) CompleteWithTools(ctx context.Context, messages []Message, tools []Tool) (*ChatResponse, error) {
	return p.sent(p.complete(ctx, messages, tools))
}

// CompleteWithToolsStream uses Bedrock's ConverseStream to deliver
// per-delta text. onText is invoked with the accumulated text after
// every delta — callers that drive a typing indicator off this hook
// see the same incremental shape they'd get from any other
// streaming provider. Tool-use deltas are buffered internally and
// surfaced only on completion (incremental tool_call chunks aren't
// part of the Provider contract — the OpenAI streaming format
// emits the full call on message stop too).
//
// Falls back to non-streaming Converse if ConverseStream returns an
// initial error (e.g. model doesn't support streaming, IAM gap on
// bedrock:InvokeModelWithResponseStream). The fallback path's
// onText still gets called once with the full text so the caller's
// typing indicator updates on completion.
func (p *BedrockProvider) CompleteWithToolsStream(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	if p.model == "" {
		return nil, ErrEmptyModel
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("bedrock: cannot CompleteWithToolsStream with empty messages")
	}

	// The stream request below carries no answer schema. A Claude model's
	// call with one goes through Converse, and the answer comes whole. Other
	// families still stream without it: they may refuse the forced tool.
	if syntheticEmitResponseName(ctx) != "" && bedrockClaudeModel(p.model) != "" {
		return p.sent(p.completeAsStream(ctx, messages, tools, onText))
	}

	// Mirror the non-streaming path's response_format handling:
	// json_object on a text-only request gets a system nudge.
	if rf := ResponseFormatFromContext(ctx); rf == "json_object" && len(tools) == 0 {
		messages = appendJSONOnlySystemHint(messages)
	}

	system, bedrockMsgs, err := openAIMessagesToBedrockWithCache(messages, CacheStrategyFromContext(ctx), p.model, len(tools) > 0)
	if err != nil {
		return nil, err
	}

	input := &bedrockruntime.ConverseStreamInput{
		ModelId:  aws.String(p.profiles.invocationID(p.model)),
		Messages: bedrockMsgs,
		System:   system,
	}
	// Per-request max_tokens (from ctx) clamped to the route cap
	// (p.maxTokens) — same precedence as the non-streaming path and every
	// other client (EffectiveMaxTokens; GitHub #291, LLD 09 §8.4).
	if streamMaxTokens := EffectiveMaxTokens(ctx, p.maxTokens); streamMaxTokens > 0 {
		input.InferenceConfig = &bedrocktypes.InferenceConfiguration{
			MaxTokens: aws.Int32(int32(streamMaxTokens)),
		}
	}
	// Same reasoning hint as the non-streaming path. Carried here too so a
	// caller does not silently lose it by streaming — the streaming request is
	// built separately and would otherwise drop the field with no error.
	if effort := openAIReasoningEffort(ctx); effort != "" {
		input.AdditionalModelRequestFields = reasoningEffortDocument(effort)
	}
	if bedrockTools, terr := openAIToolsToBedrock(tools); terr != nil {
		return nil, fmt.Errorf("bedrock: translate tools: %w", terr)
	} else if len(bedrockTools) > 0 {
		input.ToolConfig = &bedrocktypes.ToolConfiguration{Tools: bedrockTools}
	}

	timeout := p.timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	out, err := p.converseStreamWithReasoning(callCtx, input)
	if err != nil {
		// Fall back to non-streaming. Models without ConverseStream
		// support return ValidationException on the first call; the
		// non-streaming fallback keeps the caller working with a
		// single onText callback at the end.
		dur := time.Since(start)
		p.recordMetrics(dur, nil, err)
		// A stream that failed because its context ended is not a model
		// without ConverseStream support: the fallback would be a second
		// full-length call on a context the caller has already given up
		// (outcome-quality LLD §S2 C6, GitHub #142).
		if cause := ctxerr.Classify(callCtx, err); cause == ctxerr.Cancelled || cause == ctxerr.Timeout {
			return nil, fmt.Errorf("bedrock ConverseStream(%s): %w", p.model, err)
		}
		if p.logger.GetLevel() <= zerolog.DebugLevel {
			p.logger.Debug().
				Str("model", p.model).
				Err(err).
				Msg("bedrock: ConverseStream failed; falling back to non-streaming Converse")
		}
		return p.sent(p.completeAsStream(ctx, messages, tools, onText))
	}

	stream := out.GetStream()
	defer func() { _ = stream.Close() }()

	resp, err := readBedrockStream(stream, p.model, onText)
	dur := time.Since(start)
	var usage *bedrocktypes.TokenUsage
	if resp != nil && resp.Usage.TotalTokens > 0 {
		usage = &bedrocktypes.TokenUsage{
			InputTokens:  aws.Int32(int32(resp.Usage.PromptTokens)),
			OutputTokens: aws.Int32(int32(resp.Usage.CompletionTokens)),
			TotalTokens:  aws.Int32(int32(resp.Usage.TotalTokens)),
		}
	}
	p.recordMetrics(dur, usage, err)
	if err != nil {
		return nil, bedrockGatewayError("ConverseStream", p.model, err)
	}
	return p.sent(resp, nil)
}

// completeAsStream answers a streaming caller through Converse, with one
// onText call for the whole text.
func (p *BedrockProvider) completeAsStream(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	resp, err := p.complete(ctx, messages, tools)
	if err != nil {
		return nil, err
	}
	if onText != nil && len(resp.Choices) > 0 {
		onText(resp.Choices[0].Message.Content)
	}
	return resp, nil
}

// readBedrockStream consumes the ConverseStreamEventStream channel
// and folds the events into a single ChatResponse. Text deltas
// stream through onText incrementally; tool-use deltas accumulate
// the JSON arguments (each chunk is a partial JSON string emitted
// over multiple events) and surface as ToolCalls on the final
// response.
//
// The reader handles every documented event member; unknown types
// are skipped silently so a future SDK enum addition doesn't break
// existing callers. Errors from the channel itself (network drop,
// throttling mid-stream) bubble up so the caller can retry.
func readBedrockStream(stream *bedrockruntime.ConverseStreamEventStream, model string, onText StreamCallback) (*ChatResponse, error) {
	resp := &ChatResponse{
		Object: "chat.completion",
		Model:  model,
	}
	var (
		textBuf      strings.Builder
		reasoningBuf strings.Builder                 // accumulated reasoning_content deltas
		toolBuilders = map[int32]*streamingToolUse{} // indexed by ContentBlockIndex
		stopReason   bedrocktypes.StopReason
		stopped      bool // messageStop came
	)

	for ev := range stream.Events() {
		switch e := ev.(type) {
		case *bedrocktypes.ConverseStreamOutputMemberMessageStart:
			// Role marker; ignored — we always emit assistant.
			_ = e

		case *bedrocktypes.ConverseStreamOutputMemberContentBlockStart:
			if e.Value.Start == nil || e.Value.ContentBlockIndex == nil {
				continue
			}
			if tu, ok := e.Value.Start.(*bedrocktypes.ContentBlockStartMemberToolUse); ok {
				toolBuilders[*e.Value.ContentBlockIndex] = &streamingToolUse{
					id:   aws.ToString(tu.Value.ToolUseId),
					name: aws.ToString(tu.Value.Name),
				}
			}

		case *bedrocktypes.ConverseStreamOutputMemberContentBlockDelta:
			if e.Value.Delta == nil {
				continue
			}
			switch d := e.Value.Delta.(type) {
			case *bedrocktypes.ContentBlockDeltaMemberText:
				textBuf.WriteString(d.Value)
				if onText != nil {
					onText(textBuf.String())
				}
			case *bedrocktypes.ContentBlockDeltaMemberToolUse:
				if e.Value.ContentBlockIndex == nil {
					continue
				}
				if b, ok := toolBuilders[*e.Value.ContentBlockIndex]; ok && d.Value.Input != nil {
					b.argsJSON.WriteString(*d.Value.Input)
				}
			case *bedrocktypes.ContentBlockDeltaMemberReasoningContent:
				// Reasoning deltas are NOT streamed through onText
				// — that callback is the visible response. Stash
				// reasoning chunks separately so the final response's
				// Message.ReasoningContent reflects the model's CoT
				// without leaking it into the user-facing stream.
				switch rd := d.Value.(type) {
				case *bedrocktypes.ReasoningContentBlockDeltaMemberText:
					reasoningBuf.WriteString(rd.Value)
				case *bedrocktypes.ReasoningContentBlockDeltaMemberRedactedContent:
					if reasoningBuf.Len() == 0 || !strings.Contains(reasoningBuf.String(), "[redacted reasoning]") {
						if reasoningBuf.Len() > 0 {
							reasoningBuf.WriteString("\n\n")
						}
						reasoningBuf.WriteString("[redacted reasoning]")
					}
				}
				// Signature deltas (rd type *Signature) carry the
				// continuation token; we drop them on the floor —
				// they only matter when sending the reasoning back
				// to Bedrock for multi-turn, which we deliberately
				// don't do (see Message.ReasoningContent docs).
			}

		case *bedrocktypes.ConverseStreamOutputMemberContentBlockStop:
			// All deltas for this block have arrived; tool builders
			// stay keyed by index so the final ToolCalls slice can
			// emit them in stable order.
			_ = e

		case *bedrocktypes.ConverseStreamOutputMemberMessageStop:
			stopReason, stopped = e.Value.StopReason, true

		case *bedrocktypes.ConverseStreamOutputMemberMetadata:
			applyBedrockUsage(resp, e.Value.Usage)

		}
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	if !stopped {
		return nil, errStreamCut()
	}

	// Flush accumulated tool calls in index order — the OpenAI
	// shape's tool_calls is an ordered list.
	var toolCalls []ToolCall
	indexes := make([]int32, 0, len(toolBuilders))
	for idx := range toolBuilders {
		indexes = append(indexes, idx)
	}
	sortInt32(indexes)
	for _, idx := range indexes {
		b := toolBuilders[idx]
		args := b.argsJSON.String()
		if args == "" {
			args = "{}"
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:   b.id,
			Type: "function",
			Function: FunctionCall{
				Name:      b.name,
				Arguments: args,
			},
		})
	}

	resp.Choices = append(resp.Choices, struct {
		Index        int     `json:"index"`
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	}{
		Index: 0,
		Message: Message{
			Role:             "assistant",
			Content:          textBuf.String(),
			ReasoningContent: reasoningBuf.String(),
			ToolCalls:        callsToRun(bedrockStopReasonToOpenAI(stopReason), toolCalls),
		},
		FinishReason: bedrockStopReasonToOpenAI(stopReason),
	})
	countAllReasoning(resp)
	return resp, nil
}

// streamingToolUse buffers the per-delta tool-call arguments. Each
// delta carries a JSON string fragment; concatenating them yields
// the final arguments JSON the model intended.
type streamingToolUse struct {
	id       string
	name     string
	argsJSON strings.Builder
}

// sortInt32 is a tiny dependency-free in-place sort so we don't pull
// "sort" + a comparator closure for a 2-element slice in the common
// case. The streaming pass typically produces 0–2 tool calls.
func sortInt32(a []int32) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j-1] > a[j]; j-- {
			a[j-1], a[j] = a[j], a[j-1]
		}
	}
}

// complete is the shared internal entrypoint for the three Complete
// variants. Splitting it lets phase 2 wire toolConfig in one place
// without touching the public-facing methods.
func (p *BedrockProvider) complete(ctx context.Context, messages []Message, tools []Tool) (*ChatResponse, error) {
	if p.model == "" {
		return nil, ErrEmptyModel
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("bedrock: cannot Complete with empty messages")
	}

	input, err := p.buildConverseInput(ctx, messages, tools)
	if err != nil {
		return nil, err
	}

	timeout := p.timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	out, err := p.converseWithReasoning(callCtx, input)
	// A model Bedrock serves only through an inference profile: retry once
	// with the regional profile, and remember the answer (GitHub #1037).
	if isOnDemandRefusal(err) {
		if id := p.profiles.retryTarget(callCtx, p.model); id != "" {
			input.ModelId = aws.String(id)
			out, err = p.converseWithReasoning(callCtx, input)
			if err == nil {
				p.profiles.remember(p.model, id)
				p.logger.Info().Str("model", p.model).Str("inference_profile", id).
					Msg("bedrock: model invoked through its inference profile")
			} else {
				p.profiles.remember(p.model, "")
			}
		}
	}
	dur := time.Since(start)
	var usage *bedrocktypes.TokenUsage
	if out != nil {
		usage = out.Usage
	}
	p.recordMetrics(dur, usage, err)

	if err != nil {
		// Surface AWS errors with enough shape to be actionable. The
		// SDK wraps every error with operation context already; we
		// add the model so the operator sees which call failed.
		return nil, bedrockGatewayError("Converse", p.model, err)
	}

	msg, _ := out.Output.(*bedrocktypes.ConverseOutputMemberMessage)
	resp := bedrockOutputToChatResponse(msg, p.model, out.StopReason, out.Usage, requestIDFromMetadata(out))
	// Item 7 (Bedrock path) — when buildConverseInput registered a
	// synthetic emit_response tool, the
	// model emits its final answer as the tool's arguments. Unwrap
	// that single tool_call back into Message.Content so the agent
	// harness sees a regular assistant reply and doesn't try to
	// dispatch a tool named emit_response (which isn't in its
	// dispatch table — schema enforcement would otherwise surface
	// as an "unknown tool" 404 loop). Symmetric with the Anthropic
	// unwrap landed in commit 6f90e43 (claude_subscription.go's
	// call() method). The schema name is surfaced via the same ctx
	// the request builder consulted, so the unwrap key matches
	// whatever the executor configured.
	unwrapAnswerCall(resp, syntheticEmitResponseName(ctx))
	// Surface partial tool-call extraction failures. Pre-fix these
	// were silently swallowed: a single malformed smithy document on
	// one tool call dropped every tool call in the turn, and the
	// dispatcher then treated the response as a final text answer
	// even when the model's stop_reason was tool_use. Now we log
	// the partial-extraction event so operators can spot it and so
	// the downstream tool loop carries on with whatever tool calls
	// WERE successfully extracted.
	if resp.ExtractionWarning != "" {
		toolCallCount := 0
		if len(resp.Choices) > 0 {
			toolCallCount = len(resp.Choices[0].Message.ToolCalls)
		}
		p.logger.Warn().
			Str("model", p.model).
			Str("error", resp.ExtractionWarning).
			Int("tool_calls_extracted", toolCallCount).
			Msg("bedrock: partial tool-call extraction; some tool args failed to marshal — surface the rest so the agent can continue")
	}

	if p.logger.GetLevel() <= zerolog.DebugLevel {
		toolCallCount := 0
		if len(resp.Choices) > 0 {
			toolCallCount = len(resp.Choices[0].Message.ToolCalls)
		}
		p.logger.Debug().
			Str("model", p.model).
			Int64("duration_ms", dur.Milliseconds()).
			Int("openai_messages_in", len(messages)).
			Int("bedrock_messages_sent", len(input.Messages)).
			// #329: the counters that explain the gap above (design
			// chat-bedrock-conversion.md "Tool-result counters").
			Func(func(e *zerolog.Event) { bedrockConversionCounters(messages, input.Messages).log(e) }).
			Int("input_tokens", resp.Usage.PromptTokens).
			Int("output_tokens", resp.Usage.CompletionTokens).
			Str("finish_reason", resp.Choices[0].FinishReason).
			Int("tools_offered", len(tools)).
			Int("tool_calls_returned", toolCallCount).
			Msg("bedrock: converse completed")
	}
	return resp, nil
}

// buildConverseInput assembles the Bedrock Converse request from
// OpenAI-shaped inputs + per-request ctx options. Extracted from
// complete() so the windows-size + response_format tests can
// inspect the InferenceConfig / message shape without making real
// AWS calls.
//
// Honours, in order of precedence:
//
//   - ctx-level overrides (ResponseFormatFromContext; MaxTokensFromContext
//     clamped to p.maxTokens by EffectiveMaxTokens, GitHub #291)
//   - construction-time options (p.maxTokens)
//   - SDK defaults (when neither is set)
//
// The function does NOT mutate p; callers can invoke it from
// concurrent goroutines safely.
func (p *BedrockProvider) buildConverseInput(ctx context.Context, messages []Message, tools []Tool) (*bedrockruntime.ConverseInput, error) {
	rfStruct := ResponseFormatStructFromContext(ctx)
	rfType := ResponseFormatFromContext(ctx)

	// json_schema enforcement: synthesise a tool whose input
	// schema IS the user-supplied JSON Schema, then force
	// tool_choice to that tool where the model takes that.
	// Strongest portable structured-output guarantee on Bedrock
	// today. A model that is only offered the tool may answer in
	// text, which the executor's schema check then judges.
	//
	// Sits before the non-tool nudge path: when json_schema is set,
	// we ALWAYS go through the tool-choice path even if the caller
	// passed no tools, because the synthetic emit_response tool
	// becomes the response carrier. The response side
	// (extractToolCallsFromContent + bedrockOutputToChatResponse)
	// unwraps the tool call's input back into Message.Content.
	if rfType == "json_schema" && rfStruct != nil && rfStruct.JSONSchema != nil {
		emitTool, name, err := buildJSONSchemaEnforcementTool(rfStruct.JSONSchema)
		if err != nil {
			return nil, fmt.Errorf("bedrock: response_format json_schema: %w", err)
		}
		// Append the synthetic tool to whatever the caller
		// passed — the model picks one but Bedrock requires the
		// others to remain in the catalogue or it complains
		// about unknown tools in conversation history.
		augmentedTools := make([]Tool, 0, len(tools)+1)
		augmentedTools = append(augmentedTools, tools...)
		augmentedTools = append(augmentedTools, emitTool)
		bedrockTools, err := openAIToolsToBedrock(augmentedTools)
		if err != nil {
			return nil, fmt.Errorf("bedrock: translate tools: %w", err)
		}
		// false: an answer with a schema ends the step, so nothing would read
		// what a mark in the conversation writes (GitHub #1330).
		system, bedrockMsgs, err := openAIMessagesToBedrockWithCache(messages, CacheStrategyFromContext(ctx), p.model, false)
		if err != nil {
			return nil, err
		}
		input := &bedrockruntime.ConverseInput{
			ModelId:    aws.String(p.profiles.invocationID(p.model)),
			Messages:   bedrockMsgs,
			System:     system,
			ToolConfig: &bedrocktypes.ToolConfiguration{Tools: bedrockTools},
		}
		// The newest Claude models refuse a forced tool (GitHub #1266);
		// they, and a Claude model not known here, are only offered it. So
		// is any Claude model beside the caller's own tools, which a forced
		// reply could never use.
		// No thinking budget is ever sent here, so none stands in the way.
		if claude := bedrockClaudeModel(p.model); claude == "" || len(tools) == 0 && claudeTakesForcedTool(claude) {
			input.ToolConfig.ToolChoice = &bedrocktypes.ToolChoiceMemberTool{
				Value: bedrocktypes.SpecificToolChoice{Name: aws.String(name)},
			}
		}
		applyMaxTokens(ctx, p, input)
		return input, nil
	}

	// json_object on text-only requests: append a system nudge so
	// the model emits JSON instead of prose. Bedrock's Converse has
	// no native response_format field; the prompt nudge is the
	// strongest portable signal we have at the text level.
	//
	// json_object on tool-bearing requests: force ToolChoice = any
	// so the model MUST call ONE of the offered tools. Each tool's
	// input schema validates the response shape. Stronger than the
	// nudge for the with-tools case.
	if rfType == "json_object" {
		if len(tools) == 0 {
			messages = appendJSONOnlySystemHint(messages)
		}
	}

	system, bedrockMsgs, err := openAIMessagesToBedrockWithCache(messages, CacheStrategyFromContext(ctx), p.model, len(tools) > 0)
	if err != nil {
		return nil, err
	}

	input := &bedrockruntime.ConverseInput{
		ModelId:  aws.String(p.profiles.invocationID(p.model)),
		Messages: bedrockMsgs,
		System:   system,
	}
	applyMaxTokens(ctx, p, input)
	if bedrockTools, err := openAIToolsToBedrock(tools); err != nil {
		return nil, fmt.Errorf("bedrock: translate tools: %w", err)
	} else if len(bedrockTools) > 0 {
		// ToolChoice stays at Bedrock's default (auto) — the model
		// decides when to call a tool and when to emit the final
		// answer.
		//
		// Pre-fix this branch forced ToolChoice = any whenever
		// json_object was set with tools present, on the
		// "model can't fall back to prose" theory. The cost was
		// catastrophic for agentic loops: any-choice means the
		// model MUST call a tool on EVERY turn — finish_reason
		// is always "tool_use" — so the agent's exit condition
		// (finish_reason != tool_calls) never fires and the loop
		// burns its full iteration budget producing no
		// result.json. Reproduced 2026-05-08 on the assistant-
		// swarm researcher: outputSchema → effectiveResponseFormat
		// returns "json_object" → ToolChoice=any → model loops
		// 28 turns calling memory_search/file_read forever →
		// schema violation: required keys [research, produced_files]
		// missing. Removing the forcing lets the model emit a
		// final text turn with the JSON result; the prompt-
		// injected schema text + post-validation provide the
		// shape contract without blocking termination.
		//
		// The json_schema path (handled earlier in this function)
		// pins ToolChoice, where the model takes that, to the synthetic emit_response
		// tool — there the synthetic tool IS the final answer
		// carrier, so forcing it is correct.
		input.ToolConfig = &bedrocktypes.ToolConfiguration{Tools: bedrockTools}
	} else {
		// No tools offered. Any toolUse/toolResult blocks still in the
		// history would make Bedrock demand a toolConfig we are
		// deliberately not sending, and reject the request outright:
		// "The toolConfig field must be defined when using toolUse and
		// toolResult content blocks". This is the agent's tool-free
		// finalisation turn. Flatten the blocks to text rather than
		// attaching tools we do not want the model to call.
		// Regression 2026-08-16.
		input.Messages = flattenToolBlocks(input.Messages)
	}
	return input, nil
}

// applyMaxTokens stamps the effective max_tokens onto the input's
// InferenceConfig: the per-request ctx value clamped to the route cap
// (p.maxTokens), EffectiveMaxTokens like every other client, so a role may
// lower the operator's ceiling but not raise it (GitHub #291; LLD 09 §8.4).
// Extracted from buildConverseInput so the json_schema path doesn't have to
// duplicate the precedence logic.
func applyMaxTokens(ctx context.Context, p *BedrockProvider, input *bedrockruntime.ConverseInput) {
	if effectiveMaxTokens := EffectiveMaxTokens(ctx, p.maxTokens); effectiveMaxTokens > 0 {
		input.InferenceConfig = &bedrocktypes.InferenceConfiguration{
			MaxTokens: aws.Int32(int32(effectiveMaxTokens)),
		}
	}
	applyReasoningEffort(ctx, input)
}

// applyReasoningEffort forwards a per-request reasoning-effort hint as a
// model-specific parameter. Converse has no first-class field for it, so it
// rides AdditionalModelRequestFields, which Bedrock passes through to the
// model verbatim.
//
// Sent only when the caller asked for one, so no existing call changes shape:
// a model that does not understand reasoning_effort never sees the key.
func applyReasoningEffort(ctx context.Context, input *bedrockruntime.ConverseInput) {
	// "off" is written "none", the spelling models take (GitHub #869).
	effort := openAIReasoningEffort(ctx)
	if effort == "" {
		return
	}
	input.AdditionalModelRequestFields = reasoningEffortDocument(effort)
}

// recordMetrics emits provider-level latency + error counters when a
// Metrics sink is wired. Labels match the daemon-wide Metrics struct
// so the bedrock and http providers share dashboard semantics.
// converse and converseStream wrap the AWS SDK calls with panic
// recovery. The aws-sdk-go-v2 bedrockruntime deserialize middleware can
// nil-deref when the request context is cancelled mid-flight — observed
// 2026-06-19 when a task cancel aborted an in-flight Converse while the
// daemon was handling SIGTERM for a redeploy, crashing the process
// through ResponseErrorWrapper.HandleDeserialize. The middleware runs
// synchronously in the caller's goroutine, so a recover here catches it.
// Bedrock calls made from a net/http handler are already protected by the
// server's per-request recover, but the daemon's internal callers
// (autonomy lead, judge, memory titler, classifier) run on plain
// background goroutines where an unrecovered panic is fatal to the whole
// process. Converting it to an error keeps the daemon alive; a cancelled
// call then fails like any other.
func (p *BedrockProvider) converse(ctx context.Context, input *bedrockruntime.ConverseInput) (out *bedrockruntime.ConverseOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
			err = fmt.Errorf("recovered panic in aws-sdk bedrockruntime Converse: %v", r)
		}
	}()
	if bedrockTimingEnabled() {
		n, tn := len(input.Messages), bedrockToolCount(input.ToolConfig)
		logBedrockSDKStart(p.logger, "Converse", p.model, n, tn)
		start := time.Now()
		out, err = p.client.Converse(ctx, input)
		logBedrockSDKEnd(p.logger, "Converse", p.model, n, tn, start, err)
		return out, err
	}
	return p.client.Converse(ctx, input)
}

func (p *BedrockProvider) converseStream(ctx context.Context, input *bedrockruntime.ConverseStreamInput) (out *bedrockruntime.ConverseStreamOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
			err = fmt.Errorf("recovered panic in aws-sdk bedrockruntime ConverseStream: %v", r)
		}
	}()
	if bedrockTimingEnabled() {
		n, tn := len(input.Messages), bedrockToolCount(input.ToolConfig)
		logBedrockSDKStart(p.logger, "ConverseStream", p.model, n, tn)
		start := time.Now()
		out, err = p.client.ConverseStream(ctx, input)
		logBedrockSDKEnd(p.logger, "ConverseStream", p.model, n, tn, start, err)
		return out, err
	}
	return p.client.ConverseStream(ctx, input)
}

func (p *BedrockProvider) recordMetrics(dur time.Duration, usage *bedrocktypes.TokenUsage, err error) {
	p.metricsMu.Lock()
	m := p.metrics
	p.metricsMu.Unlock()
	if m == nil {
		return
	}
	if m.RequestDuration != nil {
		m.RequestDuration.WithLabelValues(p.model).Observe(dur.Seconds())
	}
	status := "success"
	if err != nil {
		// Label by cause, and leave a caller cancel out of errors_total — the
		// rule the HTTP and CLI providers share (outcome-quality LLD §S2 C4;
		// code review 1662 #1). The errors_total error_type stays
		// "bedrock_converse".
		status = string(ctxerr.Classify(context.Background(), err))
		if m.ErrorsTotal != nil && statusCountsAsError(status) {
			m.ErrorsTotal.WithLabelValues(p.model, "bedrock_converse").Inc()
		}
	}
	if m.RequestsTotal != nil {
		m.RequestsTotal.WithLabelValues(p.model, status).Inc()
	}
	if usage != nil && m.TokensUsed != nil {
		if in := aws.ToInt32(usage.InputTokens); in > 0 {
			m.TokensUsed.WithLabelValues(p.model, "prompt").Add(float64(in))
		}
		if out := aws.ToInt32(usage.OutputTokens); out > 0 {
			m.TokensUsed.WithLabelValues(p.model, "completion").Add(float64(out))
		}
	}
}

// bedrockGatewayError wraps a Bedrock API failure for the caller, typing it as
// a *GatewayError when the failure carries a status (#328, design
// chat-bedrock-conversion.md "Provider error typing").
//
// Every retry/health consumer keys on *GatewayError (dispatcher
// prune-and-retry, IsUpstreamInfraError, llmjudge, the graph extractor); before
// this, a Bedrock ThrottlingException reached none of them. The GatewayError is
// returned at the TOP of the chain, because two of those consumers use a plain
// type assertion, and it keeps the AWS error reachable via Unwrap.
//
// The status comes from the SDK's HTTP response error when there is one, and
// otherwise from the typed event-stream exceptions that arrive mid-stream with
// no HTTP status. Anything else (cancellation, deadline, transport failure with
// no response) keeps the plain wrapping.
func bedrockGatewayError(op, model string, err error) error {
	wrapped := fmt.Errorf("bedrock %s(%s): %w", op, model, err)
	status := 0
	var sc interface{ HTTPStatusCode() int }
	var throttled *bedrocktypes.ThrottlingException
	var unavailable *bedrocktypes.ServiceUnavailableException
	var serverErr *bedrocktypes.InternalServerException
	switch {
	case errors.As(err, &sc) && sc.HTTPStatusCode() > 0:
		status = sc.HTTPStatusCode()
	case errors.As(err, &throttled):
		status = 429
	case errors.As(err, &unavailable):
		status = 503
	case errors.As(err, &serverErr):
		status = 500
	}
	if status < 400 {
		return wrapped
	}
	return &GatewayError{Status: status, Message: wrapped.Error(), cause: wrapped}
}

// conversionCounters explains the message-count gap of one OpenAI → Bedrock
// conversion (#329). tool_result_blocks_out must equal tool_msgs_in (I1: every
// tool message becomes exactly one toolResult block); tool_results_merged is how
// many tool messages were aggregated into an earlier tool-result turn.
type conversionCounters struct {
	systemIn, toolIn, toolBlocksOut, toolTurnsOut int
}

func bedrockConversionCounters(in []Message, out []bedrocktypes.Message) conversionCounters {
	var c conversionCounters
	for _, m := range in {
		switch m.Role {
		case "system":
			c.systemIn++
		case "tool":
			c.toolIn++
		}
	}
	for _, m := range out {
		n := 0
		for _, b := range m.Content {
			if _, ok := b.(*bedrocktypes.ContentBlockMemberToolResult); ok {
				n++
			}
		}
		c.toolBlocksOut += n
		if n > 0 {
			c.toolTurnsOut++
		}
	}
	return c
}

func (c conversionCounters) log(e *zerolog.Event) {
	e.Int("system_msgs_in", c.systemIn).
		Int("tool_msgs_in", c.toolIn).
		Int("tool_result_blocks_out", c.toolBlocksOut).
		Int("tool_results_merged", c.toolIn-c.toolTurnsOut)
}

// requestIDFromMetadata pulls the AWS request ID off the response
// for diagnostic logging. Empty when the SDK didn't capture one
// (rare — the middleware almost always populates it).
func requestIDFromMetadata(out *bedrockruntime.ConverseOutput) string {
	if out == nil {
		return ""
	}
	// ResultMetadata is map-like; the AWS SDK doesn't expose a typed
	// accessor for the request ID outside the smithy middleware
	// layer. The empty string is fine for phase 1 telemetry — the
	// SDK already logs the ID on errors via its own middleware.
	return ""
}

// bedrockRefusalEndpoint keys a Bedrock model's remembered reasoning refusal
// beside the OpenAI-compatible ones (GitHub #869).
func (p *BedrockProvider) bedrockRefusalEndpoint() string { return "bedrock:" + p.region }

// converseWithReasoning is converse with the reasoning-refusal rules
// (reasoning control design B4, B16, B17).
func (p *BedrockProvider) converseWithReasoning(ctx context.Context, input *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
	var out *bedrockruntime.ConverseOutput
	err := p.withReasoningRules(ctx, &input.AdditionalModelRequestFields, func() (err error) {
		out, err = p.converse(ctx, input)
		return err
	})
	return out, err
}

// converseStreamWithReasoning is the same rules for ConverseStream.
func (p *BedrockProvider) converseStreamWithReasoning(ctx context.Context, input *bedrockruntime.ConverseStreamInput) (*bedrockruntime.ConverseStreamOutput, error) {
	var out *bedrockruntime.ConverseStreamOutput
	err := p.withReasoningRules(ctx, &input.AdditionalModelRequestFields, func() (err error) {
		out, err = p.converseStream(ctx, input)
		return err
	})
	return out, err
}

// withReasoningRules makes call with the reasoning hint in *fields, which
// carries only that hint (applyReasoningEffort), so replacing or dropping it
// changes nothing else. A model that refused the value "none" gets "low" for
// off (B17); one that refused a level gets the next lower it takes, or none
// (GitHub #1259, #1452). Each refusal is
// remembered and the call made again with what the model takes.
func (p *BedrockProvider) withReasoningRules(ctx context.Context, fields *bedrockdoc.Interface, call func() error) error {
	if *fields == nil {
		return call()
	}
	endpoint := p.bedrockRefusalEndpoint()
	for {
		level := reasoningLevelToSend(endpoint, p.model, ReasoningEffortFromContext(ctx))
		switch level {
		case "":
			*fields = nil
		case ReasoningEffortOff:
			*fields = reasoningEffortDocument("none")
		default:
			*fields = reasoningEffortDocument(level)
		}
		err := call()
		var api smithy.APIError
		switch {
		case level == ReasoningEffortOff && isBedrockNoneRefusal(err):
			if rememberReasoningOffAsLow(endpoint, p.model) {
				p.logger.Warn().Str("model", p.model).
					Msg("the model refused reasoning_effort \"none\"; sending \"low\", the nearest level it takes, for off on this model until restart")
			}
		case errors.As(err, &api) && api.ErrorCode() == "ValidationException" &&
			learnReasoningRefusal(p.logger, endpoint, p.model, level, refusal{text: api.ErrorMessage()}):
		default:
			return err
		}
	}
}

// isBedrockNoneRefusal reports whether err is Bedrock's answer to a model
// that takes reasoning_effort but not the value "none" (GLM 5.3, B17): a
// ValidationException that quotes 'none' as unsupported. The message does
// not name the field, so refusal.names does not match it.
func isBedrockNoneRefusal(err error) bool {
	var api smithy.APIError
	if !errors.As(err, &api) || api.ErrorCode() != "ValidationException" {
		return false
	}
	msg := strings.ToLower(api.ErrorMessage())
	return strings.Contains(msg, "'none'") && strings.Contains(msg, "not supported")
}

// reasoningEffortDocument is the AdditionalModelRequestFields value that
// carries one reasoning_effort.
func reasoningEffortDocument(effort string) bedrockdoc.Interface {
	return bedrockdoc.NewLazyDocument(map[string]any{"reasoning_effort": effort})
}
