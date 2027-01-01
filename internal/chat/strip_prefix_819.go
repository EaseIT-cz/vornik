package chat

import (
	"context"
	"strings"
)

// StripPrefixProvider sends the model name without a route's prefix (GitHub
// #819, chat-router-endpoints design §2.2 rule 6). Only the request body
// changes: Model keeps the full name, so breakers, model limits, sampling and
// model_fallbacks are keyed by the name the role was given.
type StripPrefixProvider struct {
	inner  Provider
	prefix string
}

// NewStripPrefixProvider wraps inner, an OpenAI-compatible provider.
func NewStripPrefixProvider(inner Provider, prefix string) *StripPrefixProvider {
	return &StripPrefixProvider{inner: inner, prefix: prefix}
}

type stripPrefixKey struct{}

func (s *StripPrefixProvider) with(ctx context.Context) context.Context {
	return context.WithValue(ctx, stripPrefixKey{}, s.prefix)
}

// wireModel is the name Client sends for model. When nothing is left after the
// prefix the full name is sent.
func wireModel(ctx context.Context, model string) string {
	prefix, _ := ctx.Value(stripPrefixKey{}).(string)
	if rest := strings.TrimPrefix(model, prefix); rest != "" {
		return rest
	}
	return model
}

// Complete implements Provider.
func (s *StripPrefixProvider) Complete(ctx context.Context, messages []Message) (*ChatResponse, error) {
	return s.inner.Complete(s.with(ctx), messages)
}

// CompleteWithTools implements Provider.
func (s *StripPrefixProvider) CompleteWithTools(ctx context.Context, messages []Message, tools []Tool) (*ChatResponse, error) {
	return s.inner.CompleteWithTools(s.with(ctx), messages, tools)
}

// CompleteWithToolsStream implements Provider.
func (s *StripPrefixProvider) CompleteWithToolsStream(ctx context.Context, messages []Message, tools []Tool, onText StreamCallback) (*ChatResponse, error) {
	return s.inner.CompleteWithToolsStream(s.with(ctx), messages, tools, onText)
}

// Model is the full name, prefix included.
func (s *StripPrefixProvider) Model() string { return s.inner.Model() }

// SetMetrics implements Provider.
func (s *StripPrefixProvider) SetMetrics(m *Metrics) { s.inner.SetMetrics(m) }

// Unwrap exposes the inner provider to capability lookup (see Unwrapper).
func (s *StripPrefixProvider) Unwrap() Provider { return s.inner }

// WithModel implements ModelOverridable.
func (s *StripPrefixProvider) WithModel(model string) Provider {
	mo, ok := s.inner.(ModelOverridable)
	if !ok {
		return s
	}
	return NewStripPrefixProvider(mo.WithModel(model), s.prefix)
}

var (
	_ Provider         = (*StripPrefixProvider)(nil)
	_ ModelOverridable = (*StripPrefixProvider)(nil)
)
