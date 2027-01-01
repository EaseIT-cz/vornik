package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pricing"
)

// GitHub #1240: the end-of-step row counts what the provider charged, prices
// only the calls it said nothing about, and the cost counter agrees with it.
func TestProviderCost1240_TheStepRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pricing.yaml")
	require.NoError(t, os.WriteFile(path, []byte("models:\n  m: {input: 1.00, output: 2.00, cache_read: 0.10}\n"), 0o644))
	table, err := pricing.Load(path)
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		fields string
		want   float64
		source string
	}{
		"every call charged": {`"prompt_tokens_exclude_cache":true,"provider_cost_usd":0.25,"unreported_tokens":{"prompt":0},`, 0.25, persistence.CostSourceProvider},
		"a free model":       {`"prompt_tokens_exclude_cache":true,"provider_cost_usd":0,`, 0, persistence.CostSourceProvider},
		"some calls charged": {`"prompt_tokens_exclude_cache":true,"provider_cost_usd":0.25,"unreported_tokens":{"prompt":400000},`, 0.65, persistence.CostSourceComputed},
		// The prompt includes 300K cached: 100K at $1 and 300K at $0.10.
		"cached input inside the prompt": {`"provider_cost_usd":0.25,"unreported_tokens":{"prompt":400000,"cache_read":300000},`, 0.38, persistence.CostSourceComputed},
		"no cost reported":               {`"prompt_tokens_exclude_cache":true,`, 1, persistence.CostSourceComputed},
	} {
		repo := newStubLLMUsageRepo()
		m := NewMetrics(prometheus.NewRegistry())
		e := &Executor{pricing: table, metrics: m, logger: zerolog.Nop(), spend: llmspend.New(repo, table, persistence.TaskLLMUsageSourceWorkflowStep, "worker")}
		e.recordLLMUsageFromResult(context.Background(), &persistence.Task{ID: "t", ProjectID: "p"}, &persistence.Execution{ID: "e"},
			"s", "coder", "m", []byte(`{"usage":{`+tc.fields+`"prompt_tokens":1000000,"iterations":3}}`))
		require.Len(t, repo.rows, 1, name)
		row := repo.rows[0]
		assert.InDelta(t, tc.want, row.CostUSD, 1e-9, name)
		assert.Equal(t, tc.source, row.CostSource, name)
		require.NotNil(t, row.ComputedCostUSD, name)
		assert.InDelta(t, 1, *row.ComputedCostUSD, 1e-9, name)
		assert.InDelta(t, tc.want, testutil.ToFloat64(m.LLMCostUSDTotal.WithLabelValues("p", "coder", "m")), 1e-9, name)
	}
}
