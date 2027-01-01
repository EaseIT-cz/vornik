package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

// TestInitChatRouter_OnlyOpenRouterGetsItsCacheFields (GitHub #239): the
// openrouter sub-provider sends the sticky session id and the cache marks; the
// generic http one, whose server may refuse unknown fields, sends neither.
func TestInitChatRouter_OnlyOpenRouterGetsItsCacheFields(t *testing.T) {
	for _, kind := range []string{"openrouter", "http"} {
		t.Run(kind, func(t *testing.T) {
			var body string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				body = string(raw)
				_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
			}))
			defer srv.Close()

			const model = "anthropic/claude-sonnet-5.6"
			c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
			c.Config.Chat = config.ChatConfig{
				Enabled: true, Provider: "router", Model: model,
				Router: config.ChatRouterConfig{
					Default:    kind,
					OpenRouter: config.ChatOpenRouterSubConfig{Enabled: kind == "openrouter", APIKey: "k", Endpoint: srv.URL, Model: model},
					HTTP:       config.ChatHTTPSubConfig{Enabled: kind == "http", APIKey: "k", Endpoint: srv.URL, Model: model},
				},
			}
			require.NoError(t, c.initChatRouter(c.Config.Chat))

			ctx := chat.WithRequestPromptCacheKey(context.Background(), "proj:coder")
			ctx = chat.WithRequestCacheStrategy(ctx, &chat.CacheStrategy{Mode: chat.CacheModeAuto})
			_, err := c.ChatClient.Complete(ctx, []chat.Message{{Role: "system", Content: "role"}, {Role: "user", Content: "hi"}})
			require.NoError(t, err)

			assert.Contains(t, body, `"prompt_cache_key":"proj:coder"`)
			assert.Equal(t, kind == "openrouter", strings.Contains(body, `"session_id":"proj:coder"`))
			assert.Equal(t, kind == "openrouter", strings.Contains(body, `"cache_control":{"type":"ephemeral"}`))
		})
	}
}

// TestDefaultRouterRoutesIncludeOpenRouterWhenEnabled verifies the default
// table routes ":free" models (by suffix) and "openrouter/" IDs to the
// openrouter sub-provider, and that the suffix route precedes the vendor
// "google/" route so a google/...:free ID can't be claimed by vertex.
func TestDefaultRouterRoutesIncludeOpenRouterWhenEnabled(t *testing.T) {
	subs := map[string]chat.Provider{"openrouter": nil, "vertex": nil}
	routes := defaultRouterRoutesForSubs(subs)

	var freeIdx, googleIdx = -1, -1
	var sawOpenRouterPrefix bool
	for i, r := range routes {
		if r.Suffix == ":free" && r.Kind == "openrouter" {
			freeIdx = i
		}
		if r.Prefix == "openrouter/" && r.Kind == "openrouter" {
			sawOpenRouterPrefix = true
		}
		if r.Prefix == "google/" {
			googleIdx = i
		}
	}
	require.GreaterOrEqual(t, freeIdx, 0, "default routes must include a :free suffix → openrouter route")
	assert.True(t, sawOpenRouterPrefix, "default routes must include openrouter/ → openrouter")
	require.GreaterOrEqual(t, googleIdx, 0)
	assert.Less(t, freeIdx, googleIdx, ":free suffix route must precede the google/ prefix route")
}

// TestMergeWithDefaultRoutes_SuffixDedup verifies the merge keys on the
// (prefix, suffix) pair: an operator's :free route isn't duplicated by the
// default :free route, and a legacy empty-prefix catch-all coexists with a
// suffix-only route (both have Prefix=="").
func TestMergeWithDefaultRoutes_SuffixDedup(t *testing.T) {
	user := []config.ChatRouteConfig{
		{Suffix: ":free", Kind: "openrouter"},
		{Prefix: "", Kind: "bedrock"}, // legacy catch-all, also Prefix==""
	}
	defaults := []config.ChatRouteConfig{
		{Suffix: ":free", Kind: "openrouter"}, // duplicate — must be dropped
		{Prefix: "google/", Kind: "vertex"},   // gap-fill
	}
	merged := mergeWithDefaultRoutes(user, defaults)

	freeCount := 0
	for _, r := range merged {
		if r.Suffix == ":free" {
			freeCount++
		}
	}
	assert.Equal(t, 1, freeCount, "duplicate :free suffix route must be deduped")
	// Both user routes preserved + the one non-duplicate default.
	require.Len(t, merged, 3)
	assert.Equal(t, "google/", merged[2].Prefix)
}

// TestInitChatRouter_OpenRouterRequiresAPIKey verifies the enabled
// sub-provider fails fast without an api_key.
func TestInitChatRouter_OpenRouterRequiresAPIKey(t *testing.T) {
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
	c.Config.Chat = config.ChatConfig{
		Enabled:  true,
		Provider: "router",
		Router: config.ChatRouterConfig{
			Default:    "openrouter",
			OpenRouter: config.ChatOpenRouterSubConfig{Enabled: true}, // no api_key
		},
	}
	err := c.initChatRouter(c.Config.Chat)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api_key")
}

// TestInitChatRouter_OpenRouterBuildsClient verifies a fully-configured
// openrouter sub-provider builds without error and becomes the routable
// chat client (no network call — construction only).
func TestInitChatRouter_OpenRouterBuildsClient(t *testing.T) {
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
	c.Config.Chat = config.ChatConfig{
		Enabled:  true,
		Provider: "router",
		Model:    "deepseek/deepseek-r1:free",
		Router: config.ChatRouterConfig{
			Default: "openrouter",
			OpenRouter: config.ChatOpenRouterSubConfig{
				Enabled:  true,
				APIKey:   "sk-or-test",
				Model:    "deepseek/deepseek-r1:free",
				FreeOnly: true,
				Title:    "vornik",
			},
		},
	}
	require.NoError(t, c.initChatRouter(c.Config.Chat))
	require.NotNil(t, c.ChatClient)
	assert.Equal(t, "deepseek/deepseek-r1:free", c.ChatClient.Model())
}

// TestResolveOpenRouterEndpoint verifies the baked-in default and the
// override path.
func TestResolveOpenRouterEndpoint(t *testing.T) {
	assert.Equal(t, "https://openrouter.ai/api/v1", chat.OpenRouterEndpoint(""))
	assert.Equal(t, "https://proxy.internal/v1", chat.OpenRouterEndpoint("https://proxy.internal/v1"))
}

// TestOpenRouterAttributionHeaders verifies the default identity (vornik
// by name+version, no website URL) and that operator overrides win.
func TestOpenRouterAttributionHeaders(t *testing.T) {
	def := openRouterAttributionHeaders("2026.8.4", "", "")
	assert.Equal(t, "vornik", def["X-Title"])
	assert.True(t, strings.HasPrefix(def["HTTP-Referer"], "vornik/"),
		"default referer identifies vornik by version, not a URL; got %q", def["HTTP-Referer"])
	assert.NotContains(t, def["HTTP-Referer"], "http", "default referer must not be a website URL")

	custom := openRouterAttributionHeaders("2026.8.4", "https://my.app", "MyApp")
	assert.Equal(t, "https://my.app", custom["HTTP-Referer"])
	assert.Equal(t, "MyApp", custom["X-Title"])
}
