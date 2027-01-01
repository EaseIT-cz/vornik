package ui

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1330, found at review: the hit ratio left cache writes out of the
// input, and "saved" did not subtract what the writes cost.
func TestSpend1330_CacheFiguresCountTheWrites(t *testing.T) {
	page := func(creation, read int64) string {
		repo := &roleModelLimitRepo{roleModels: []persistence.RoleModelSpend{{
			Role: "lead", Model: "m-cache", CostUSD: 50, StepCount: 1,
			PromptTokens: 1_000_000, CacheCreationTokens: creation, CacheReadTokens: read,
		}}}
		repo.sum = 50
		return renderSpend(t, NewServer(WithLLMUsageRepository(repo), WithAssistantPricing(cachePricing(t))), "7d")
	}

	// 5M reads save $9/M, 4M writes cost $2.50/M over plain input: $45 - $10.
	got := page(4_000_000, 5_000_000)
	assert.Contains(t, section(got, "Total spend ·", 1500), "saved $35.00 via provider prompt cache")
	assert.Contains(t, section(got, "Top role + model combos", 6000), "50%") // 5 of 10M input tokens

	// Writes that nothing read back are a loss, and the page says so.
	assert.Contains(t, section(page(4_000_000, 0), "Total spend ·", 1500),
		"provider prompt cache cost $10.00 more than it saved")
}
