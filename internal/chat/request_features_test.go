package chat

import (
	"testing"

	"github.com/rs/zerolog"
)

// GitHub #1351: what each provider's requests can hold, reached through the
// wrappers and the route the call takes.
func TestRequestFeatures1351_TheLeafTheCallReachesAnswers(t *testing.T) {
	client := NewClient("http://127.0.0.1:1/v1", "", "local")
	bedrock := &BedrockProvider{model: "zai.glm-5"}
	router, err := NewRouter(client, []Route{
		{Prefix: "us.anthropic.", Provider: bedrock, Name: "bedrock"},
		{Prefix: "zai.", Provider: bedrock, Name: "bedrock"},
		{Prefix: "claude-", Provider: &ClaudeSubscriptionClient{}, Name: "claude-subscription"},
		{Prefix: "gpt-", Provider: &CodexSubscriptionClient{}, Name: "codex-subscription"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := NewLoggingProvider(NewFallbackProvider(router, nil, zerolog.Nop()), zerolog.Nop())
	for model, want := range map[string]RequestFeatures{
		"local": {JSONSchema: true, Images: true},
		"us.anthropic.claude-haiku-4-5-20251001-v1:0": {JSONSchema: true, JSONSchemaWithTools: true, Images: true},
		"zai.glm-5":       {Images: true},
		"claude-opus-5-6": {JSONSchema: true, JSONSchemaWithTools: true, Images: true},
		"gpt-5.5":         {},
	} {
		if got := RequestFeaturesFor(p.(ModelOverridable).WithModel(model), model); got != want {
			t.Errorf("%s: %+v, want %+v", model, got, want)
		}
	}
	if got := RequestFeaturesFor(nil, "x"); got != (RequestFeatures{}) {
		t.Errorf("no provider: %+v", got)
	}
}
