package config

import "testing"

// GitHub #1074: the doctor names the route cap that clamps a role's output
// cap, so it must read the same value the router is built with.
func TestRouteMaxTokens_1074(t *testing.T) {
	c := ChatConfig{MaxTokens: 16384}
	c.Router.Bedrock.MaxTokens = 32768
	c.Router.Vertex.MaxTokens = 0
	for route, want := range map[string]int{
		"bedrock":             32768, // its own value wins
		"http":                16384, // inherits chat.max_tokens
		"openrouter":          16384,
		"ollama_cloud":        16384,
		"anthropic":           16384,
		"vertex":              0, // does not inherit
		"claude-subscription": 0,
		"codex-subscription":  0, // sends no cap
		"fallback":            16384,
	} {
		if got := c.RouteMaxTokens(route); got != want {
			t.Errorf("RouteMaxTokens(%q) = %d, want %d", route, got, want)
		}
	}
}
