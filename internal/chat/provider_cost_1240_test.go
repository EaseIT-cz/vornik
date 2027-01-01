package chat

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1240: the cost a provider reports reaches ProviderCostUSD, and only a
// cost it reports does. The first two payloads are OpenRouter's documented
// examples (OpenAPI ChatUsage and the usage accounting page, read 2026-12-23);
// documented, not observed.
func TestProviderCost1240_OpenRouterUsage(t *testing.T) {
	cost := func(v float64) *float64 { return &v }
	cases := []struct {
		name, usage string
		want        *float64
	}{
		{"documented reply", `{"completion_tokens":15,"completion_tokens_details":{"reasoning_tokens":5},"cost":0.0012,"cost_details":{"upstream_inference_completions_cost":0.0004,"upstream_inference_cost":null,"upstream_inference_prompt_cost":0.0008},"is_byok":false,"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":2},"total_tokens":25}`, cost(0.0012)},
		{"documented reply that does not say whose key paid", `{"completion_tokens":2,"cost":0.95,"cost_details":{"upstream_inference_cost":19},"prompt_tokens":194,"total_tokens":196}`, nil},
		{"own key: the fee plus the vendor's charge", `{"prompt_tokens":10,"completion_tokens":2,"cost":0.95,"is_byok":true,"cost_details":{"upstream_inference_cost":19}}`, cost(19.95)},
		{"own key inside the free allowance", `{"prompt_tokens":10,"completion_tokens":2,"cost":0,"is_byok":true,"cost_details":{"upstream_inference_cost":0.5}}`, cost(0.5)},
		{"own key, the vendor's charge not given", `{"prompt_tokens":10,"completion_tokens":2,"cost":0.95,"is_byok":true}`, nil},
		{"free model", `{"prompt_tokens":10,"completion_tokens":2,"cost":0,"is_byok":false}`, cost(0)},
		{"no cost", `{"prompt_tokens":10,"completion_tokens":2}`, nil},
		{"null cost", `{"prompt_tokens":10,"completion_tokens":2,"cost":null}`, nil},
		{"negative cost", `{"prompt_tokens":10,"completion_tokens":2,"cost":-1}`, nil},
		{"cost is not a number", `{"prompt_tokens":10,"completion_tokens":2,"cost":{"total_cost":0.5}}`, nil},
	}
	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				resp := costReply1240(t, tc.usage, stream, WithOpenRouterCaching())
				require.Equal(t, 2, min(resp.Usage.CompletionTokens, 2), "the reply itself is read")
				require.Equal(t, tc.want, resp.Usage.ProviderCostUSD)
			})
		}
	}
}

// On a server that is not OpenRouter the unit of `cost` is unknown, and the
// vornik field is not taken from the wire.
func TestProviderCost1240_OtherServersAreNotRead(t *testing.T) {
	usage := `{"prompt_tokens":10,"completion_tokens":2,"cost":0,"provider_cost_usd":0}`
	for _, stream := range []bool{false, true} {
		require.Nil(t, costReply1240(t, usage, stream).Usage.ProviderCostUSD, "stream=%v", stream)
	}
}

func TestProviderCost1240_OpenRouterHost(t *testing.T) {
	for host, want := range map[string]bool{
		"openrouter.ai": true, "eu.openrouter.ai": true, "OpenRouter.ai": true,
		"notopenrouter.ai": false, "openrouter.ai.example.com": false, "": false,
	} {
		require.Equal(t, want, isOpenRouterHost(host), host)
	}
}

func costReply1240(t *testing.T, usage string, stream bool, opts ...ClientOption) *ChatResponse {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"id\":\"1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"id\":\"1\",\"choices\":[],\"usage\":%s}\n\ndata: [DONE]\n\n", usage)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"1","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":%s}`, usage)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", "m", opts...)
	msgs := []Message{{Role: "user", Content: "hi"}}
	var resp *ChatResponse
	var err error
	if stream {
		resp, err = c.CompleteWithToolsStream(context.Background(), msgs, nil, nil)
	} else {
		resp, err = c.CompleteWithTools(context.Background(), msgs, nil)
	}
	require.NoError(t, err)
	return resp
}
