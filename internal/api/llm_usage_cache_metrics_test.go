package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIngestLLMUsage_CumulativeFlushesCountCacheTokensOnce — GitHub
// #1333, found at review. The agent flushes cumulative cache totals
// after every LLM iteration for the same (task, execution, step,
// role) row. The ledger upsert replaces the row, but the cache
// metrics sink is additive, so forwarding every flush's full totals
// counted the same tokens repeatedly. After flushes reporting
// cumulative totals T1 then T2 for one derived usage id, the sink
// must see Tn in total, not T1+T2.
func TestIngestLLMUsage_CumulativeFlushesCountCacheTokensOnce(t *testing.T) {
	repo := &capturingLLMUsageRepo{}
	metrics := &stubCacheMetrics{}
	server := NewServer(WithLogger(zerolog.Nop()),
		WithLLMUsageRepository(repo),
		WithChatCacheMetrics(metrics))

	post := func(creation, read int64) {
		body := `{
			"usage_id":"tu_task1_step1_coder",
			"project_id":"p1",
			"task_id":"task1",
			"execution_id":"exec1",
			"step_id":"step1",
			"role":"coder",
			"model":"gpt-test",
			"prompt_tokens":100,
			"prompt_tokens_exclude_cache":true,
			"cache_creation_tokens":` + itoa(int(creation)) + `,
			"cache_read_tokens":` + itoa(int(read)) + `
		}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/llm-usage", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		server.IngestLLMUsage(rec, req)
		require.Equal(t, http.StatusNoContent, rec.Code, "body: %s", rec.Body.String())
	}

	post(100, 200)
	post(150, 500)

	var creation, read int64
	for _, c := range metrics.calls {
		creation += c.creation
		read += c.read
	}
	assert.Equal(t, int64(150), creation, "creation must be counted once at the final cumulative total")
	assert.Equal(t, int64(500), read, "read must be counted once at the final cumulative total")
}

// Review of PR #1341: the reports of finished steps must not stay for ever, and
// a step that starts again counts from zero.
func TestObserveCumulativeChatCacheUsage_1333_ForgetsAndRestarts(t *testing.T) {
	metrics := &stubCacheMetrics{}
	s := &Server{chatCacheMetrics: metrics}
	observe := func(id string, creation, read int64) {
		s.observeCumulativeChatCacheUsage(id, "m", "coder", "workflow_step", cacheTokens{0, creation, read})
	}
	observe("done", 1, 1)
	observe("running", 1, 1)
	s.stepCacheTotals["done"] = cacheTotals{cacheTokens: cacheTokens{0, 1, 1}, at: time.Now().Add(-25 * time.Hour)}

	observe("next", 5, 7)
	assert.NotContains(t, s.stepCacheTotals, "done")
	assert.Contains(t, s.stepCacheTotals, "running")

	observe("next", 5, 7) // the same report again adds nothing
	require.Len(t, metrics.calls, 3)
	observe("next", 2, 3) // a restart
	require.Len(t, metrics.calls, 4)
	assert.Equal(t, int64(2), metrics.calls[3].creation)
	assert.Equal(t, int64(3), metrics.calls[3].read)
}
