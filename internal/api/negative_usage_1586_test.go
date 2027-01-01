package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Review of 2027.1.0 (GitHub #1586): an agent that reported a negative cost or
// negative tokens lowered the spend its project's budget counts.
func TestIngestLLMUsage1586_ANegativeReportLowersNothing(t *testing.T) {
	for _, figures := range []string{
		`"prompt_tokens":10,"cost_usd":-50`,
		`"prompt_tokens":-1000000,"completion_tokens":5,"cost_usd":0.01`,
		`"prompt_tokens":10,"provider_cost_usd":0,"unreported_tokens":{"prompt":-1000000}`,
	} {
		repo := &capturingLLMUsageRepo{}
		s := NewServer(WithLogger(zerolog.Nop()), WithLLMUsageRepository(repo), WithPricingPath(pricing1240(t)))
		rec := httptest.NewRecorder()
		s.IngestLLMUsage(rec, httptest.NewRequest(http.MethodPost, "/api/v1/internal/llm-usage", bytes.NewBufferString(
			`{"usage_id":"u","project_id":"p","task_id":"t","execution_id":"e","step_id":"s","role":"coder","model":"m","prompt_tokens_exclude_cache":true,`+figures+`}`)))
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		require.NotNil(t, repo.row, figures)
		assert.GreaterOrEqual(t, repo.row.CostUSD, 0.0, figures)
		assert.GreaterOrEqual(t, repo.row.PromptTokens, int64(0), figures)
	}
}
