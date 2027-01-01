package chat

// GitHub #473 (GDPR design §4.24): every LLM call names the recipient its
// prompt reached, set per sub-provider kind when it is built and carried
// through model pinning, wrappers and the router.

import (
	"context"
	"testing"
)

func TestKindRecipient473(t *testing.T) {
	cases := []struct{ kind, endpoint, region, want string }{
		{"claude-cli", "", "", "claude-cli:anthropic"},
		{"claude-subscription", "", "", "claude-subscription:anthropic"},
		{"anthropic", "https://api.anthropic.com", "", "anthropic:anthropic"},
		{"codex-cli", "", "", "codex-cli:openai"},
		{"codex-subscription", "", "", "codex-subscription:openai"},
		{"vertex", "https://europe-west4-aiplatform.googleapis.com/v1", "", "vertex:google"},
		{"ollama_cloud", "https://ollama.com", "", "ollama_cloud:ollama"},
		{"openrouter", "https://openrouter.ai/api/v1", "", "openrouter:openrouter"},
		{"bedrock", "", "eu-central-1", "bedrock:aws/eu-central-1"},
		{"http", "https://gpu.example.net/v1", "", "http:gpu.example.net"},
		{"http", "http://192.168.10.2:8080/v1", "", "http:192.168.10.2"},
		{"http", "http://127.0.0.1:8000/v1", "", "local"},
		{"http", "http://127.5.5.5:1/v1", "", "local"},
		{"http", "http://localhost:11434", "", "local"},
		{"http", "http://[::1]:8000/v1", "", "local"},
		{"http", "", "", ""},
	}
	for _, c := range cases {
		if got := KindRecipient(c.kind, c.endpoint, c.region); got != c.want {
			t.Errorf("KindRecipient(%q, %q, %q) = %q, want %q", c.kind, c.endpoint, c.region, got, c.want)
		}
	}
}

// Each leaf keeps its recipient when a model is pinned: three of them
// build their clone field by field.
func TestRecipient473_EveryLeafKeepsItsRecipientWhenPinned(t *testing.T) {
	leaves := map[string]Provider{
		"http":                NewClient("https://gpu.example.net/v1", "k", "m"),
		"claude-cli":          NewCLIClient("m"),
		"codex-cli":           NewCodexCLIClient("m"),
		"claude-subscription": NewClaudeSubscriptionClient("m"),
		"anthropic":           NewAnthropicClient("https://api.anthropic.com", "k", "m"),
		"codex-subscription":  NewCodexSubscriptionClient("m"),
		"bedrock":             &BedrockProvider{model: "m", region: "eu-central-1"},
	}
	for kind, p := range leaves {
		set := NewSubProviders()
		want := "recipient-of-" + kind
		if err := set.Add(kind, p, want); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if got := RecipientFor(p, "m"); got != want {
			t.Errorf("%s: RecipientFor = %q, want %q", kind, got, want)
		}
		o, ok := p.(ModelOverridable)
		if !ok {
			t.Fatalf("%s is not ModelOverridable", kind)
		}
		if got := RecipientFor(o.WithModel("other"), "other"); got != want {
			t.Errorf("%s: after WithModel, RecipientFor = %q, want %q", kind, got, want)
		}
	}
}

type wrap473 struct{ Provider }

func (w wrap473) Unwrap() Provider { return w.Provider }

func TestRecipient473_WrappersAndTheRouterPassItThrough(t *testing.T) {
	claude, local := NewCLIClient("claude-x"), NewClient("http://127.0.0.1:8000/v1", "", "qwen")
	set := NewSubProviders()
	if err := set.Add("claude-cli", wrap473{claude}, "claude-cli:anthropic"); err != nil {
		t.Fatal(err) // Add stamps the leaf beneath a wrapper
	}
	if err := set.Add("http", local, "local"); err != nil {
		t.Fatal(err)
	}
	if got := RecipientFor(wrap473{wrap473{claude}}, "claude-x"); got != "claude-cli:anthropic" {
		t.Errorf("through two wrappers: %q", got)
	}
	r, err := NewRouter(local, []Route{{Prefix: "claude-", Provider: claude, Name: "claude-cli"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := RecipientFor(r, "claude-x"); got != "claude-cli:anthropic" {
		t.Errorf("router, routed model: %q", got)
	}
	if got := RecipientFor(r, "unrouted"); got != "local" {
		t.Errorf("router, unmatched model takes the default's: %q", got)
	}
	if got := RecipientFor(r.WithModel("claude-x"), "claude-x"); got != "claude-cli:anthropic" {
		t.Errorf("router.WithModel: %q", got)
	}
}

type bare473 struct{ Provider }

func (bare473) Complete(context.Context, []Message) (*ChatResponse, error) { return nil, nil }

func TestRecipient473_AProviderThatNamesNoneGivesEmpty(t *testing.T) {
	if got := RecipientFor(bare473{}, "m"); got != "" {
		t.Errorf("RecipientFor(unknown) = %q, want empty", got)
	}
	if got := RecipientFor(nil, "m"); got != "" {
		t.Errorf("RecipientFor(nil) = %q, want empty", got)
	}
}

// The free-only OpenRouter guard wraps its client: Add must stamp beneath it
// and RecipientFor must reach the stamp, pinned or not.
func TestRecipient473_TheFreeOnlyGuardPassesItThrough(t *testing.T) {
	guarded := NewFreeOnlyProvider(NewClient("https://openrouter.ai/api/v1", "k", "m:free"))
	if err := NewSubProviders().Add("openrouter", guarded, "openrouter:openrouter"); err != nil {
		t.Fatal(err)
	}
	if got := RecipientFor(guarded, "m:free"); got != "openrouter:openrouter" {
		t.Errorf("free-only guard: %q", got)
	}
	if got := RecipientFor(guarded.(ModelOverridable).WithModel("x:free"), "x:free"); got != "openrouter:openrouter" {
		t.Errorf("free-only guard after WithModel: %q", got)
	}
}
