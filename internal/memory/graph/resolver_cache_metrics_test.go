package graph

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

// cacheProvider returns one LLM decision with cache usage stamped.
type cacheProvider struct{}

func (cacheProvider) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	panic("not used")
}
func (cacheProvider) CompleteWithToolsStream(context.Context, []chat.Message, []chat.Tool, chat.StreamCallback) (*chat.ChatResponse, error) {
	panic("not used")
}
func (cacheProvider) Model() string            { return "fake" }
func (cacheProvider) SetMetrics(*chat.Metrics) {}

func (cacheProvider) Complete(_ context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	resp := &chat.ChatResponse{Model: "fake"}
	resp.Choices = append(resp.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: chat.Message{Role: "assistant", Content: `[{"candidate_id":"cand-0","decision":"new","reason":"different domain"}]`}, FinishReason: "stop"})
	resp.Usage.PromptTokens = 100
	resp.Usage.CompletionTokens = 50
	resp.Usage.CacheCreationTokens = 7
	resp.Usage.CacheReadTokens = 40
	resp.Usage.TotalTokens = 150
	cost := 0.0012
	resp.Usage.ProviderCostUSD = &cost
	resp.Recipient = "test-recipient"
	return resp, nil
}

// unreadableProvider answers with usage stamped but an unreadable body:
// either no choices, or a choice whose content is not valid JSON.
type unreadableProvider struct{ badJSON bool }

func (unreadableProvider) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	panic("not used")
}
func (unreadableProvider) CompleteWithToolsStream(context.Context, []chat.Message, []chat.Tool, chat.StreamCallback) (*chat.ChatResponse, error) {
	panic("not used")
}
func (unreadableProvider) Model() string            { return "fake" }
func (unreadableProvider) SetMetrics(*chat.Metrics) {}

func (p unreadableProvider) Complete(_ context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	resp := &chat.ChatResponse{Model: "fake"}
	if p.badJSON {
		resp.Choices = append(resp.Choices, struct {
			Index        int          `json:"index"`
			Message      chat.Message `json:"message"`
			FinishReason string       `json:"finish_reason"`
		}{Message: chat.Message{Role: "assistant", Content: `not json`}, FinishReason: "stop"})
	}
	resp.Usage.PromptTokens = 100
	resp.Usage.CompletionTokens = 50
	resp.Usage.CacheCreationTokens = 7
	resp.Usage.CacheReadTokens = 40
	resp.Usage.TotalTokens = 150
	cost := 0.0012
	resp.Usage.ProviderCostUSD = &cost
	resp.Recipient = "test-recipient"
	return resp, nil
}

// Issue #1303: runLLM returns its populated metrics with the error when the
// answer cannot be read, but Resolve used to discard them, so the NED gate
// recorded nothing for a call the provider had already charged.
func TestResolver_ResolveReturnsMetricsOnUnreadableAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    unreadableProvider
	}{
		{"no choices", unreadableProvider{}},
		{"non-JSON", unreadableProvider{badJSON: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeEntityRepo{
				similar: []*persistence.KnowledgeEntity{
					{ID: "kent-1", CanonicalName: "ACME Plumbing Inc", Type: "VENDOR"},
				},
			}
			r := NewResolver(tc.p, "fake", repo, fakeEmbedder)
			_, metrics, err := r.Resolve(context.Background(), "proj", []Candidate{{Type: "VENDOR", Name: "ACME Blinds"}})
			if err == nil {
				t.Fatal("Resolve must error on an unreadable answer")
			}
			if metrics == nil {
				t.Fatal("Resolve must return the call's metrics alongside the error")
			}
			if metrics.PromptTokens != 100 || metrics.CompletionTokens != 50 {
				t.Errorf("tokens = %d/%d, want 100/50", metrics.PromptTokens, metrics.CompletionTokens)
			}
			if metrics.CacheCreationTokens != 7 || metrics.CacheReadTokens != 40 {
				t.Errorf("cache metrics = %d/%d, want 7/40", metrics.CacheCreationTokens, metrics.CacheReadTokens)
			}
			if metrics.ProviderCostUSD == nil || *metrics.ProviderCostUSD != 0.0012 || metrics.Recipient != "test-recipient" || metrics.Model != "fake" {
				t.Errorf("cost/recipient/model = %v/%q/%q, want cost 0.0012 recipient test-recipient model fake", metrics.ProviderCostUSD, metrics.Recipient, metrics.Model)
			}
		})
	}
}

func TestResolver_ResolveAggregatesCacheMetrics(t *testing.T) {
	repo := &fakeEntityRepo{
		similar: []*persistence.KnowledgeEntity{
			{ID: "kent-1", CanonicalName: "ACME Plumbing Inc", Type: "VENDOR"},
		},
	}
	r := NewResolver(cacheProvider{}, "fake", repo, fakeEmbedder)
	_, metrics, err := r.Resolve(context.Background(), "proj", []Candidate{{Type: "VENDOR", Name: "ACME Blinds"}})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if metrics.CacheCreationTokens != 7 || metrics.CacheReadTokens != 40 {
		t.Errorf("cache metrics = %d/%d, want 7/40", metrics.CacheCreationTokens, metrics.CacheReadTokens)
	}
	if metrics.ProviderCostUSD == nil || *metrics.ProviderCostUSD != 0.0012 || metrics.Recipient != "test-recipient" {
		t.Errorf("recipient/cost = %v/%q, want cost 0.0012 recipient test-recipient", metrics.ProviderCostUSD, metrics.Recipient)
	}
}
