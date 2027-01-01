package config

import (
	"strings"
	"testing"
)

// GitHub #819, code review 2026-12-24, B2: a misspelt kind passed the load and
// the router then dropped the route with a warning, so prompts meant for a
// local server went to router.default, which can be a paid provider.
func TestRouteKind_AMisspeltKindIsRefused819(t *testing.T) {
	const ok = "    endpoints:\n      gpu-box: {endpoint: \"http://192.0.2.10:8080/v1\"}\n"
	for _, tc := range []struct{ kind, meant string }{
		{"gpu-box", "http:gpu-box"},
		{"HTTP:gpu-box", "http:gpu-box"},
		{" http:gpu-box", "http:gpu-box"},
		{"http/gpu-box", "http:gpu-box"},
		{"http:GPU_box", "http:gpu-box"},
		{"Bedrock", "bedrock"},
		{"claude_subscription", "claude-subscription"},
		{"ollama-cloud", "ollama_cloud"},
		{"gpu", ""},
		{"", ""},
	} {
		kind, meant := tc.kind, tc.meant
		err := routerConfig819(t, ok+"    routes: [{prefix: g, kind: \""+kind+"\"}]\n").Validate()
		if err == nil || !strings.Contains(err.Error(), "chat.router.routes[0]: kind") {
			t.Errorf("kind %q: got %v, want a refusal that names the route", kind, err)
			continue
		}
		if got := strings.Contains(err.Error(), "did you mean"); got != (meant != "") {
			t.Errorf("kind %q: %v", kind, err)
		}
		if meant != "" && !strings.HasSuffix(err.Error(), "did you mean "+meant+"?") {
			t.Errorf("kind %q: %v, want it to suggest %s", kind, err, meant)
		}
	}
}

// A known kind that is not enabled keeps today's start warning, so a
// configuration that loads today still loads.
func TestRouteKind_AKnownDisabledKindStillLoads819(t *testing.T) {
	for _, kind := range ChatRouteKinds {
		cfg := routerConfig819(t, "    routes: [{prefix: g, kind: \""+kind+"\"}]\n")
		cfg.API.AuthEnabled = false
		if err := cfg.Validate(); err != nil {
			t.Errorf("kind %q: %v", kind, err)
		}
	}
	// Judged when the environment is applied, at start.
	if err := routerConfig819(t, "    routes: [{prefix: g, kind: \"${KIND}\"}]\n").validateChatEndpoints(); err != nil {
		t.Errorf("an unexpanded kind: %v", err)
	}
}

// Code review N1: the URL reaches logs and config show, so a key in its query
// or fragment would too. The refusal does not print it.
func TestChatEndpoints_NoQueryOrFragment819(t *testing.T) {
	for _, url := range []string{"http://h/v1?key=hunter2", "http://h/v1#hunter2", "http://h/v1?", "http://h/v1#"} {
		err := routerConfig819(t, "    endpoints: {gpu-box: {endpoint: \""+url+"\"}}\n").Validate()
		if err == nil || !strings.Contains(err.Error(), "chat.router.endpoints.gpu-box: endpoint must not carry a query or a fragment") {
			t.Errorf("%s: got %v", url, err)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the refusal prints the key: %v", err)
		}
	}
}

// Code review N5: a changed endpoint needs a restart, and the warning says so
// with names and hosts only.
func TestRestartOnly_ChatEndpoints819(t *testing.T) {
	cfg := routerConfig819(t, `    endpoints:
      hosted: {endpoint: "https://api.example.com/v1", api_key: hunter2}
      gpu-box: {endpoint: "http://192.0.2.10:8080/v1"}
      odd: {endpoint: "http://u:hunter2@%zz"}
`)
	want := "gpu-box=192.0.2.10:8080, hosted=api.example.com, odd=?"
	if got := RestartOnlySnapshotOf(cfg)["chat.router.endpoints"]; got != want {
		t.Errorf("chat.router.endpoints = %q, want %q", got, want)
	}
}
