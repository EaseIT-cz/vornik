package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"vornik.io/vornik/internal/persistence"
)

type costSourceRepo1240 struct {
	extendedLLMUsageRepo
	byModel []persistence.RoleModelSpend
}

func (s *costSourceRepo1240) AggregateByRoleModel(context.Context, time.Time, time.Time, int, string) ([]persistence.RoleModelSpend, error) {
	return s.byModel, nil
}

// GitHub #1240: the spend page says which part of the total a provider charged,
// which was calculated and which nobody bills for, and compares the first two
// per model.
func TestSpend1240_ShowsHowEachCostIsKnown(t *testing.T) {
	page := func(repo persistence.TaskLLMUsageRepository) string {
		rec := httptest.NewRecorder()
		NewServer(WithLLMUsageRepository(repo)).Spend(rec, httptest.NewRequest(http.MethodGet, "/spend", nil))
		return rec.Body.String()
	}
	body := page(&costSourceRepo1240{
		extendedLLMUsageRepo: extendedLLMUsageRepo{bySource: []persistence.SourceSpend{
			{Source: "agent", CostUSD: 15, CallCount: 1, ProviderCostUSD: 1, ComputedCostUSD: 2, NotionalCostUSD: 4},
		}},
		byModel: []persistence.RoleModelSpend{
			{Role: "a", Model: "vendor/m", CostUSD: 1, ProviderCostUSD: 0.75, ProviderDeltaUSD: 0.25, ProviderRows: 1},
			{Role: "b", Model: "vendor/m", CostUSD: 1, ProviderCostUSD: 0.25, ProviderDeltaUSD: 0.25, ProviderRows: 1},
			{Role: "a", Model: "silent/m", CostUSD: 14},
		},
	})
	assert.Contains(t, body, "charged by provider $1.00 · calculated $2.00 · self-hosted $4.00 · not recorded $8.00")
	assert.Equal(t, []ProviderCostRow{{Model: "vendor/m", ProviderUSD: 1, CalculatedUSD: 0.5, DeltaUSD: 0.5}},
		providerCostRows([]persistence.RoleModelSpend{
			{Role: "a", Model: "vendor/m", ProviderCostUSD: 0.75, ProviderDeltaUSD: 0.25, ProviderRows: 1},
			{Role: "b", Model: "vendor/m", ProviderCostUSD: 0.25, ProviderDeltaUSD: 0.25, ProviderRows: 1},
			{Role: "a", Model: "silent/m", CostUSD: 14},
		}))
	assert.Contains(t, body, `data-block="spend-provider-costs"`)

	plain := page(&costSourceRepo1240{extendedLLMUsageRepo: extendedLLMUsageRepo{bySource: []persistence.SourceSpend{
		{Source: "agent", CostUSD: 2, CallCount: 1, ComputedCostUSD: 2},
	}}})
	assert.NotContains(t, plain, `data-block="spend-provider-costs"`)
	assert.NotContains(t, plain, "not recorded $")
}
