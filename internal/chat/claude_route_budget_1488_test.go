package chat

import (
	"encoding/json"
	"testing"
)

// GitHub #1488: chat.router.claude_subscription.thinking_budget was sent to
// every model on a call with no reasoning level. Claude 4.7 and later answer
// 400 to a budget (Anthropic, "Extended thinking", migration, read
// 2026-12-26), so setting one broke every such call. A model that takes no
// budget gets none; one that thinks only when asked is asked.
//
// Found at: reading the code. No test can reach Anthropic; this one checks the
// request, which decides the answer.
func TestClaudeSubscription1488_TheRouteBudgetGoesOnlyWhereItIsTaken(t *testing.T) {
	const budget, adaptive, none = "budget 8192", "adaptive", "-"
	for model, want := range map[string]string{
		"claude-haiku-4-5-20251001": budget, "claude-sonnet-4-5-20250929": budget, "claude-opus-4-5-20251101": budget,
		"claude-opus-4-6": budget, "claude-sonnet-4-6": budget, "claude-mythos-preview": budget,
		"claude-opus-4-7": adaptive, "claude-opus-4-8": adaptive,
		"claude-opus-5": none, "claude-sonnet-5": none, "claude-opus-5-6": none, "claude-sonnet-5-6": none,
		"claude-haiku-5-5": none, "claude-fable-5-2": none, "claude-opus-6": none,
	} {
		if got := claudeBody1259(ctx1259("", 0), t, model, 16384, WithClaudeSubscriptionThinkingBudget(8192)); got != want {
			t.Errorf("%s: %s, want %s", model, got, want)
		}
		// Without a route budget nothing asks a model to think.
		if got := claudeBody1259(ctx1259("", 0), t, model, 16384); got != none {
			t.Errorf("%s without a budget: %s", model, got)
		}
	}
}

// A budget that is not sent does not decide max_tokens: the request's own cap,
// smaller than the budget, was dropped for the route's.
func TestClaudeSubscription1488_AnUnsentBudgetKeepsTheRequestsMaxTokens(t *testing.T) {
	c := NewClaudeSubscriptionClient("claude-opus-5-6", WithClaudeSubscriptionMaxTokens(16384), WithClaudeSubscriptionThinkingBudget(8192))
	raw, err := c.buildRequestBodyCtx(WithRequestMaxTokens(ctx1259("", 0), 4000), hi1259, nil, claudeAccountInfo{}, "s")
	if err != nil {
		t.Fatal(err)
	}
	var b map[string]any
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	if b["max_tokens"] != 4000.0 {
		t.Errorf("max_tokens %v, want the request's 4000", b["max_tokens"])
	}
}

// Found by the companion review of #1488: a route whose budget is not below its
// own max_tokens sent both as set. Anthropic answers 400 to that where
// interleaved thinking is not in effect (Opus 4.6 ignores the beta this client
// sends); elsewhere max_tokens is still the hard limit, so thinking can leave
// no room for the answer (extended thinking reference and troubleshooting,
// read 2026-12-26).
func TestClaudeSubscription1488_TheRouteBudgetFitsBelowMaxTokens(t *testing.T) {
	for _, tc := range []struct {
		budget, routeMax, requestMax int
		want                         string
		wantMax                      float64
	}{
		{16384, 8192, 0, "budget 4096", 8192},
		{8192, 8192, 0, "budget 4096", 8192},
		{8192, 0, 0, "budget 4096", 8192},        // the package's default max_tokens
		{16384, 8192, 4000, "budget 4096", 8192}, // the request's smaller cap still gives way to the route's
		{4096, 2048, 0, "budget 1024", 2048},
		{4096, 2047, 0, "-", 2047}, // half is under the minimum: no thinking
		{4096, 2047, 1500, "-", 1500},
		{8191, 8192, 0, "budget 8191", 8192}, // fits: sent as set
	} {
		c := NewClaudeSubscriptionClient("claude-sonnet-4-6", WithClaudeSubscriptionMaxTokens(tc.routeMax), WithClaudeSubscriptionThinkingBudget(tc.budget))
		raw, err := c.buildRequestBodyCtx(WithRequestMaxTokens(ctx1259("", 0), tc.requestMax), hi1259, nil, claudeAccountInfo{}, "s")
		if err != nil {
			t.Fatal(err)
		}
		var b map[string]any
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		if got := claudeReasoning1259(t, raw); got != tc.want || b["max_tokens"] != tc.wantMax {
			t.Errorf("budget %d, route max %d, request max %d: %s with max_tokens %v, want %s with %v", tc.budget, tc.routeMax, tc.requestMax, got, b["max_tokens"], tc.want, tc.wantMax)
		}
	}
}
