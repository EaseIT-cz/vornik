package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

// server819 is an OpenAI-compatible server that records what it was sent. Like
// llama.cpp it answers any model name with its own (measured 2026-12-23).
type server819 struct {
	*httptest.Server
	mu     sync.Mutex
	auth   []string
	bodies []map[string]any
	status int           // 0 = 200
	hold   chan struct{} // when set, a call waits for it
	in     chan struct{} // receives one value per call that arrived
}

func newServer819(t *testing.T, status int) *server819 {
	s := &server819{status: status, in: make(chan struct{}, 64)}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		s.mu.Lock()
		s.auth = append(s.auth, strings.Join(r.Header.Values("Authorization"), ","))
		s.bodies = append(s.bodies, body)
		s.mu.Unlock()
		s.in <- struct{}{}
		if s.hold != nil {
			<-s.hold
		}
		if s.status != 0 {
			w.WriteHeader(s.status)
			return
		}
		if body["stream"] == true {
			_, _ = io.WriteString(w, "data: {\"model\":\"loaded\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"model":"loaded","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":80}}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server819) calls() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.bodies) }

func (s *server819) last(t *testing.T) (auth string, body map[string]any) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.bodies, "the server got no request")
	return s.auth[len(s.auth)-1], s.bodies[len(s.bodies)-1]
}

func container819(t *testing.T, cfg config.ChatConfig) *Container {
	t.Helper()
	cfg.Enabled, cfg.Provider = true, "router"
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{}}
	c.Config.Chat = cfg
	require.NoError(t, c.initChatRouter(cfg))
	return c
}

func call819(c *Container, model string) (*chat.ChatResponse, error) {
	p := c.ChatClient
	if model != "" {
		p = p.(chat.ModelOverridable).WithModel(model)
	}
	return p.CompleteWithTools(context.Background(), []chat.Message{{Role: "user", Content: "hi"}},
		[]chat.Tool{{Type: "function", Function: chat.ToolFunction{Name: "f"}}})
}

// The acceptance of GitHub #819 and the key half of #620: two named endpoints
// and the http slot in one daemon, each reached by its own models, each with
// its own key. The keyless one is sent no Authorization header although
// chat.api_key and the http key are both set.
func TestNamedEndpoints_EachModelReachesItsOwnServerWithItsOwnKey(t *testing.T) {
	slot, local, hosted := newServer819(t, 0), newServer819(t, 0), newServer819(t, 0)
	c := container819(t, config.ChatConfig{
		APIKey: "main-key", MaxTokens: 700,
		Router: config.ChatRouterConfig{
			Default: "http",
			HTTP:    config.ChatHTTPSubConfig{Enabled: true, Endpoint: slot.URL, APIKey: "slot-key", Model: "m"},
			Endpoints: map[string]config.ChatEndpointConfig{
				"local":  {Endpoint: local.URL + "/v1"},
				"hosted": {Endpoint: hosted.URL + "/v1", APIKey: "hosted-key", MaxTokens: 50},
			},
			Routes: []config.ChatRouteConfig{
				{Prefix: "glimmer-", Kind: "http:local"},
				{Prefix: "deepseek-", Kind: "http:hosted"},
				{Prefix: "gemma4", Kind: "http"},
			},
		},
	})
	for _, tc := range []struct {
		model, auth string
		srv         *server819
		cap         float64
	}{
		{"glimmer-1.5-30b", "", local, 700}, // inherits chat.max_tokens
		{"deepseek-v4", "Bearer hosted-key", hosted, 50},
		{"gemma4-e4b", "Bearer slot-key", slot, 700},
	} {
		before := slot.calls() + local.calls() + hosted.calls()
		resp, err := call819(c, tc.model)
		require.NoError(t, err)
		require.Len(t, resp.Choices[0].Message.ToolCalls, 1)
		auth, body := tc.srv.last(t)
		assert.Equal(t, tc.auth, auth, tc.model)
		assert.Equal(t, tc.model, body["model"])
		assert.Equal(t, tc.cap, body["max_tokens"], tc.model)
		assert.Equal(t, before+1, slot.calls()+local.calls()+hosted.calls(), "one call, one server")
		// Cached input is counted apart, so it is not billed as fresh (#1237).
		assert.Equal(t, 20, resp.Usage.PromptTokens)
		assert.Equal(t, 80, resp.Usage.CacheReadTokens)
		assert.Nil(t, resp.Usage.ProviderCostUSD)
	}
}

// The http slot keeps its own fallback to chat.api_key.
func TestNamedEndpoints_HTTPSlotUnchanged(t *testing.T) {
	slot := newServer819(t, 0)
	c := container819(t, config.ChatConfig{APIKey: "main-key", Router: config.ChatRouterConfig{
		HTTP: config.ChatHTTPSubConfig{Enabled: true, Endpoint: slot.URL, Model: "m"},
	}})
	_, err := call819(c, "")
	require.NoError(t, err)
	auth, _ := slot.last(t)
	assert.Equal(t, "Bearer main-key", auth)
}

// A failing local endpoint never sends the call to the paid provider, whether
// a route or router.default names it; model_fallbacks is the one thing that does.
func TestNamedEndpoints_AFailureStaysUnlessModelFallbacksSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name, deflt string
		fallbacks   map[string]string
		wantPaid    int
	}{
		{"routed", "http", nil, 0},
		{"default", "http:local", nil, 0},
		{"with a twin", "http", map[string]string{"glimmer-1.5-30b": "paid-1"}, 1},
		{"a twin for another model", "http", map[string]string{"gemma4": "paid-1"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, paid := newServer819(t, 500), newServer819(t, 0)
			c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
				Default: tc.deflt, ModelFallbacks: tc.fallbacks,
				HTTP:      config.ChatHTTPSubConfig{Enabled: true, Endpoint: paid.URL, APIKey: "paid-key", Model: "paid-1"},
				Endpoints: map[string]config.ChatEndpointConfig{"local": {Endpoint: local.URL}},
				Routes:    []config.ChatRouteConfig{{Prefix: "paid-", Kind: "http"}, {Prefix: "glimmer-", Kind: "http:local"}},
			}})
			// Enough calls to open the circuit: an open one must not move either.
			for i := 0; i < 8; i++ {
				_, err := call819(c, "glimmer-1.5-30b")
				assert.Equal(t, tc.wantPaid == 0, err != nil, "call %d: %v", i, err)
			}
			assert.Equal(t, tc.wantPaid*8, paid.calls())
			assert.Positive(t, local.calls())
			assert.Less(t, local.calls(), 8, "the circuit never opened")
		})
	}
}

// strip_prefix changes the request body and nothing else: the name in the
// role stays the key of model_fallbacks and of the breaker.
func TestNamedEndpoints_StripPrefixOnTheWireOnly(t *testing.T) {
	for _, deflt := range []string{"http", "http:gpu-box"} {
		t.Run("default "+deflt, func(t *testing.T) {
			box, other := newServer819(t, 0), newServer819(t, 0)
			c := container819(t, config.ChatConfig{Model: "gpu-box/qwen", Router: config.ChatRouterConfig{
				Default:   deflt,
				HTTP:      config.ChatHTTPSubConfig{Enabled: true, Endpoint: other.URL, APIKey: "k", Model: "m"},
				Endpoints: map[string]config.ChatEndpointConfig{"gpu-box": {Endpoint: box.URL}},
				Routes: []config.ChatRouteConfig{
					{Prefix: "gpu-box/", Kind: "http:gpu-box", StripPrefix: true},
					{Prefix: "qwen", Kind: "http:gpu-box"},
				},
			}})
			for model, want := range map[string]string{
				"":             "qwen", // chat.model, a no-model call
				"gpu-box/qwen": "qwen",
				"qwen":         "qwen",
				"gpu-box/":     "gpu-box/", // nothing left to send: the full name
			} {
				_, err := call819(c, model)
				require.NoError(t, err)
				_, body := box.last(t)
				assert.Equal(t, want, body["model"], "model %q", model)
			}
			pinned := c.ChatClient.(chat.ModelOverridable).WithModel("gpu-box/qwen")
			assert.Equal(t, "gpu-box/qwen", pinned.Model())
			_, err := pinned.CompleteWithToolsStream(context.Background(), []chat.Message{{Role: "user", Content: "hi"}}, nil, nil)
			require.NoError(t, err)
			_, body := box.last(t)
			assert.Equal(t, "qwen", body["model"], "streamed")
			assert.Zero(t, other.calls())

			for _, s := range c.chatRouter.ModelHealthSnapshot() {
				assert.Equal(t, "http:gpu-box", s.Route, "one breaker name on every path (model %s)", s.Model)
			}
		})
	}
	t.Run("the fallback map keeps the full name", func(t *testing.T) {
		box, paid := newServer819(t, 500), newServer819(t, 0)
		c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
			Default: "http", ModelFallbacks: map[string]string{"gpu-box/qwen": "paid-1"},
			HTTP:      config.ChatHTTPSubConfig{Enabled: true, Endpoint: paid.URL, APIKey: "k", Model: "m"},
			Endpoints: map[string]config.ChatEndpointConfig{"gpu-box": {Endpoint: box.URL}},
			Routes:    []config.ChatRouteConfig{{Prefix: "gpu-box/", Kind: "http:gpu-box", StripPrefix: true}},
		}})
		_, err := call819(c, "gpu-box/qwen")
		require.NoError(t, err)
		assert.Equal(t, 1, paid.calls())
	})
}

// An endpoint that is router.default gets an unrouted model's name, as http does.
func TestNamedEndpoints_DefaultGetsTheUnroutedModelsName(t *testing.T) {
	box := newServer819(t, 0)
	c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
		Default:   "http:box",
		Endpoints: map[string]config.ChatEndpointConfig{"box": {Endpoint: box.URL, Model: "own-default"}},
	}})
	for model, want := range map[string]string{"anything": "anything", "": "own-default"} {
		_, err := call819(c, model)
		require.NoError(t, err)
		_, body := box.last(t)
		assert.Equal(t, want, body["model"])
	}
}

// One endpoint has one queue, shared by its routes and its default calls, and
// a full one does not hold another endpoint's calls.
func TestNamedEndpoints_QueuePerEndpoint(t *testing.T) {
	slow, fast := newServer819(t, 0), newServer819(t, 0)
	slow.hold = make(chan struct{})
	cfg := config.ChatConfig{Router: config.ChatRouterConfig{
		Default: "http:slow",
		Endpoints: map[string]config.ChatEndpointConfig{
			"slow": {Endpoint: slow.URL, Model: "s", QueueDepth: 1, QueueTimeoutMs: 40},
			"fast": {Endpoint: fast.URL, QueueDepth: 1, QueueTimeoutMs: 40},
		},
		Routes: []config.ChatRouteConfig{
			{Prefix: "a-", Kind: "http:slow"}, {Prefix: "b-", Kind: "http:slow"}, {Prefix: "f-", Kind: "http:fast"},
		},
	}}
	c := container819(t, cfg)
	first := make(chan error, 1)
	go func() { _, err := call819(c, "a-1"); first <- err }()
	<-slow.in // the only slot is taken

	for _, model := range []string{"b-1", "unrouted", ""} {
		_, err := call819(c, model)
		var full *chat.RouteOverflowError
		require.ErrorAs(t, err, &full, "model %q must wait for the same queue", model)
		assert.Equal(t, "http:slow", full.Route)
	}
	_, err := call819(c, "f-1")
	assert.NoError(t, err, "the fast endpoint is not held")
	close(slow.hold)
	require.NoError(t, <-first)

	cfg.Provider = "router"
	_, wait := chatCallCeilingInputs(cfg)
	assert.Equal(t, 40*time.Millisecond, wait, "the per-call ceiling counts an endpoint's queue wait")
}

// One endpoint's open circuit does not refuse the other's calls to the same model.
func TestNamedEndpoints_CircuitPerEndpoint(t *testing.T) {
	bad, good := newServer819(t, 500), newServer819(t, 0)
	c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
		Default:   "http:good",
		Endpoints: map[string]config.ChatEndpointConfig{"bad": {Endpoint: bad.URL}, "good": {Endpoint: good.URL}},
		Routes: []config.ChatRouteConfig{
			{Prefix: "bad/", Kind: "http:bad"}, {Prefix: "good/", Kind: "http:good"},
		},
	}})
	for i := 0; i < 8; i++ {
		_, _ = call819(c, "bad/m")
	}
	_, err := call819(c, "bad/m")
	var open *chat.ModelUnhealthyError
	require.ErrorAs(t, err, &open)
	assert.Equal(t, "http:bad", open.Route)
	_, err = call819(c, "good/m")
	assert.NoError(t, err)
}

// The router never picks a named endpoint by itself.
func TestNamedEndpoints_NeverAnImplicitDefault(t *testing.T) {
	cfg := config.ChatConfig{Enabled: true, Provider: "router", Router: config.ChatRouterConfig{
		Endpoints: map[string]config.ChatEndpointConfig{"box": {Endpoint: "http://127.0.0.1:1/v1"}},
	}}
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{Chat: cfg}}
	err := c.initChatRouter(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "set chat.router.default")
}

// Beside an ordinary provider and with router.default empty, the ordinary one
// is picked.
func TestNamedEndpoints_AnOrdinaryProviderIsTheImplicitDefault(t *testing.T) {
	box, slot := newServer819(t, 0), newServer819(t, 0)
	c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
		HTTP:      config.ChatHTTPSubConfig{Enabled: true, Endpoint: slot.URL, APIKey: "k", Model: "m"},
		Endpoints: map[string]config.ChatEndpointConfig{"a-box": {Endpoint: box.URL, Model: "b"}},
		Routes:    []config.ChatRouteConfig{{Prefix: "box/", Kind: "http:a-box"}},
	}})
	for _, model := range []string{"", "unrouted"} {
		_, err := call819(c, model)
		require.NoError(t, err)
	}
	assert.Equal(t, 2, slot.calls())
	assert.Zero(t, box.calls())
	_, err := call819(c, "box/m") // the endpoint is there, by its route only
	require.NoError(t, err)
	assert.Equal(t, 1, box.calls())
}

// Without strip_prefix the server gets the full name.
func TestNamedEndpoints_NoStripSendsTheFullName(t *testing.T) {
	box, other := newServer819(t, 0), newServer819(t, 0)
	c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
		Default:   "http",
		HTTP:      config.ChatHTTPSubConfig{Enabled: true, Endpoint: other.URL, APIKey: "k", Model: "m"},
		Endpoints: map[string]config.ChatEndpointConfig{"box": {Endpoint: box.URL}},
		Routes:    []config.ChatRouteConfig{{Prefix: "box/", Kind: "http:box"}},
	}})
	for _, model := range []string{"box/qwen", "box/"} {
		_, err := call819(c, model)
		require.NoError(t, err)
		_, body := box.last(t)
		assert.Equal(t, model, body["model"])
	}
}

// Stripping changes no key: model_limits (reasoning and sampling), the breaker
// and the call log use the name the role was given, and an entry for the
// stripped name is not used.
func TestNamedEndpoints_SettingsBreakerAndLogsUseTheFullName(t *testing.T) {
	good, bad := newServer819(t, 0), newServer819(t, 500)
	full, bare := 0.25, 0.75
	cfg := config.ChatConfig{Enabled: true, Provider: "router", Router: config.ChatRouterConfig{
		Default:   "http:good",
		Endpoints: map[string]config.ChatEndpointConfig{"good": {Endpoint: good.URL}, "bad": {Endpoint: bad.URL}},
		Routes: []config.ChatRouteConfig{
			{Prefix: "good/", Kind: "http:good", StripPrefix: true},
			{Prefix: "bad/", Kind: "http:bad", StripPrefix: true},
		},
	}}
	c := &Container{Logger: zerolog.Nop(), Config: &config.Config{Chat: cfg}}
	c.Config.Runtime.AgentLLM.ModelLimits = map[string]config.ModelLimitConfig{
		"good/qwen": {Reasoning: "high", Sampling: config.SamplingConfig{Temperature: &full}},
		"qwen":      {Reasoning: "low", Sampling: config.SamplingConfig{Temperature: &bare}},
	}
	require.NoError(t, c.initChatRouter(cfg))
	var log strings.Builder
	c.ChatClient = chat.NewLoggingProvider(c.ChatClient, zerolog.New(&log))

	_, err := call819(c, "good/qwen")
	require.NoError(t, err)
	_, body := good.last(t)
	assert.Equal(t, "qwen", body["model"])
	assert.Equal(t, "high", body["reasoning_effort"])
	assert.Equal(t, full, body["temperature"])
	assert.Contains(t, log.String(), `"model":"good/qwen"`)
	assert.NotContains(t, log.String(), `"model":"qwen"`)

	for i := 0; i < 8; i++ {
		_, err = call819(c, "bad/qwen")
	}
	var open *chat.ModelUnhealthyError
	require.ErrorAs(t, err, &open)
	assert.Equal(t, "bad/qwen", open.Model)
	assert.Equal(t, "http:bad", open.Route)
}

// The agent model catalogue judges each endpoint by its own host.
func TestNamedEndpoints_LocalOrRemotePerEndpoint(t *testing.T) {
	c := container819(t, config.ChatConfig{Endpoint: "https://main.example.com/v1", Router: config.ChatRouterConfig{
		Default: "http:hosted",
		Endpoints: map[string]config.ChatEndpointConfig{
			"box": {Endpoint: "http://10.1.2.3:8080/v1"}, "hosted": {Endpoint: "https://api.example.com/v1"},
		},
		Routes: []config.ChatRouteConfig{{Prefix: "box/", Kind: "http:box", StripPrefix: true}},
	}})
	for model, want := range map[string]agentadmin.Destination{
		"box/m": {SubProvider: "http:box", Host: "10.1.2.3", Local: true},
		"other": {SubProvider: "http:hosted", Host: "api.example.com"},
	} {
		rt, ok := c.modelRoute(model)
		got, why := agentadmin.DestinationOf(rt, ok)
		assert.Empty(t, why)
		assert.Equal(t, want, got, model)
	}
	got := chat.RecipientFor(c.ChatClient, "box/m")
	assert.Equal(t, "http:10.1.2.3", got, "a private address keeps its price notional (#1240)")
}

// GitHub #819, code review B1: whatever name the server answers with ("loaded"
// here), the reply carries the endpoint that got the prompt, through every
// wrapper the daemon puts around it.
func TestNamedEndpoints_TheReplyNamesItsRecipient(t *testing.T) {
	paid, local := newServer819(t, 0), newServer819(t, 0)
	c := container819(t, config.ChatConfig{Router: config.ChatRouterConfig{
		Default:    "openrouter",
		OpenRouter: config.ChatOpenRouterSubConfig{Enabled: true, APIKey: "k", Endpoint: paid.URL, Model: "m"},
		Endpoints:  map[string]config.ChatEndpointConfig{"gpu-box": {Endpoint: local.URL, QueueDepth: 1}},
		Routes:     []config.ChatRouteConfig{{Prefix: "gpu-box/", Kind: "http:gpu-box", StripPrefix: true}},
	}})
	for model, want := range map[string]string{"gpu-box/qwen": "local", "other": "openrouter:openrouter"} {
		resp, err := call819(c, model)
		require.NoError(t, err)
		assert.Equal(t, want, resp.Recipient, model)
	}
}

// Code review N3 and N4: the first matching prefix wins, so a route behind a
// shorter one is never used. The start says so and names both.
func TestNamedEndpoints_WarnsOfAShadowedRoute(t *testing.T) {
	srv := newServer819(t, 0)
	routes := func(rs ...config.ChatRouteConfig) string {
		var log strings.Builder
		cfg := config.ChatConfig{Enabled: true, Provider: "router", Router: config.ChatRouterConfig{
			HTTP:      config.ChatHTTPSubConfig{Enabled: true, Endpoint: srv.URL, APIKey: "k", Model: "m"},
			Endpoints: map[string]config.ChatEndpointConfig{"gpu-box": {Endpoint: srv.URL}},
			Routes:    rs,
		}}
		c := &Container{Logger: zerolog.New(&log), Config: &config.Config{Chat: cfg}}
		require.NoError(t, c.initChatRouter(cfg))
		return log.String()
	}
	const warning = "never used"
	shadowed := routes(config.ChatRouteConfig{Prefix: "qwen", Kind: "http"}, config.ChatRouteConfig{Prefix: "qwen4-", Kind: "http:gpu-box"})
	assert.Contains(t, shadowed, warning)
	assert.Contains(t, shadowed, `"route_prefix":"qwen4-"`)
	assert.Contains(t, shadowed, `"earlier_prefix":"qwen"`)
	assert.Contains(t, routes(config.ChatRouteConfig{Kind: "http"}, config.ChatRouteConfig{Prefix: "q", Kind: "http:gpu-box"}), warning)
	for _, fine := range [][]config.ChatRouteConfig{
		{{Prefix: "qwen4-", Kind: "http:gpu-box"}, {Prefix: "qwen", Kind: "http"}},
		{{Suffix: ":free", Kind: "http"}, {Prefix: "qwen", Kind: "http:gpu-box"}},
		{{Prefix: "qwen", Kind: "bedrock"}, {Prefix: "qwen4-", Kind: "http:gpu-box"}}, // the first is not enabled, so it is dropped
		{{Prefix: "qwen", Kind: "http"}, {Suffix: ":box", Kind: "http:gpu-box"}},
	} {
		assert.NotContains(t, routes(fine...), warning, "%+v", fine)
	}
}
