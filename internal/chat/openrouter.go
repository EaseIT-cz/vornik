package chat

import (
	"context"
	"fmt"
	"strings"
)

// FreeModelSuffix is the tag OpenRouter appends to its zero-cost model
// variants (e.g. "deepseek/deepseek-r1:free"). The router uses it to
// dispatch free requests to OpenRouter regardless of vendor prefix, and
// the free-only guard uses it to reject anything that would bill.
const FreeModelSuffix = ":free"

// IsFreeModel reports whether a model ID is an OpenRouter free-tier
// variant — i.e. ends in ":free".
func IsFreeModel(model string) bool {
	return strings.HasSuffix(model, FreeModelSuffix)
}

// ErrNonFreeModel is returned by a free-only provider when a request
// targets a model that isn't an OpenRouter `:free` variant. It carries
// the offending model so the caller's logs name the misconfiguration.
type ErrNonFreeModel struct {
	Model string
}

func (e *ErrNonFreeModel) Error() string {
	return fmt.Sprintf("openrouter free_only: refusing non-free model %q (free model IDs end in %q)", e.Model, FreeModelSuffix)
}

// freeOnlyProvider wraps a Provider and refuses any completion whose
// effective model is not an OpenRouter `:free` variant, without making a
// network call. It exists so an operator who wants OpenRouter strictly
// for the free tier can't accidentally start spending — a role pinned to
// a paid model fails loudly instead of billing silently.
//
// The guard checks at call time against the inner provider's Model(),
// which the router has already pinned via WithModel for per-request
// overrides. WithModel returns another freeOnlyProvider so the guard
// survives the dispatch path.
//
// The wrapper always satisfies ModelOverridable, Pinger, and ModelLister,
// delegating to the inner provider when it supports them and degrading
// gracefully otherwise (ready-by-construction ping, empty catalogue). In
// production the inner is always *Client, which implements all three;
// the always-satisfy contract just keeps the router's type assertions
// honest.
type freeOnlyProvider struct {
	inner Provider
}

// NewFreeOnlyProvider wraps inner in a free-tier guard. Returns a Provider
// that also implements ModelOverridable / Pinger / ModelLister.
func NewFreeOnlyProvider(inner Provider) Provider {
	return &freeOnlyProvider{inner: inner}
}

// Unwrap returns the guarded client, as the other wrappers do, so its
// recipient is reachable (GDPR design §4.24).
func (p *freeOnlyProvider) Unwrap() Provider { return p.inner }

// guard returns ErrNonFreeModel when the effective model isn't a `:free`
// variant. The empty model is treated as non-free — a free-only provider
// with no model pinned is a misconfiguration worth surfacing rather than
// silently forwarding to whatever default the inner carries.
func (p *freeOnlyProvider) guard() error {
	m := p.inner.Model()
	if !IsFreeModel(m) {
		return &ErrNonFreeModel{Model: m}
	}
	return nil
}

func (p *freeOnlyProvider) Complete(ctx context.Context, messages []Message) (*ChatResponse, error) {
	if err := p.guard(); err != nil {
		return nil, err
	}
	return p.inner.Complete(ctx, messages)
}

func (p *freeOnlyProvider) CompleteWithTools(ctx context.Context, messages []Message, tools []Tool) (*ChatResponse, error) {
	if err := p.guard(); err != nil {
		return nil, err
	}
	return p.inner.CompleteWithTools(ctx, messages, tools)
}

func (p *freeOnlyProvider) CompleteWithToolsStream(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	if err := p.guard(); err != nil {
		return nil, err
	}
	return p.inner.CompleteWithToolsStream(ctx, messages, tools, onText)
}

func (p *freeOnlyProvider) Model() string         { return p.inner.Model() }
func (p *freeOnlyProvider) SetMetrics(m *Metrics) { p.inner.SetMetrics(m) }

// WithModel pins the requested model and re-wraps so the guard propagates
// through the router's per-request dispatch. When the inner provider
// isn't ModelOverridable, the model can't change — wrap the inner as-is.
func (p *freeOnlyProvider) WithModel(model string) Provider {
	if o, ok := p.inner.(ModelOverridable); ok {
		return &freeOnlyProvider{inner: o.WithModel(model)}
	}
	return &freeOnlyProvider{inner: p.inner}
}

// Ping delegates to the inner provider's readiness probe when it has one;
// a non-pingable inner is ready by construction.
func (p *freeOnlyProvider) Ping(ctx context.Context) error {
	if pg, ok := p.inner.(Pinger); ok {
		return pg.Ping(ctx)
	}
	return nil
}

// ListModels delegates to the inner provider's catalogue when it has one;
// a non-listing inner contributes nothing to model discovery.
func (p *freeOnlyProvider) ListModels(ctx context.Context) ([]ModelInfo, error) {
	if ml, ok := p.inner.(ModelLister); ok {
		return ml.ListModels(ctx)
	}
	return nil, nil
}

// Compile-time conformance checks.
var (
	_ Provider         = (*freeOnlyProvider)(nil)
	_ ModelOverridable = (*freeOnlyProvider)(nil)
	_ Pinger           = (*freeOnlyProvider)(nil)
	_ ModelLister      = (*freeOnlyProvider)(nil)
)

// openRouterMaxSessionID is OpenRouter's documented limit for session_id.
const openRouterMaxSessionID = 256

// WithOpenRouterCaching makes the client send what OpenRouter documents for
// prompt caching: a session id for sticky routing, and cache_control marks for
// the models that cache only what is marked. Never set it for another server:
// one that does not know the fields may refuse the request (GitHub #239).
func WithOpenRouterCaching() ClientOption {
	return func(c *Client) { c.openRouterCaching = true }
}

// openRouterQwenCacheModels are the Qwen models OpenRouter documents explicit
// caching for ("Prompt Caching", read 2026-12-23). Its list also names
// deepseek/deepseek-v3.2, left out here: most of that model's hosts cache by
// themselves.
var openRouterQwenCacheModels = map[string]bool{
	"qwen/qwen3-max":         true,
	"qwen/qwen-plus":         true,
	"qwen/qwen3.6-plus":      true,
	"qwen/qwen3-coder-plus":  true,
	"qwen/qwen3-coder-flash": true,
}

// openRouterNeedsCacheMarks reports whether a model behind OpenRouter caches
// only what cache_control marks. Every other vendor there caches by itself or
// not at all.
func openRouterNeedsCacheMarks(model string) bool {
	m := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(model)), "~")
	return strings.HasPrefix(m, "anthropic/claude-") || openRouterQwenCacheModels[m]
}

// applyOpenRouterCaching adds the session id and the cache marks. The session
// id is the prompt cache key, stamped only while chat.prompt_cache_mode is on,
// so requests that share a role's prompt stay on one upstream provider.
func (c *Client) applyOpenRouterCaching(ctx context.Context, req *ChatRequest) {
	if !c.openRouterCaching {
		return
	}
	if len(req.PromptCacheKey) <= openRouterMaxSessionID {
		req.SessionID = req.PromptCacheKey
	}
	strategy := CacheStrategyFromContext(ctx)
	if !cacheStrategyActive(strategy) || !openRouterNeedsCacheMarks(c.model) {
		return
	}
	// A forced answer (json_schema) ends the step: nothing reads its write.
	conversation := shouldCacheConversation(strategy, len(req.Tools) > 0) && syntheticEmitResultName(ctx) == ""
	req.Messages = withCacheMarks(req.Messages, shouldCacheSystemFromInput(req.Messages, strategy), conversation)
}

// withCacheMarks returns a copy of the OpenAI-shaped messages with the last
// system message marked, and the turns cacheMarkPositions picks. Consecutive
// user and tool messages are one turn, as the provider merges them.
func withCacheMarks(in []Message, system, conversation bool) []Message {
	out := append([]Message(nil), in...)
	lastSystem := -1
	var roles []string
	var ends []int // per turn: its last message with text to mark, or -1
	for i, m := range out {
		role := m.Role
		switch role {
		case "system":
			if m.EffectiveText() != "" {
				lastSystem = i
			}
			continue
		case "tool":
			role = "user"
		}
		if len(roles) == 0 || roles[len(roles)-1] != role {
			roles, ends = append(roles, role), append(ends, -1)
		}
		if m.EffectiveText() != "" {
			ends[len(ends)-1] = i
		}
	}
	if system && lastSystem >= 0 {
		out[lastSystem].cacheMark = true
	}
	if conversation {
		for _, turn := range cacheMarkPositions(roles) {
			if ends[turn] >= 0 {
				out[ends[turn]].cacheMark = true
			}
		}
	}
	return out
}

// cacheMarkedBlock is a content block that may carry cache_control.
type cacheMarkedBlock struct {
	ContentBlock
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type cacheControl struct {
	Type string `json:"type"`
}

// cacheMarkedBlocks is the message's content as blocks, with cache_control on
// its last non-empty text block: only a text block takes the field, and an
// empty one is refused.
func cacheMarkedBlocks(m Message) []cacheMarkedBlock {
	blocks := m.Blocks
	if len(blocks) == 0 {
		blocks = []ContentBlock{TextBlock(m.Content)}
	}
	out := make([]cacheMarkedBlock, len(blocks))
	last := -1
	for i, b := range blocks {
		out[i].ContentBlock = b
		if b.Type == "text" && b.Text != "" {
			last = i
		}
	}
	if last >= 0 {
		out[last].CacheControl = &cacheControl{Type: "ephemeral"}
	}
	return out
}
