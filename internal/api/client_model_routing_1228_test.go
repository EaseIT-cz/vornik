package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1228 (Ollama compatibility layer design, amendment 2026-12-21;
// found at production: Home Assistant picked models Vornik listed and every
// one failed on Bedrock). A client call for a listed model no route claims is
// served by the provider that lists it; the client lists can be narrowed.

// namedSub answers with its own name and the model it was pinned to, so a
// test sees which provider served a call.
type namedSub struct {
	name, model string
	models      []string
}

func (n *namedSub) reply() *chat.ChatResponse {
	return buildOllamaOKResponse(n.model, n.name+":"+n.model)
}
func (n *namedSub) Complete(context.Context, []chat.Message) (*chat.ChatResponse, error) {
	return n.reply(), nil
}
func (n *namedSub) CompleteWithTools(context.Context, []chat.Message, []chat.Tool) (*chat.ChatResponse, error) {
	return n.reply(), nil
}
func (n *namedSub) CompleteWithToolsStream(_ context.Context, _ []chat.Message, _ []chat.Tool, on chat.StreamCallback) (*chat.ChatResponse, error) {
	if on != nil {
		on(n.name + ":" + n.model)
	}
	return n.reply(), nil
}
func (n *namedSub) Model() string            { return n.model }
func (n *namedSub) SetMetrics(*chat.Metrics) {}
func (n *namedSub) WithModel(m string) chat.Provider {
	c := *n
	c.model = m
	return &c
}
func (n *namedSub) ListModels(context.Context) ([]chat.ModelInfo, error) {
	out := make([]chat.ModelInfo, len(n.models))
	for i, id := range n.models {
		out[i] = chat.ModelInfo{ID: id}
	}
	return out, nil
}

// server1228: bedrock is the fallback; ollama_cloud routes glm-; http has no
// route. Optionally narrowed to some providers.
func server1228(t *testing.T, narrow ...string) *Server {
	t.Helper()
	bedrock := &namedSub{name: "bedrock", models: []string{"zai.glm-5"}}
	oc := &namedSub{name: "ollama_cloud", models: []string{"glm-5.3", "mimo-v2.6-flash"}}
	httpS := &namedSub{name: "http", models: []string{"qwen4"}}
	r, err := chat.NewRouter(bedrock, []chat.Route{{Prefix: "glm-", Provider: oc, Name: "ollama_cloud"}},
		chat.WithRouterFallbackName("bedrock"),
		chat.WithRouterSubs(map[string]chat.Provider{"bedrock": bedrock, "ollama_cloud": oc, "http": httpS}),
		chat.WithRouterServing(map[string]chat.Provider{"http": httpS}),
	)
	require.NoError(t, err)
	return NewServer(WithChatProvider(r), WithClientListProviders(narrow))
}

func ollamaChatAs(t *testing.T, s *Server, model string) string {
	t.Helper()
	body := bytes.NewBufferString(`{"model":"` + model + `","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	rr := httptest.NewRecorder()
	s.OllamaChat(rr, asModelCaller(httptest.NewRequest(http.MethodPost, "/api/chat", body)))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var resp ollamaChatResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	return resp.Message.Content
}

func TestClientRouting1228_OllamaChatServesAListedModelFromItsProvider(t *testing.T) {
	s := server1228(t)
	assert.Equal(t, "ollama_cloud:mimo-v2.6-flash", ollamaChatAs(t, s, "mimo-v2.6-flash"))
	assert.Equal(t, "http:qwen4", ollamaChatAs(t, s, "qwen4"))
	assert.Equal(t, "ollama_cloud:glm-5.3", ollamaChatAs(t, s, "glm-5.3"), "an explicit route still wins")
	assert.Equal(t, "bedrock:nowhere-1", ollamaChatAs(t, s, "nowhere-1"), "an unlisted model keeps today's path")

	body := bytes.NewBufferString(`{"model":"qwen4","stream":false,"prompt":"hi"}`)
	rr := httptest.NewRecorder()
	s.OllamaGenerate(rr, asModelCaller(httptest.NewRequest(http.MethodPost, "/api/generate", body)))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Contains(t, rr.Body.String(), "http:qwen4")
}

func chatCompletionsAs(t *testing.T, s *Server, model string, key *persistence.APIKey) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
	if key != nil {
		req = req.WithContext(context.WithValue(req.Context(), identityKey, &auth.Identity{Extra: map[string]any{auth.ExtraDBKeyRow: key}}))
	}
	rec := httptest.NewRecorder()
	s.ChatCompletions(rec, asModelCaller(req))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

func TestClientRouting1228_OpenAIProxyForAClientNotForAnAgent(t *testing.T) {
	s := server1228(t)
	assert.Contains(t, chatCompletionsAs(t, s, "mimo-v2.6-flash", &persistence.APIKey{ID: "k1", Name: "open-webui"}), "ollama_cloud:mimo-v2.6-flash")
	// An agent's key: routing exactly as before (review 310a B3).
	s.projectRegistry = registryOfModel1756("p1", "mimo-v2.6-flash")
	agent := &persistence.APIKey{ID: "k2", ProjectID: "p1", Name: "agent:task_20261221000000_abcdef0123456789"}
	require.True(t, isAgentKeyRow(agent), "the fixture is not an agent key")
	assert.Contains(t, chatCompletionsAs(t, s, "mimo-v2.6-flash", agent), "bedrock:mimo-v2.6-flash")
}

func tagNames(t *testing.T, s *Server) []string {
	t.Helper()
	rr := httptest.NewRecorder()
	s.OllamaTags(rr, httptest.NewRequest(http.MethodGet, "/api/tags", nil))
	var resp ollamaTagsResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	var out []string
	for _, m := range resp.Models {
		out = append(out, m.Name)
	}
	return out
}

func listIDs(t *testing.T, h http.HandlerFunc, path string) string {
	t.Helper()
	rr := httptest.NewRecorder()
	h(rr, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	return rr.Body.String()
}

func TestClientRouting1228_TheClientListsCanBeNarrowed(t *testing.T) {
	s := server1228(t, "ollama_cloud")
	assert.ElementsMatch(t, []string{"glm-5.3", "mimo-v2.6-flash"}, tagNames(t, s))
	v1 := listIDs(t, s.ListClientModels, "/v1/models")
	assert.Contains(t, v1, "mimo-v2.6-flash")
	assert.NotContains(t, v1, "qwen4")
	assert.NotContains(t, v1, "zai.glm-5")
	console := listIDs(t, s.ListModels, "/api/v1/models")
	assert.Contains(t, console, "qwen4", "the console's list was narrowed")
	assert.Contains(t, console, "zai.glm-5")
	// Narrowed out of the list, still served by name.
	assert.Equal(t, "http:qwen4", ollamaChatAs(t, s, "qwen4"))

	assert.Len(t, tagNames(t, server1228(t)), 4, "with no filter every provider lists")
}
