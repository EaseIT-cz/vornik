package api

// GitHub #1125 (LLD 21, amendment 2026-12-15): whoami and catalog report
// the key's lifetime spend and, when capped, the remaining budget, from the
// same sum the delegate budget check uses. Unknown spend is absent, never 0.

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func budgetFields1125(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out), text)
	return out
}

func TestKeyBudget1125_WhoamiAndCatalogReportSpendAndRemaining(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.llmUsageRepo = stubUsageRepo{spend: 1.25}
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	capUSD := 5.0
	keyRepo.rows[len(keyRepo.rows)-1].BudgetCapUSD = &capUSD
	out := budgetFields1125(t, mustCall1125(t, srv, raw))
	assert.Equal(t, 5.0, out["budget_cap_usd"])
	assert.Equal(t, 1.25, out["budget_spent_usd"])
	assert.Equal(t, 3.75, out["budget_remaining_usd"])
	// catalog keeps only the cap: it is fetched at every session start.
	text, isErr := cmcpCallTool(t, srv, raw, "catalog", map[string]any{})
	require.False(t, isErr, text)
	cat := budgetFields1125(t, text)
	assert.Equal(t, 5.0, cat["budget_cap_usd"])
	assert.NotContains(t, cat, "budget_spent_usd")
	srv.llmUsageRepo = stubUsageRepo{spend: 7}
	assert.Equal(t, 0.0, budgetFields1125(t, mustCall1125(t, srv, raw))["budget_remaining_usd"], "floored at 0")
}

func TestKeyBudget1125_UncappedAndUnknown(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.llmUsageRepo = stubUsageRepo{spend: 0.5}
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	out := budgetFields1125(t, mustCall1125(t, srv, raw))
	assert.Equal(t, 0.5, out["budget_spent_usd"], "spend is reported without a cap")
	assert.NotContains(t, out, "budget_remaining_usd")

	srv.llmUsageRepo = stubUsageRepo{err: errors.New("db down")}
	out = budgetFields1125(t, mustCall1125(t, srv, raw))
	assert.NotContains(t, out, "budget_spent_usd", "unknown spend is absent, never 0")
	srv.llmUsageRepo = nil
	out = budgetFields1125(t, mustCall1125(t, srv, raw))
	assert.NotContains(t, out, "budget_spent_usd")
}

func TestKeyBudget1125_BrokerWhoamiReportsItToo(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.projectRegistry = seedBrokerRegistry(t)
	srv.llmUsageRepo = stubUsageRepo{spend: 2}
	raw, _ := seedCompanionKey(t, keyRepo, "broker-acme", nil)
	capUSD := 3.0
	keyRepo.rows[len(keyRepo.rows)-1].BudgetCapUSD = &capUSD
	out := budgetFields1125(t, mustCall1125(t, srv, raw))
	assert.Equal(t, 2.0, out["budget_spent_usd"])
	assert.Equal(t, 1.0, out["budget_remaining_usd"])
}

func mustCall1125(t *testing.T, srv *Server, raw string) string {
	t.Helper()
	text, isErr := cmcpCallTool(t, srv, raw, "whoami", map[string]any{})
	require.False(t, isErr, text)
	return text
}
