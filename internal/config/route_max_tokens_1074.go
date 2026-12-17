package config

// RouteMaxTokens is the output cap the chat router's sub-provider for route
// is built with (initChatRouter, internal/service/container_chat.go, which
// calls it): the route's own chat.router.<route>.max_tokens, else
// chat.max_tokens for the http, openrouter, ollama_cloud and bedrock routes.
// Vertex and the Claude subscription use their own value only; the other
// sub-providers (codex-subscription and the CLI routes) send no cap, 0. The
// fallback route is the chat provider, built with chat.max_tokens. 0 means no
// cap. The doctor's role_output_cap check reads it too, so the check and the
// router cannot disagree (GitHub #1074).
func (c ChatConfig) RouteMaxTokens(route string) int {
	r := c.Router
	inherit := func(own int) int {
		if own == 0 {
			return c.MaxTokens
		}
		return own
	}
	switch route {
	case "http":
		return inherit(r.HTTP.MaxTokens)
	case "openrouter":
		return inherit(r.OpenRouter.MaxTokens)
	case "ollama_cloud":
		return inherit(r.OllamaCloud.MaxTokens)
	case "bedrock":
		return inherit(r.Bedrock.MaxTokens)
	case "vertex":
		return r.Vertex.MaxTokens
	case "claude-subscription":
		return r.ClaudeSubscription.MaxTokens
	case "fallback":
		return c.MaxTokens
	default:
		return 0
	}
}
