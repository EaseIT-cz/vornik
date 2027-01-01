package chat

import (
	"context"
	"testing"
)

// GitHub #1017 (reasoning control design, amendment 2026-12-05): a model's
// model_limits reasoning level reached agent roles only; the daemon's own chat
// calls put no level on the context and ran at the model's default reasoning.
// The decorator puts the model's level on a context that carries none.
//
// Found at: production (the operator's instance, 2026-12-03: chat.model on
// global.amazon.ergo-1.0 with reasoning: off kept reasoning), compared as the
// e2e-lane. Regression tests at: integration (internal/service, the router the
// container builds, reasoning_default_1017_test.go) and unit, here.

// levelRecorder records the level on each call's context.
type levelRecorder struct {
	model  string
	levels []string
}

func (r *levelRecorder) record(ctx context.Context) (*ChatResponse, error) {
	r.levels = append(r.levels, ReasoningEffortFromContext(ctx))
	return &ChatResponse{}, nil
}

func (r *levelRecorder) Complete(ctx context.Context, _ []Message) (*ChatResponse, error) {
	return r.record(ctx)
}

func (r *levelRecorder) CompleteWithTools(ctx context.Context, _ []Message, _ []Tool) (*ChatResponse, error) {
	return r.record(ctx)
}

func (r *levelRecorder) CompleteWithToolsStream(ctx context.Context, _ []Message, _ []Tool, _ StreamCallback) (*ChatResponse, error) {
	return r.record(ctx)
}

func (r *levelRecorder) Model() string { return r.model }

func (r *levelRecorder) SetMetrics(*Metrics) {}

// WithModel returns a fresh recorder for the other model, so the test can read
// what the clone saw.
func (r *levelRecorder) WithModel(model string) Provider {
	return &levelRecorder{model: model}
}

func TestReasoningDefault1017_PutsTheModelsLevelOnAContextWithNone(t *testing.T) {
	inner := &levelRecorder{model: "ergo-1.0"}
	p := NewReasoningDefaultProvider(inner, map[string]ReasoningDefault{"ergo-1.0": {Level: ReasoningEffortOff}})
	ctx := context.Background()
	_, _ = p.Complete(ctx, nil)
	_, _ = p.CompleteWithTools(ctx, nil, nil)
	_, _ = p.CompleteWithToolsStream(ctx, nil, nil, nil)
	_, _ = p.Complete(WithReasoningEffort(ctx, ReasoningEffortLow), nil)
	want := []string{ReasoningEffortOff, ReasoningEffortOff, ReasoningEffortOff, ReasoningEffortLow}
	if len(inner.levels) != len(want) {
		t.Fatalf("levels %v, want %v", inner.levels, want)
	}
	for i := range want {
		if inner.levels[i] != want[i] {
			t.Fatalf("call %d: level %q, want %q (all: %v)", i, inner.levels[i], want[i], inner.levels)
		}
	}
}

func TestReasoningDefault1017_AModelWithoutALevelGetsNone(t *testing.T) {
	inner := &levelRecorder{model: "other"}
	p := NewReasoningDefaultProvider(inner, map[string]ReasoningDefault{"ergo-1.0": {Level: ReasoningEffortOff}})
	_, _ = p.Complete(context.Background(), nil)
	if inner.levels[0] != "" {
		t.Fatalf("a model with no default got level %q", inner.levels[0])
	}
}

func TestReasoningDefault1017_AWithModelCloneUsesItsOwnModel(t *testing.T) {
	p := NewReasoningDefaultProvider(&levelRecorder{model: "a"}, map[string]ReasoningDefault{"a": {Level: ReasoningEffortHigh}, "b": {Level: ReasoningEffortOff}})
	clone := p.(ModelOverridable).WithModel("b")
	_, _ = clone.Complete(context.Background(), nil)
	got := clone.(*ReasoningDefaultProvider).inner.(*levelRecorder).levels
	if len(got) != 1 || got[0] != ReasoningEffortOff {
		t.Fatalf("the clone for b used level %v, want off (b's, not a's)", got)
	}
	if clone.Model() != "b" {
		t.Fatalf("clone model %q", clone.Model())
	}
}

// GitHub #1259: the level and the cap are filled one by one, so a caller with
// its own level still gets the model's cap.
func TestReasoningDefault1259_TheModelsCap(t *testing.T) {
	r := &ReasoningDefaultProvider{inner: &levelRecorder{model: "qwen4"}, defaults: map[string]ReasoningDefault{
		"qwen4": {Level: ReasoningEffortXHigh, BudgetTokens: 2048}}}
	for _, tc := range []struct {
		ctx       context.Context
		wantLevel string
		wantCap   int
	}{
		{context.Background(), "xhigh", 2048},
		{WithReasoningEffort(context.Background(), "low"), "low", 2048},
		{WithReasoningBudget(context.Background(), 512), "xhigh", 512},
		{WithReasoningEffort(context.Background(), "off"), "off", 0},
	} {
		got := r.withDefault(tc.ctx)
		if l, b := ReasoningEffortFromContext(got), ReasoningBudgetFromContext(got); l != tc.wantLevel || b != tc.wantCap {
			t.Errorf("got %q/%d, want %q/%d", l, b, tc.wantLevel, tc.wantCap)
		}
	}
}

func TestReasoningDefault1017_SeesThroughAndKeepsAFixedModel(t *testing.T) {
	inner := &levelRecorder{model: "a"}
	p := NewReasoningDefaultProvider(inner, nil).(*ReasoningDefaultProvider)
	if p.Unwrap() != Provider(inner) {
		t.Fatal("Unwrap does not return the inner provider")
	}
	plain := &plainProvider1017{model: "cli"}
	q := NewReasoningDefaultProvider(plain, nil)
	if got := q.(ModelOverridable).WithModel("x"); got != q {
		t.Fatalf("a non-overridable inner provider must return the decorator itself, got %v", got)
	}
}

// plainProvider1017 implements Provider only.
type plainProvider1017 struct{ model string }

func (p *plainProvider1017) Complete(context.Context, []Message) (*ChatResponse, error) {
	return &ChatResponse{}, nil
}
func (p *plainProvider1017) CompleteWithTools(context.Context, []Message, []Tool) (*ChatResponse, error) {
	return &ChatResponse{}, nil
}
func (p *plainProvider1017) CompleteWithToolsStream(context.Context, []Message, []Tool, StreamCallback) (*ChatResponse, error) {
	return &ChatResponse{}, nil
}
func (p *plainProvider1017) Model() string { return p.model }

func (p *plainProvider1017) SetMetrics(*Metrics) {}
