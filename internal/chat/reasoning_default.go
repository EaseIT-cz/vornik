package chat

import "context"

// ReasoningDefaultProvider puts a model's configured reasoning level, and its
// thinking cap (GitHub #1259), on a request context that carries none (reasoning control design, amendment
// 2026-12-05, GitHub #1017). runtime.agent_llm.model_limits.<model>.reasoning
// reached agent roles only, through the agent's environment; the daemon's own
// chat calls carried no level and ran at the model's default reasoning. The
// model is read per call (inner.Model()), so a WithModel clone applies its own
// model's level. A context that already carries a level keeps it: the role's,
// sent by the agent, or a caller's own, such as the memory extractor's.
type ReasoningDefaultProvider struct {
	inner    Provider
	defaults map[string]ReasoningDefault // by model
}

// ReasoningDefault is one model's model_limits reasoning: its level and its
// thinking cap (GitHub #1259). "" and 0 are unset.
type ReasoningDefault struct {
	Level        string
	BudgetTokens int
}

// NewReasoningDefaultProvider wraps inner. An empty map wraps nothing.
func NewReasoningDefaultProvider(inner Provider, defaults map[string]ReasoningDefault) Provider {
	return &ReasoningDefaultProvider{inner: inner, defaults: defaults}
}

func (r *ReasoningDefaultProvider) withDefault(ctx context.Context) context.Context {
	def := r.defaults[r.inner.Model()]
	if ReasoningEffortFromContext(ctx) == "" {
		ctx = WithReasoningEffort(ctx, def.Level)
	}
	if ReasoningBudgetFromContext(ctx) == 0 {
		ctx = WithReasoningBudget(ctx, def.BudgetTokens)
	}
	return ctx
}

// Complete implements Provider.
func (r *ReasoningDefaultProvider) Complete(ctx context.Context, messages []Message) (*ChatResponse, error) {
	return r.inner.Complete(r.withDefault(ctx), messages)
}

// CompleteWithTools implements Provider.
func (r *ReasoningDefaultProvider) CompleteWithTools(ctx context.Context, messages []Message, tools []Tool) (*ChatResponse, error) {
	return r.inner.CompleteWithTools(r.withDefault(ctx), messages, tools)
}

// CompleteWithToolsStream implements Provider.
func (r *ReasoningDefaultProvider) CompleteWithToolsStream(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	return r.inner.CompleteWithToolsStream(r.withDefault(ctx), messages, tools, onText)
}

// Model delegates to the inner provider.
func (r *ReasoningDefaultProvider) Model() string { return r.inner.Model() }

// SetMetrics forwards, so per-model chat metrics keep landing.
func (r *ReasoningDefaultProvider) SetMetrics(m *Metrics) { r.inner.SetMetrics(m) }

// Unwrap exposes the inner provider to capability lookup (see Unwrapper).
func (r *ReasoningDefaultProvider) Unwrap() Provider { return r.inner }

// WithModel mirrors the health gate's: around the inner provider's clone when
// it is ModelOverridable, otherwise the decorator itself (a CLI route, whose
// model is fixed).
func (r *ReasoningDefaultProvider) WithModel(model string) Provider {
	mo, ok := r.inner.(ModelOverridable)
	if !ok {
		return r
	}
	return &ReasoningDefaultProvider{inner: mo.WithModel(model), defaults: r.defaults}
}

var (
	_ Provider         = (*ReasoningDefaultProvider)(nil)
	_ ModelOverridable = (*ReasoningDefaultProvider)(nil)
)
