package graph

import (
	"context"
	"io"
	"sync/atomic"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// ctxCapturingProvider records the context each Complete call receives so
// tests can assert on the per-request options the stage set.
type ctxCapturingProvider struct {
	gotCtx  context.Context
	content string
}

func (c *ctxCapturingProvider) Complete(ctx context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	c.gotCtx = ctx
	resp := &chat.ChatResponse{Model: "fake"}
	resp.Choices = append(resp.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: chat.Message{Role: "assistant", Content: c.content}, FinishReason: "stop"})
	return resp, nil
}

func (c *ctxCapturingProvider) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	panic("not used")
}

func (c *ctxCapturingProvider) CompleteWithToolsStream(context.Context, []chat.Message, []chat.Tool, chat.StreamCallback) (*chat.ChatResponse, error) {
	panic("not used")
}
func (c *ctxCapturingProvider) Model() string            { return "fake" }
func (c *ctxCapturingProvider) SetMetrics(*chat.Metrics) {}

// scriptedProvider counts Complete calls and returns scripted errors
// in sequence. nil = success.
type scriptedProvider struct {
	calls atomic.Int32
	seq   []error
}

func (s *scriptedProvider) Complete(_ context.Context, _ []chat.Message) (*chat.ChatResponse, error) {
	idx := int(s.calls.Add(1)) - 1
	if idx >= len(s.seq) || s.seq[idx] == nil {
		resp := &chat.ChatResponse{Model: "fake"}
		resp.Choices = append(resp.Choices, struct {
			Index        int          `json:"index"`
			Message      chat.Message `json:"message"`
			FinishReason string       `json:"finish_reason"`
		}{Message: chat.Message{Role: "assistant", Content: "[]"}, FinishReason: "stop"})
		return resp, nil
	}
	return nil, s.seq[idx]
}

func (s *scriptedProvider) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	panic("not used")
}
func (s *scriptedProvider) CompleteWithToolsStream(context.Context, []chat.Message, []chat.Tool, chat.StreamCallback) (*chat.ChatResponse, error) {
	panic("not used")
}
func (s *scriptedProvider) Model() string            { return "fake" }
func (s *scriptedProvider) SetMetrics(*chat.Metrics) {}

// TestCompleteWithRetry_RetriesTransientError pins the graph retry
// behaviour after GitHub #1602 unified the retry classifier into
// llmjudge.IsRetryableErr: a retryable error (unexpected EOF) is
// retried and the second attempt's success is returned. Regression
// test at unit level: the graph's completeWithRetry is where the
// duplicated classifier was called.
func TestCompleteWithRetry_RetriesTransientError(t *testing.T) {
	p := &scriptedProvider{seq: []error{io.ErrUnexpectedEOF, nil}}
	resp, err := completeWithRetry(context.Background(), p, []chat.Message{{Role: "user", Content: "x"}}, 3)
	if err != nil {
		t.Fatalf("completeWithRetry: %v", err)
	}
	if resp == nil {
		t.Fatal("expected non-nil response")
	}
	if got := p.calls.Load(); got != 2 {
		t.Errorf("expected 2 calls (one retry), got %d", got)
	}
}

// TestCompleteWithRetry_CapsReasoningEffort pins the remedy chosen on
// 2026-08-05 for the extractor's 83.3% empty-completion rate.
//
// gpt-oss-120b is a reasoning model and spent the whole token allowance
// thinking rather than answering. Raising the ceiling was tried first and made
// each failure twice as expensive without making it less likely — the very
// next live call consumed all 16384 and still returned nothing. Capping the
// REASONING is the lever that matches the cause, so every graph stage must
// send it; a stage that quietly stops doing so reopens the bug.
func TestCompleteWithRetry_CapsReasoningEffort(t *testing.T) {
	p := &ctxCapturingProvider{content: "[]"}
	if _, err := completeWithRetry(context.Background(), p, []chat.Message{{Role: "user", Content: "x"}}, 1); err != nil {
		t.Fatalf("completeWithRetry: %v", err)
	}
	if got := chat.ReasoningEffortFromContext(p.gotCtx); got != chat.ReasoningEffortLow {
		t.Errorf("reasoning effort = %q, want %q — every graph stage must cap it",
			got, chat.ReasoningEffortLow)
	}
}

// TestCompleteWithRetry_KeepsTheTokenBackstop — the ceiling stays as the
// runaway backstop it was always meant to be. It went 8192 → 16384 → 8192:
// with reasoning capped the extra headroom bought nothing but a more
// expensive failure, and a bound that never binds is not a bound.
func TestCompleteWithRetry_KeepsTheTokenBackstop(t *testing.T) {
	p := &ctxCapturingProvider{content: "[]"}
	if _, err := completeWithRetry(context.Background(), p, []chat.Message{{Role: "user", Content: "x"}}, 1); err != nil {
		t.Fatalf("completeWithRetry: %v", err)
	}
	if got := chat.MaxTokensFromContext(p.gotCtx); got != graphRequestMaxTokens {
		t.Errorf("max tokens = %d, want %d", got, graphRequestMaxTokens)
	}
	if graphRequestMaxTokens != 8192 {
		t.Errorf("backstop = %d; raising it is not the fix for truncation — see completeWithRetry",
			graphRequestMaxTokens)
	}
}

// TestCompleteWithRetry_LabelsTheCallSite — without it these calls log
// call_site="unknown" and vanish from cost attribution.
func TestCompleteWithRetry_LabelsTheCallSite(t *testing.T) {
	p := &ctxCapturingProvider{content: "[]"}
	if _, err := completeWithRetry(context.Background(), p, []chat.Message{{Role: "user", Content: "x"}}, 1); err != nil {
		t.Fatalf("completeWithRetry: %v", err)
	}
	if got := chat.CallSiteFromContext(p.gotCtx); got != "memory.graph" {
		t.Errorf("call site = %q, want memory.graph", got)
	}
}
