package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

// GitHub #1017 (reasoning control design, amendment 2026-12-05): with
// model_limits setting reasoning: off for the chat model, the daemon's own
// chat calls sent no reasoning level; on the operator's instance (2026-12-03)
// chat.model kept reasoning. Found at: production, compared as the e2e-lane.
// Regression test at: integration, the router initChatRouter builds against a
// real HTTP server, with the model-health breaker on and off. Lower because
// the observable is the request the provider sends, which this server records
// byte for byte; nothing above the router changes it.
func TestReasoningDefault1017_TheRouterSendsTheModelsLevel(t *testing.T) {
	for _, healthOn := range []bool{true, false} {
		var mu sync.Mutex
		var efforts []any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(b, &body)
			mu.Lock()
			efforts = append(efforts, body["reasoning_effort"])
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
		}))
		c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
		on := healthOn
		c.Config.Chat = config.ChatConfig{
			Enabled: true, Provider: "router", Model: "ergo-1.0",
			Router: config.ChatRouterConfig{
				Default: "http",
				HTTP:    config.ChatHTTPSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: "ergo-1.0"},
				Health:  config.ChatHealthConfig{Enabled: &on},
			},
		}
		c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{"ergo-1.0": {Reasoning: "off"}}
		require.NoError(t, c.initChatRouter(c.Config.Chat))

		msgs := []chat.Message{{Role: "user", Content: "hi"}}
		_, err := c.ChatClient.Complete(context.Background(), msgs)
		require.NoError(t, err)
		_, err = c.ChatClient.Complete(chat.WithReasoningEffort(context.Background(), chat.ReasoningEffortLow), msgs)
		require.NoError(t, err)
		srv.Close()

		mu.Lock()
		require.Equal(t, []any{"none", "low"}, efforts,
			"health breaker on=%v: a call with no level must send the model's off as none; a caller's low must stay low", healthOn)
		mu.Unlock()
	}
}
