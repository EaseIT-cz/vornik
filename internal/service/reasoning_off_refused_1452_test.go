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
	"vornik.io/vornik/internal/memory/graph"
)

// GitHub #1452: the model's setting is reasoning: off; the model takes low,
// refuses "none", and without a level thinks until the token ceiling. After the
// daemon's first call that has no level of its own (a memory title), most graph
// extractions were cut off, and 11,243 notes never reached the graph.
//
// Found at: production (daemon log and database, 2026-12-26), compared as the
// e2e-lane. Regression test at: integration, the real router and the real
// extractor against an HTTP server. Lower because no test reaches Bedrock; its
// own loop is tested in internal/chat/reasoning_off_refused_1452_test.go.
func TestReasoning1452_AnotherCallersOffDoesNotCutTheGraphOff(t *testing.T) {
	const model = "thinks-1452"
	var mu sync.Mutex
	var efforts []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		effort := body["reasoning_effort"]
		mu.Lock()
		efforts = append(efforts, effort)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch effort {
		case "none":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"message":"reasoning_effort: bad value"}}`)
		case "low":
			_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"[{\"type\":\"VENDOR\",\"name\":\"ACME\",\"char_start\":0,\"char_end\":4}]"},"finish_reason":"stop"}]}`)
		default: // no level: the whole budget goes to thinking
			_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"length"}]}`)
		}
	}))
	defer srv.Close()

	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
	c.Config.Chat = config.ChatConfig{
		Enabled: true, Provider: "router", Model: model,
		Router: config.ChatRouterConfig{
			Default: "http",
			HTTP:    config.ChatHTTPSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: model},
		},
	}
	c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{model: {Reasoning: "off"}}
	require.NoError(t, c.initChatRouter(c.Config.Chat))

	_, err := c.ChatClient.Complete(context.Background(), []chat.Message{{Role: "user", Content: "a title"}})
	require.NoError(t, err)

	found, _, err := graph.NewExtractor(c.ChatClient, model).Extract(context.Background(), "ACME sells blinds.")
	require.NoError(t, err, "the extractor asks for low, and the model takes low")
	require.Len(t, found, 1)
	require.Equal(t, []any{"none", nil, "low"}, efforts)
}
