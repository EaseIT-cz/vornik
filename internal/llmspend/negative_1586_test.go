package llmspend

import (
	"context"
	"testing"
)

// Review of 2027.1.0 (GitHub #1586): an agent container reports its own usage.
// A negative cost or token count in it lowered the project's counted spend, and
// so what its budget still allowed. Such a figure counts as none.
func TestNegativeFigures1586_NeverLowerSpend(t *testing.T) {
	usd := func(v float64) *float64 { return &v }
	for name, in := range map[string]Input{
		"cost":              {CostUSD: usd(-50), PromptTokens: 10},
		"prompt tokens":     {PromptTokens: -1_000_000, CompletionTokens: 5},
		"cached tokens":     {PromptTokens: 10, CacheReadTokens: -1_000_000, CacheCreationTokens: -1_000_000},
		"unreported tokens": {PromptTokens: 10, ProviderCostUSD: usd(0), Unreported: Tokens{Prompt: -1_000_000, CacheRead: -1}},
	} {
		repo := &fakeRepo{}
		r := New(repo, fixedPricing{}, "workflow_step", "agent")
		if err := r.Upsert(context.Background(), "tu_1", in); err != nil {
			t.Fatal(err)
		}
		row := repo.rows[0]
		if row.CostUSD < 0 || row.ComputedCostUSD == nil || *row.ComputedCostUSD < 0 {
			t.Errorf("%s: the row counts $%v (computed %v)", name, row.CostUSD, row.ComputedCostUSD)
		}
		if row.PromptTokens < 0 || row.CompletionTokens < 0 || row.CacheReadTokens < 0 || row.CacheCreationTokens < 0 {
			t.Errorf("%s: negative tokens were stored: %+v", name, row)
		}
	}
}
