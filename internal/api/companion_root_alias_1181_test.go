package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1181 (found at production, a managed instance, 2026-12-19): a
// connector added as the bare origin signed in, then got 403 on every MCP
// request (Claude and ChatGPT), because the token went to "/". The bare origin
// now serves the companion endpoint to OAuth clients; everything else at "/"
// keeps today's answer. Driven through the production middleware chain
// (applyMiddleware) after a real sign-in.

func rootAliasRouter(c *conformanceEnv) http.Handler {
	c.cfg.API.AuthEnabled = true
	c.cfg.API.APIKeys = []string{"static-operator-key"}
	mux := http.NewServeMux()
	mux.HandleFunc(companionMCPPath, c.s.CompanionMCPHandler)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("Ollama is running")) })
	return applyMiddleware(mux, c.cfg, c.s)
}

func rootCall(h http.Handler, method, authz string, extra ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/", strings.NewReader(initBody))
	req.Header.Set("Content-Type", "application/json")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func TestBareOrigin_ServesTheCompanionEndpointToOAuthClients_1181(t *testing.T) {
	c := newConformanceEnv(t)
	h := rootAliasRouter(c)

	// The client's first, unauthenticated POST to the bare origin gets the
	// Bearer challenge that points at the protected-resource metadata.
	rec := rootCall(h, http.MethodPost, "")
	if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer resource_metadata=") {
		t.Fatalf("unauthenticated POST /: %d %q, want 401 with the Bearer challenge", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}

	// After sign-in, the token works at the bare origin (it was 403).
	_, tok := c.signIn(t, conformanceProfiles[0])
	access := tok["access_token"].(string)
	rec = rootCall(h, http.MethodPost, "Bearer "+access)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out["result"] == nil {
		t.Fatalf("POST / with the token: %d %s, want the initialize result", rec.Code, rec.Body.String())
	}
	// A stream request with the token gets the endpoint's answer, not the banner.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Accept", "text/event-stream")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET / stream with the token: %d, want the endpoint's 405", rec.Code)
	}
}

func TestBareOrigin_EverythingElseAtTheRootIsUnchanged_1181(t *testing.T) {
	c := newConformanceEnv(t)
	h := rootAliasRouter(c)
	cases := []struct{ name, method, authz, xkey string }{
		{"an Ollama client's GET / with an operator key", http.MethodGet, "Bearer static-operator-key", ""},
		{"GET / with no credential", http.MethodGet, "", ""},
		{"POST / with a Basic credential", http.MethodPost, "Basic Zm9vOmJhcg==", ""},
		{"POST / with a bearer that is not a vo_at_ token", http.MethodPost, "Bearer sk-vornik-not-a-real-key", ""},
		{"POST / with the operator key", http.MethodPost, "Bearer static-operator-key", ""},
		{"POST / with an X-API-Key", http.MethodPost, "", "static-operator-key"},
		{"POST / with a tab after Bearer", http.MethodPost, "Bearer\tvo_at_not-a-real-token", ""},
	}
	answer := func(method, authz, xkey string) string {
		var extra []string
		if xkey != "" {
			extra = []string{"X-API-Key", xkey}
		}
		rec := rootCall(h, method, authz, extra...)
		return rec.Header().Get("WWW-Authenticate") + " | " + http.StatusText(rec.Code) + " | " + rec.Body.String()
	}
	on := map[string]string{}
	for _, tc := range cases {
		on[tc.name] = answer(tc.method, tc.authz, tc.xkey)
	}
	// The same requests with app sign-in off, where nothing is aliased, are
	// today's answers: with it on they must be identical.
	c.cfg.Companion.OAuth.Enabled = false
	for _, tc := range cases {
		if off := answer(tc.method, tc.authz, tc.xkey); off != on[tc.name] {
			t.Errorf("%s changed with the alias on:\n on: %s\noff: %s", tc.name, on[tc.name], off)
		}
	}
	if !strings.Contains(on["an Ollama client's GET / with an operator key"], "Ollama is running") {
		t.Errorf("GET / with an operator key must reach the banner: %s", on["an Ollama client's GET / with an operator key"])
	}
	// And with sign-in off, an unauthenticated POST / gets no Bearer challenge.
	if rec := rootCall(h, http.MethodPost, ""); strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("with companion.oauth off, POST / must not get the Bearer challenge: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}
