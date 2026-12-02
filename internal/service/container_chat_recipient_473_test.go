package service

// Code review ef7c F2 (GDPR design §4.24, GitHub #473): a deployment whose
// chat.provider is not "router" builds its client directly, never through
// SubProviders.Add, so it must stamp the recipient itself, through the
// decorating wrappers too. Found at: review (a user would observe empty
// recipients in every report on such a deployment).

import (
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

func TestChatRecipient473_EveryNonRouterProviderNamesItsRecipient(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.ChatConfig
		init func(*Container, config.ChatConfig) error
		want string
	}{
		{"http", config.ChatConfig{Provider: "http", Endpoint: "https://gpu.example.net/v1", APIKey: "k", Model: "m", Timeout: "10s"}, (*Container).initChatHTTP, "http:gpu.example.net"},
		{"http loopback", config.ChatConfig{Provider: "http", Endpoint: "http://127.0.0.1:8000/v1", APIKey: "k", Model: "m", Timeout: "10s"}, (*Container).initChatHTTP, "local"},
		{"claude-cli", config.ChatConfig{Provider: "claude-cli", Model: "m", Timeout: "10s"}, (*Container).initChatClaudeCLI, "claude-cli:anthropic"},
		{"codex-cli", config.ChatConfig{Provider: "codex-cli", Model: "m", Timeout: "10s"}, (*Container).initChatCodexCLI, "codex-cli:openai"},
	}
	for _, tc := range cases {
		c := &Container{Logger: zerolog.Nop()}
		if err := tc.init(c, tc.cfg); err != nil {
			t.Fatalf("%s: init: %v", tc.name, err)
		}
		if got := chat.RecipientFor(c.ChatClient, tc.cfg.Model); got != tc.want {
			t.Errorf("%s: RecipientFor = %q, want %q", tc.name, got, tc.want)
		}
	}
}
