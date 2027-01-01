package api

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

// openRouter1240 is a server that answers with OpenRouter's documented usage
// (OpenAPI ChatUsage, read 2026-12-23; documented, not observed).
func openRouter1240(t *testing.T) chat.Provider {
	t.Helper()
	const usage = `{"completion_tokens":15,"cost":0.0012,"cost_details":{"upstream_inference_cost":null},"is_byok":false,"prompt_tokens":10,"total_tokens":25}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		if strings.Contains(body.String(), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"1\",\"choices\":[],\"usage\":" + usage + "}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":` + usage + `}`))
	}))
	t.Cleanup(srv.Close)
	return chat.NewClient(srv.URL, "k", "m", chat.WithOpenRouterCaching())
}

// rowRepo1240 hands over the row the proxy records in the background.
type rowRepo1240 struct {
	mockLLMUsageRepo
	rows chan persistence.TaskLLMUsage
}

func (r *rowRepo1240) Record(_ context.Context, row *persistence.TaskLLMUsage) error {
	r.rows <- *row
	return nil
}

func pricing1240(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pricing.yaml")
	if err := os.WriteFile(path, []byte("models:\n  m: {input: 1.00, output: 0}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// GitHub #1240: OpenRouter's charge reaches the ledger, and the reply shows it
// to the agent that must report it and to nobody else.
func TestProviderCost1240_TheProxyRecordsItAndShowsOnlyTheAgent(t *testing.T) {
	agentKey := &persistence.APIKey{ProjectID: "p1", Name: persistence.TaskKeyNamePrefix + "t1", CreatedBy: "executor"}
	for name, tc := range map[string]struct {
		authOn, header bool
		key            *persistence.APIKey
		shown          bool
	}{
		"outside caller":                    {authOn: true, key: &persistence.APIKey{Name: "laptop"}},
		"outside caller, forged task id":    {authOn: true, header: true, key: &persistence.APIKey{Name: "laptop"}},
		"agent":                             {authOn: true, header: true, key: agentKey, shown: true},
		"warm agent":                        {authOn: true, header: true, key: &persistence.APIKey{ProjectID: "p1", Name: "agent:warm_p1:coder", CreatedBy: "executor-warm"}, shown: true},
		"agent, auth off":                   {header: true, shown: true},
		"caller without a task id, no auth": {},
	} {
		for _, stream := range []string{"false", "true"} {
			repo := &rowRepo1240{rows: make(chan persistence.TaskLLMUsage, 1)}
			s := NewServer(WithLogger(zerolog.Nop()), WithChatProvider(openRouter1240(t)), WithLLMUsageRepository(repo), WithPricingPath(pricing1240(t)))
			s.projectRegistry = registryOfModel1756("p1", "m")
			ctx := ContextWithAuthEnabled(context.Background(), tc.authOn)
			if tc.key != nil {
				ctx = context.WithValue(ctx, identityKey, &auth.Identity{Extra: map[string]any{auth.ExtraDBKeyRow: tc.key}})
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions",
				strings.NewReader(`{"model":"m","stream":`+stream+`,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)).WithContext(ctx)
			if tc.header {
				req.Header.Set("X-Vornik-Task-ID", "t1")
			}
			w := httptest.NewRecorder()
			s.ChatCompletions(w, asModelCaller(req))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"completion_tokens":15`) {
				t.Fatalf("%s/stream=%s: %d %s", name, stream, w.Code, w.Body.String())
			}
			if shown := strings.Contains(w.Body.String(), `"provider_cost_usd":0.0012`); shown != tc.shown {
				t.Errorf("%s/stream=%s: provider cost shown = %v, want %v: %s", name, stream, shown, tc.shown, w.Body.String())
			}
			if tc.header {
				continue // the agent's own report records the call
			}
			var row persistence.TaskLLMUsage
			select { // it is recorded after the reply
			case row = <-repo.rows:
			case <-time.After(10 * time.Second):
				t.Fatalf("%s/stream=%s: no row", name, stream)
			}
			if row.CostUSD != 0.0012 || row.CostSource != persistence.CostSourceProvider || row.ComputedCostUSD == nil || math.Abs(*row.ComputedCostUSD-0.00001) > 1e-12 {
				t.Errorf("%s/stream=%s: recorded %+v", name, stream, row)
			}
		}
	}
}

// What the agent reports while a step runs, 1M input tokens at $1: charged,
// charged in part, and an agent that knows no provider cost.
func TestProviderCost1240_AnAgentsReport(t *testing.T) {
	for name, tc := range map[string]struct {
		fields string
		want   float64
		source string
	}{
		"charged":            {`"provider_cost_usd":0.25,"unreported_tokens":{"prompt":0},`, 0.25, persistence.CostSourceProvider},
		"free":               {`"provider_cost_usd":0,`, 0, persistence.CostSourceProvider},
		"charged in part":    {`"provider_cost_usd":0.25,"unreported_tokens":{"prompt":400000},`, 0.65, persistence.CostSourceComputed},
		"no cost, or an old": {``, 0.9, persistence.CostSourceComputed},
	} {
		repo := &capturingLLMUsageRepo{}
		body := `{"usage_id":"u","project_id":"p","role":"coder","model":"m",` + tc.fields +
			`"prompt_tokens_exclude_cache":true,"prompt_tokens":1000000,"completion_tokens":5,"cost_usd":0.9}`
		rec := httptest.NewRecorder()
		NewServer(WithLogger(zerolog.Nop()), WithPricingPath(pricing1240(t)), WithLLMUsageRepository(repo)).
			IngestLLMUsage(rec, httptest.NewRequest(http.MethodPost, "/api/v1/internal/llm-usage", strings.NewReader(body)))
		if rec.Code != http.StatusNoContent || repo.row == nil {
			t.Fatalf("%s: status %d: %s", name, rec.Code, rec.Body.String())
		}
		if math.Abs(repo.row.CostUSD-tc.want) > 1e-9 || repo.row.CostSource != tc.source {
			t.Errorf("%s: recorded %v %q, want %v %q", name, repo.row.CostUSD, repo.row.CostSource, tc.want, tc.source)
		}
	}
}
