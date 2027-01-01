package executor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/pricing"
)

// GitHub #1236: a step whose agent reports 1M input tokens, 800K of them
// cached, costs 200K at the input price and 800K at the cache price. An older
// agent image reports the same step with the cached part inside the prompt.
func TestPromptTokens1236_AStepIsNotChargedTwiceForCachedInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pricing.yaml")
	require.NoError(t, os.WriteFile(path, []byte("models:\n  m: {input: 1.00, output: 2.00, cache_read: 0.10}\n"), 0o644))
	table, err := pricing.Load(path)
	require.NoError(t, err)
	for name, usage := range map[string]string{
		"new agent":   `{"prompt_tokens":200000,"cache_read_tokens":800000,"prompt_tokens_exclude_cache":true,"iterations":3}`,
		"older agent": `{"prompt_tokens":1000000,"cache_read_tokens":800000,"iterations":3}`,
	} {
		repo := newStubLLMUsageRepo()
		e := &Executor{pricing: table, logger: zerolog.Nop(), spend: llmspend.New(repo, table, persistence.TaskLLMUsageSourceWorkflowStep, "worker")}
		e.recordLLMUsageFromResult(context.Background(), &persistence.Task{ID: "t", ProjectID: "p"}, &persistence.Execution{ID: "e"},
			"s", "coder", "m", []byte(`{"usage":`+usage+`}`))
		require.Len(t, repo.rows, 1, name)
		assert.InDelta(t, 0.28, repo.rows[0].CostUSD, 1e-9, name)
		assert.Equal(t, int64(200_000), repo.rows[0].PromptTokens, name)
	}
}
