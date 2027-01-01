package api

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1330, found at review: `prefix` was documented as working and marked
// nothing. It is now an old name for `auto`, from the config and from a
// request, down to the bytes the provider receives.
func TestChatProxy1330_PrefixModeCaches(t *testing.T) {
	var sent string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		_, _ = io.WriteString(w, `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`+"\n\n"+`data: {"type":"message_stop"}`+"\n\n")
	}))
	defer upstream.Close()

	const tools = `"tools":[{"type":"function","function":{"name":"t","parameters":{"type":"object"}}}]`
	for name, c := range map[string]struct {
		daemon, request string
		marks           int
	}{
		"the config says prefix":   {"prefix", "", 2},
		"the request says prefix":  {"", `,"cache_strategy":{"mode":"prefix"}`, 2},
		"an old client sends ttl":  {"", `,"cache_strategy":{"mode":"auto","ttl":300000000000}`, 2},
		"the config says auto":     {"auto", "", 2},
		"the config says off":      {"off", "", 0},
		"an unknown mode is quiet": {"sometimes", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Server{logger: zerolog.Nop(), promptCacheMode: c.daemon,
				chatProvider: chat.NewAnthropicClient(upstream.URL, "k", "claude-opus-5-6")}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", strings.NewReader(
				`{"model":"claude-opus-5-6","messages":[{"role":"system","content":"s"},{"role":"user","content":"hi"}],`+tools+c.request+`}`))
			w := httptest.NewRecorder()
			sent = ""
			s.ChatCompletions(w, asModelCaller(req))
			require.NotEmpty(t, sent, "nothing reached the provider: %d %s", w.Code, w.Body.String())
			assert.Equal(t, c.marks, strings.Count(sent, `"cache_control"`), sent)
		})
	}
}

// metricValue is the value of the named series for one role, or -1 when absent.
func metricValue(t *testing.T, reg *prometheus.Registry, name, role string) float64 {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "role" && l.GetValue() == role {
					return m.GetGauge().GetValue() + m.GetCounter().GetValue()
				}
			}
		}
	}
	return -1
}

// GitHub #1330, found at review: the hit ratio left plain input out, so a
// provider that reports no writes always showed 1.0, and the savings did not
// show what the writes cost.
func TestIngestLLMUsage1330_TheRatioIsAShareOfTheWholeInput(t *testing.T) {
	pricingPath := filepath.Join(t.TempDir(), "pricing.yaml")
	require.NoError(t, os.WriteFile(pricingPath, []byte("models:\n  m: { input: 10.0, output: 50.0 }\n"), 0o600))
	reg := prometheus.NewRegistry()
	s := NewServer(WithLogger(zerolog.Nop()), WithLLMUsageRepository(&capturingLLMUsageRepo{}),
		WithPricingPath(pricingPath), WithChatCacheMetrics(chat.NewMetrics(reg)))
	report := func(role string, prompt, creation, read int) {
		body := fmt.Sprintf(`{"usage_id":"u-%s","project_id":"p","task_id":"t","execution_id":"e","step_id":"s","role":%q,"model":"m",
			"prompt_tokens":%d,"prompt_tokens_exclude_cache":true,"cache_creation_tokens":%d,"cache_read_tokens":%d}`,
			role, role, prompt, creation, read)
		rec := httptest.NewRecorder()
		s.IngestLLMUsage(rec, httptest.NewRequest(http.MethodPost, "/api/v1/internal/llm-usage", bytes.NewBufferString(body)))
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	}
	const ratio = "vornik_chat_cache_hit_ratio"

	report("no-writes", 100, 0, 0) // the first round reads nothing and still counts
	report("no-writes", 700, 0, 300)
	assert.InDelta(t, 0.3, metricValue(t, reg, ratio, "no-writes"), 1e-9)

	report("claude", 100, 1_000_000, 0)
	report("claude", 200, 1_000_000, 2_999_800) // running totals
	assert.InDelta(t, 0.74995, metricValue(t, reg, ratio, "claude"), 1e-9)

	report("never", 500, 0, 0)
	assert.InDelta(t, 0, metricValue(t, reg, ratio, "never"), 1e-9)

	// 2,999,800 reads at $9/M saved; 1M writes at $2.50/M over plain input.
	assert.InDelta(t, 26.9982, metricValue(t, reg, "vornik_chat_cache_dollars_saved_total", "claude"), 1e-6)
	assert.InDelta(t, 2.5, metricValue(t, reg, "vornik_chat_cache_write_surcharge_dollars_total", "claude"), 1e-9)
}
