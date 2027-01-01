package config

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func routerConfig819(t *testing.T, router string) *Config {
	t.Helper()
	cfg := DefaultConfig()
	if err := yaml.Unmarshal([]byte("chat:\n  router:\n"+router), cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// GitHub #819: what the operator writes for a named endpoint is what is read,
// a placeholder in its key included.
func TestChatEndpoints_ParseAndExpand819(t *testing.T) {
	cfg := routerConfig819(t, `    endpoints:
      gpu-box: {endpoint: "http://192.0.2.10:8080/v1", model: m, max_tokens: 9, queue_depth: 2, queue_timeout_ms: 30}
      hosted: {endpoint: "https://api.example.com/v1", api_key: "${HOSTED_KEY_819}"}
    routes:
      - {prefix: "gpu-box/", kind: "http:gpu-box", strip_prefix: true}
`)
	if err := cfg.validateChatEndpoints(); err != nil {
		t.Fatal(err)
	}
	expandValue(reflect.ValueOf(cfg), func(n string) string { return map[string]string{"HOSTED_KEY_819": "k-819"}[n] })
	want := ChatEndpointConfig{Endpoint: "http://192.0.2.10:8080/v1", Model: "m", MaxTokens: 9, QueueDepth: 2, QueueTimeoutMs: 30}
	if got := cfg.Chat.Router.Endpoints["gpu-box"]; got != want {
		t.Errorf("gpu-box = %+v, want %+v", got, want)
	}
	if got := cfg.Chat.Router.Endpoints["hosted"].APIKey; got != "k-819" {
		t.Errorf("the key's placeholder expanded to %q", got)
	}
	if !cfg.Chat.Router.Routes[0].StripPrefix {
		t.Error("strip_prefix was not read")
	}
}

// Every refusal of the design's §2.2 names the endpoint or the route. A route
// to an unknown endpoint must stop the start: dropped, its models would go to
// router.default, which can be a paid provider.
func TestChatEndpoints_Refusals819(t *testing.T) {
	const ok = "    endpoints:\n      gpu-box: {endpoint: \"http://192.0.2.10:8080/v1\"}\n"
	for name, tc := range map[string]struct{ router, want string }{
		"route to an unknown endpoint":   {ok + "    routes: [{prefix: g, kind: \"http:gpubox\"}]\n", `chat.router.routes[0]: kind "http:gpubox" names no entry of chat.router.endpoints (configured: gpu-box)`},
		"default is an unknown endpoint": {ok + "    default: \"http:gpubox\"\n", `chat.router.default: kind "http:gpubox"`},
		"listed unknown endpoint":        {ok + "    client_list_providers: [\"http:gpubox\"]\n", `chat.router.client_list_providers: kind "http:gpubox"`},
		"no endpoint URL":                {"    endpoints: {gpu-box: {model: m}}\n", "chat.router.endpoints.gpu-box: endpoint"},
		"not a URL":                      {"    endpoints: {gpu-box: {endpoint: \"192.0.2.10:8080\"}}\n", "chat.router.endpoints.gpu-box: endpoint"},
		"credentials in the URL":         {"    endpoints: {gpu-box: {endpoint: \"http://u:hunter2@h/v1\"}}\n", "chat.router.endpoints.gpu-box: endpoint must not carry credentials"},
		"name with a dot":                {"    endpoints: {gpu.box: {endpoint: \"http://h/v1\"}}\n", `chat.router.endpoints: name "gpu.box"`},
		"negative limit":                 {"    endpoints: {gpu-box: {endpoint: \"http://h/v1\", queue_depth: -1}}\n", "chat.router.endpoints.gpu-box: max_tokens, queue_depth and queue_timeout_ms"},
		"queue on the route":             {ok + "    routes: [{prefix: g, kind: \"http:gpu-box\", queue_depth: 2}]\n", "set them on chat.router.endpoints.gpu-box"},
		"queue wait on the route":        {ok + "    routes: [{prefix: g, kind: \"http:gpu-box\", queue_timeout_ms: 2}]\n", "set them on chat.router.endpoints.gpu-box"},
		"strip without a prefix":         {ok + "    routes: [{suffix: g, kind: \"http:gpu-box\", strip_prefix: true}]\n", "chat.router.routes[0]: strip_prefix"},
		"strip on another kind":          {ok + "    routes: [{prefix: g, kind: http, strip_prefix: true}]\n", "chat.router.routes[0]: strip_prefix"},
	} {
		t.Run(name, func(t *testing.T) {
			err := routerConfig819(t, tc.router).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want a refusal containing %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("the refusal prints the credential: %v", err)
			}
		})
	}
	// A URL still holding a placeholder (a file checked before the environment
	// is applied) is not judged.
	if err := routerConfig819(t, "    endpoints: {gpu-box: {endpoint: \"${GPU_URL}\"}}\n").validateChatEndpoints(); err != nil {
		t.Errorf("an unexpanded URL: %v", err)
	}
}

// A named endpoint's cap is its own, else chat.max_tokens, as for http.
func TestRouteMaxTokens_NamedEndpoint819(t *testing.T) {
	c := ChatConfig{MaxTokens: 16384}
	c.Router.HTTP.MaxTokens = 5
	c.Router.Endpoints = map[string]ChatEndpointConfig{"a": {MaxTokens: 100}, "b": {}}
	for route, want := range map[string]int{"http:a": 100, "http:b": 16384, "http": 5} {
		if got := c.RouteMaxTokens(route); got != want {
			t.Errorf("RouteMaxTokens(%q) = %d, want %d", route, got, want)
		}
	}
}
