package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

func anthropicRouterConfig(sub config.ChatAnthropicSubConfig) *Container {
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
	c.Config.Chat = config.ChatConfig{Enabled: true, Provider: "router",
		Router: config.ChatRouterConfig{Anthropic: sub}}
	return c
}

// GitHub #1237: enabled with no key, the daemon says which setting is
// missing instead of failing on the first call.
func TestInitChatRouter_AnthropicRequiresAPIKey(t *testing.T) {
	c := anthropicRouterConfig(config.ChatAnthropicSubConfig{Enabled: true, Model: "claude-opus-5-6"})
	err := c.initChatRouter(c.Config.Chat)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "chat.router.anthropic")
	assert.Contains(t, err.Error(), "api_key")
}

// The configured key, endpoint, model and output cap reach the provider
// through the router the daemon builds.
func TestInitChatRouter_AnthropicCallsWithItsSettings(t *testing.T) {
	var key, path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, path = r.Header.Get("x-api-key"), r.URL.RequestURI()
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n")
	}))
	defer srv.Close()
	c := anthropicRouterConfig(config.ChatAnthropicSubConfig{
		Enabled: true, APIKey: "k", Endpoint: srv.URL, Model: "claude-opus-5-6", MaxTokens: 9000})
	require.NoError(t, c.initChatRouter(c.Config.Chat))
	_, err := c.ChatClient.Complete(context.Background(), []chat.Message{{Role: "user", Content: "hi"}})
	require.NoError(t, err)
	assert.Equal(t, "k", key)
	assert.Equal(t, "/v1/messages", path)
	assert.Equal(t, "claude-opus-5-6", body["model"])
	assert.EqualValues(t, 9000, body["max_tokens"])
}

// Adding a key must not move plan-billed calls to paid use: claude- models
// stay on an enabled subscription.
func TestDefaultRouterRoutes_AnthropicKeyServesClaudeAfterASubscription(t *testing.T) {
	for _, c := range []struct {
		subs []string
		want string
	}{
		{[]string{"anthropic"}, "anthropic"},
		{[]string{"anthropic", "claude-cli"}, "claude-cli"},
		{[]string{"anthropic", "claude-subscription"}, "claude-subscription"},
	} {
		subs := map[string]chat.Provider{}
		for _, k := range c.subs {
			subs[k] = nil
		}
		got := ""
		for _, r := range defaultRouterRoutesForSubs(subs) {
			if r.Prefix == "claude-" {
				got = r.Kind
			}
		}
		assert.Equal(t, c.want, got, "enabled: %v", c.subs)
	}
}
