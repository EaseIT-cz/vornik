package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/executor"
)

// GitHub #1259 (reasoning-control design, amendment 2026-12-24): what each
// OpenAI-compatible kind, as the daemon builds it, is sent for each level and
// with a cap, when the daemon's own call carries neither and both come from
// model_limits. The agent's calls take the same clients.
func TestReasoning1259_TheRouterSendsEachModelsLevelAndCap(t *testing.T) {
	const capTokens = 2048
	for _, tc := range []struct {
		kind    string
		takesIt bool              // the cap is sent
		mapped  map[string]string // levels sent as another
	}{
		{"http", true, nil},
		{"http:box", true, nil},
		{"openrouter", false, nil},
		{"ollama_cloud", false, nil},
		{"vertex", false, map[string]string{"xhigh": "high", "max": "high"}},
	} {
		for _, level := range append([]string{""}, config.ReasoningLevels...) {
			for _, budget := range []int{0, capTokens} {
				name := tc.kind + "/" + level
				var mu sync.Mutex
				var bodies []map[string]any
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					var b map[string]any
					_ = json.Unmarshal(raw, &b)
					mu.Lock()
					bodies = append(bodies, b)
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
				}))
				c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
				rc := config.ChatRouterConfig{Default: tc.kind}
				switch tc.kind {
				case "http":
					rc.HTTP = config.ChatHTTPSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: "m"}
				case "http:box":
					rc.Endpoints = map[string]config.ChatEndpointConfig{"box": {Endpoint: srv.URL, Model: "m"}}
				case "openrouter":
					rc.OpenRouter = config.ChatOpenRouterSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: "m"}
				case "ollama_cloud":
					rc.OllamaCloud = config.ChatOllamaCloudSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: "m"}
				case "vertex":
					rc.Vertex = config.ChatVertexSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", ProjectID: "p", Model: "m"}
				}
				c.Config.Chat = config.ChatConfig{Enabled: true, Provider: "router", Model: "m", Router: rc}
				c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{"m": {Reasoning: level, ReasoningBudgetTokens: budget}}
				require.NoError(t, c.initChatRouter(c.Config.Chat), name)
				_, err := c.ChatClient.Complete(context.Background(), []chat.Message{{Role: "user", Content: "hi"}})
				require.NoError(t, err, name)
				srv.Close()

				var wantLevel, wantCap any
				switch {
				case level == "off":
					wantLevel = "none"
				case tc.mapped[level] != "":
					wantLevel = tc.mapped[level]
				case level != "":
					wantLevel = level
				}
				if tc.takesIt && budget > 0 && level != "off" {
					wantCap = float64(budget)
				}
				require.Len(t, bodies, 1, name)
				require.Equal(t, wantLevel, bodies[0]["reasoning_effort"], "%s cap %d: reasoning_effort", name, budget)
				require.Equal(t, wantCap, bodies[0]["reasoning_budget_tokens"], "%s cap %d: reasoning_budget_tokens", name, budget)
			}
		}
	}
}

// A daemon with chat.provider: http has no router; its own calls carry the
// model's level and cap too.
func TestReasoning1259_AnInstallWithoutARouterSendsThem(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
	c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{"m": {Reasoning: "xhigh", ReasoningBudgetTokens: 2048}}
	require.NoError(t, c.initChatHTTP(config.ChatConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: "m"}))
	_, err := c.ChatClient.Complete(context.Background(), []chat.Message{{Role: "user", Content: "hi"}})
	require.NoError(t, err)
	require.Equal(t, "xhigh", body["reasoning_effort"])
	require.Equal(t, 2048.0, body["reasoning_budget_tokens"])
}

// An unknown model_limits level is logged and ignored, and none is off, for
// the agents (the executor's limits) and for the daemon's own calls. The rest
// of the entry stays (review of 4529caa3c).
func TestReasoning1259_AnUnknownModelLevelIsIgnored(t *testing.T) {
	cfg := &config.Config{}
	cfg.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{
		"typo": {Reasoning: "ultra", MaxTokens: 9000}, "none": {Reasoning: "none"}, "ok": {Reasoning: "xhigh", ReasoningBudgetTokens: 2048},
	}
	var log bytes.Buffer
	limits := executorModelLimits(cfg.Runtime.AgentLLM, zerolog.New(&log))
	require.Equal(t, map[string]executor.ModelLimit{
		"typo": {MaxTokens: 9000}, "none": {Reasoning: "off"}, "ok": {Reasoning: "xhigh", ReasoningBudgetTokens: 2048},
	}, limits)
	require.Contains(t, log.String(), `"ultra"`)
	require.Contains(t, log.String(), "off, low, medium, high, xhigh, max")
	require.Equal(t, 1, strings.Count(log.String(), "\n"), "one warning: %s", log.String())
	require.Equal(t, map[string]chat.ReasoningDefault{"none": {Level: "off"}, "ok": {Level: "xhigh", BudgetTokens: 2048}}, reasoningDefaults(cfg))
}
