package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
)

// recordingMemoryValidator keeps the proposal it was asked to probe.
type recordingMemoryValidator struct {
	got    *onboarding.MemoryConfigProposal
	result onboarding.MemoryValidationResult
}

func (v recordingMemoryValidator) Validate(_ context.Context, p onboarding.MemoryConfigProposal) onboarding.MemoryValidationResult {
	*v.got = p
	return v.result
}

const saved1182 = "chat:\n  endpoint: https://models.example/v1\n  api_key: ${VORNIK_CHAT_API_KEY}\nmemory:\n  enabled: false\napi:\n  auth_enabled: false\n"

func setup1182(t *testing.T, cfg string) (srv *Server, got *onboarding.MemoryConfigProposal, configPath, secretsDir string) {
	t.Helper()
	t.Setenv("VORNIK_CHAT_API_KEY", "key-from-before-the-save")
	got = &onboarding.MemoryConfigProposal{}
	srv, configPath, secretsDir = newMemoryCommitServer(t, recordingMemoryValidator{got: got,
		result: onboarding.MemoryValidationResult{EmbeddingOK: true, ReturnedDimension: 768}})
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := onboarding.WriteEnvSecret(secretsDir, "chat.env", "VORNIK_CHAT_API_KEY", "chat-key-1182"); err != nil {
		t.Fatal(err)
	}
	return srv, got, configPath, secretsDir
}

func post1182(t *testing.T, srv *Server, action string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	NewRouter(srv, &config.Config{}).Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/session/s1/memory/"+action, string(b)))
	return rec
}

// GitHub #1182 (found at production, operator, first setup 2026-12-19): a
// blank embedding key did not reuse the chat key, so memory failed with a
// provider that takes one key for both.
func TestSetupMemory1182_BlankKeyReusesTheChatKeyJustSaved(t *testing.T) {
	srv, got, configPath, secretsDir := setup1182(t, saved1182)
	body := map[string]any{"enabled": true, "embedding_endpoint": "https://MODELS.example:443/embed/v1", "embedding_model": "m"}
	for _, action := range []string{"validate", "commit"} {
		rec := post1182(t, srv, action, body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"embedding_key_source":"chat"`) {
			t.Fatalf("%s: %d %s", action, rec.Code, rec.Body.String())
		}
		if got.EmbeddingAPIKey != "chat-key-1182" {
			t.Fatalf("%s probed with %q, want the chat key saved on this page", action, got.EmbeddingAPIKey)
		}
		if strings.Contains(rec.Body.String(), "chat-key-1182") {
			t.Fatalf("%s: the answer carries the key", action)
		}
	}
	if v := readEnvSecret(filepath.Join(secretsDir, "memory.env"), memoryEmbeddingKeyEnv); v != "chat-key-1182" {
		t.Errorf("memory.env holds %q", v)
	}
	cfg, _ := os.ReadFile(configPath)
	if !strings.Contains(string(cfg), "${"+memoryEmbeddingKeyEnv+"}") {
		t.Errorf("config does not name the memory key: %s", cfg)
	}
}

// The saved key goes only to the origin it was given for.
func TestSetupMemory1182_AnotherOriginGetsNoKey(t *testing.T) {
	for _, endpoint := range []string{
		"https://other.example/v1", "http://models.example/v1", "https://models.example:8443/v1",
		"https://models.example.evil.test/v1", "https://models.example@evil.test/v1",
		"https://user:pw@models.example/v1", "https://evil.test/https://models.example/v1",
		"models.example/v1", "ftp://models.example/v1", "://", "",
	} {
		srv, got, _, secretsDir := setup1182(t, saved1182)
		rec := post1182(t, srv, "commit", map[string]any{"enabled": true, "embedding_endpoint": endpoint, "embedding_model": "m"})
		if got.EmbeddingAPIKey != "" || !strings.Contains(rec.Body.String(), `"embedding_key_source":"none"`) {
			t.Errorf("%q: probed with %q, body %s", endpoint, got.EmbeddingAPIKey, rec.Body.String())
		}
		if _, err := os.Stat(filepath.Join(secretsDir, "memory.env")); err == nil {
			t.Errorf("%q: a key was written for it", endpoint)
		}
	}
}

func TestSetupMemory1182_Precedence(t *testing.T) {
	both := strings.Replace(saved1182, "enabled: false", "enabled: true\n  embedding_endpoint: https://models.example/v1\n  embedding_api_key: memory-key-1182", 1)
	for name, c := range map[string]struct {
		cfg, typed, provider, wantKey, wantSource string
	}{
		"typed wins":              {both, "typed-1182", "", "typed-1182", "typed"},
		"the saved memory key":    {both, "", "", "memory-key-1182", "memory"},
		"a stored-secret ref":     {strings.Replace(saved1182, "${VORNIK_CHAT_API_KEY}", "secret://chat-key", 1), "", "", "", "none"},
		"bedrock resolves no key": {saved1182, "", "bedrock", "", ""},
	} {
		srv, got, _, _ := setup1182(t, c.cfg)
		rec := post1182(t, srv, "validate", map[string]any{"enabled": true, "embedding_endpoint": "https://models.example/v1",
			"embedding_model": "m", "embedding_api_key": c.typed, "embedding_provider": c.provider})
		var res onboarding.MemoryValidationResult
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if got.EmbeddingAPIKey != c.wantKey || res.EmbeddingKeySource != c.wantSource {
			t.Errorf("%s: key %q source %q, want %q %q", name, got.EmbeddingAPIKey, res.EmbeddingKeySource, c.wantKey, c.wantSource)
		}
	}
}

// Review 2d8d asked whether a redirect could carry the reused key to another
// host: the real probe follows none.
func TestSetupMemory1182_TheProbeFollowsNoRedirect(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	sawKey := false
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawKey = sawKey || strings.Contains(r.Header.Get("Authorization"), "chat-key-1182")
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	srv, _, _, _ := setup1182(t, strings.Replace(saved1182, "https://models.example", first.URL, 1))
	srv.setupMemoryValidator = onboarding.NewMemoryValidator()
	rec := post1182(t, srv, "validate", map[string]any{"enabled": true, "embedding_endpoint": first.URL + "/v1", "embedding_model": "m"})
	if !sawKey || reached || strings.Contains(rec.Body.String(), `"embedding_ok":true`) {
		t.Errorf("first host saw the key: %v; other host reached: %v; %s", sawKey, reached, rec.Body.String())
	}
}

// GitHub #1232 (found at review, 2026-12-23): all four handlers stored the
// typed key in the session row.
func TestSetup1232_NoKeyInTheSessionRow(t *testing.T) {
	srv, _, _, _ := setup1182(t, saved1182)
	srv.setupValidator = stubValidator{result: onboarding.ChatValidationResult{PingOK: true}}
	row := func() string {
		sess, err := srv.setupSessions.Get(context.Background(), "s1")
		if err != nil {
			t.Fatal(err)
		}
		return string(sess.ProposedConfig)
	}
	for _, step := range []struct{ path, body string }{
		{"validate", `{"endpoint":"https://models.example/v1","api_key":"typed-1232","model":"m"}`},
		{"commit", `{"endpoint":"https://models.example/v1","api_key":"typed-1232","model":"m"}`},
		{"memory/validate", `{"enabled":true,"embedding_endpoint":"https://models.example/v1","embedding_model":"m","embedding_api_key":"typed-1232"}`},
		{"memory/commit", `{"enabled":true,"embedding_endpoint":"https://models.example/v1","embedding_model":"m"}`},
	} {
		rec := httptest.NewRecorder()
		NewRouter(srv, &config.Config{}).Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/session/s1/"+step.path, step.body))
		if got := row(); rec.Code != http.StatusOK || !strings.Contains(got, "models.example") || strings.Contains(got, "1232") || strings.Contains(got, "1182") {
			t.Errorf("%s: %d, stored %s", step.path, rec.Code, got)
		}
	}
}

// GitHub #1183: turning memory off needs the restart too, when it is running.
func TestSetupMemory1183_RestartRequired(t *testing.T) {
	for name, c := range map[string]struct {
		running, enable, want bool
	}{"on": {false, true, true}, "off while on": {true, false, true}, "off while off": {false, false, false}} {
		srv, _, _, _ := setup1182(t, saved1182)
		srv.config = &config.Config{}
		srv.config.Memory.Enabled = c.running
		rec := post1182(t, srv, "commit", map[string]any{"enabled": c.enable, "embedding_endpoint": "https://models.example/v1", "embedding_model": "m"})
		var res struct {
			Restart bool `json:"restart_required"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if rec.Code != http.StatusOK || res.Restart != c.want || srv.setupSaved.Load() != c.want {
			t.Errorf("%s: %d restart_required %v, waiting %v, want %v", name, rec.Code, res.Restart, srv.setupSaved.Load(), c.want)
		}
	}
}
