package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1277 (found by review, 2026-12-24): the proxy decoded a caller's
// temperature and the other sampling fields and dropped them, so the model ran
// on its own or the operator's values and nothing said so. #1041's tests set
// the fields on the client's request and never went through the proxy.
//
// End to end through each dialect and a real OpenAI-compatible client: the
// upstream gets the caller's value (0 included), and the operator's setting for
// what the caller left out.
func TestChatProxy_CallersSamplingReachesTheWire_1277(t *testing.T) {
	configured, topK := 0.7, 20
	for _, tc := range []struct {
		name, path, body string
		want             map[string]any
	}{
		{"chat completions", "/v1/chat/completions",
			`{"messages":[{"role":"user","content":"hi"}],"temperature":0,"top_p":0.5,"min_p":0.1,"repetition_penalty":1.1}`,
			map[string]any{"temperature": 0.0, "top_p": 0.5, "min_p": 0.1, "repetition_penalty": 1.1, "top_k": 20.0}},
		{"chat completions without sampling", "/v1/chat/completions",
			`{"messages":[{"role":"user","content":"hi"}]}`,
			map[string]any{"temperature": 0.7, "top_p": 0.7, "top_k": 20.0}},
		{"messages", "/v1/messages",
			`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"temperature":0.2}`,
			map[string]any{"temperature": 0.2, "top_p": 0.7, "top_k": 20.0}},
		{"responses", "/v1/responses",
			`{"model":"m","input":"hi","temperature":0.3}`,
			map[string]any{"temperature": 0.3, "top_p": 0.7, "top_k": 20.0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var upstream map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &upstream)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
			}))
			defer srv.Close()
			s := NewServer(WithChatProvider(chat.NewClient(srv.URL, "k", "m", chat.WithSampling(map[string]chat.Sampling{
				"m": {Temperature: &configured, TopP: &configured, TopK: &topK}}))))
			handler := map[string]http.HandlerFunc{"/v1/chat/completions": s.ChatCompletions,
				"/v1/messages": s.AnthropicMessages, "/v1/responses": s.OpenAIResponses}[tc.path]
			rr := httptest.NewRecorder()
			handler(rr, asModelCaller(httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))))
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			got := map[string]any{}
			for _, k := range []string{"temperature", "top_p", "top_k", "min_p", "presence_penalty", "frequency_penalty", "repetition_penalty"} {
				if v, ok := upstream[k]; ok {
					got[k] = v
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// GitHub #1277: a /v1/responses stream cut off at the output limit ended in
// response.completed, so Codex took half an answer for a finished one. OpenAI
// ends it with response.incomplete, which Codex reports as an error
// (codex-rs/codex-api/src/sse/responses.rs, read 2026-12-24).
func TestResponses_ACutOffStreamEndsIncomplete_1277(t *testing.T) {
	for finish, want := range map[string]string{"length": "incomplete", "stop": "completed"} {
		stub := &sseStub{model: "m", texts: []string{"Hal"}, resp: sseResponse("Hal", finish)}
		evs := sseNamedEvents(t, postResponses(context.Background(), t, NewServer(WithChatProvider(stub)), responsesStreamBody).Body.String())
		last := evs[len(evs)-1]
		assert.Equal(t, "response."+want, last.name)
		assert.Equal(t, last.name, last.data["type"])
		body, _ := last.data["response"].(map[string]any)
		assert.Equal(t, want, body["status"])
		out, _ := body["output"].([]any)
		require.Len(t, out, 1)
		assert.Equal(t, want, out[0].(map[string]any)["status"], "the message says so too")
		done, _ := evs[len(evs)-2].data["item"].(map[string]any)
		assert.Equal(t, want, done["status"], "and so does its own event")
	}
}
