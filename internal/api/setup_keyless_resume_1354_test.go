package api

// GitHub #1354, what was left of #1326 in setup. Found at: review. A user sees
// both in setup, so these go through the routes the page and the agent runbook
// call, with the real check against a model server.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/onboarding"
	"vornik.io/vornik/internal/persistence"
)

// modelServer1354 is an OpenAI-compatible server; key "" means it asks for none.
func modelServer1354(t *testing.T, key string) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/v1"
}

func setupPost1354(t *testing.T, srv *Server, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/setup/"+path, strings.NewReader(body)).
		WithContext(stampSetupIdentity(context.Background(), "admin"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	NewRouter(srv, &config.Config{}).Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestSetup_1354_ALocalModelNeedsNoKey(t *testing.T) {
	srv, _, configPath, secretsDir := newCommitServer(t, onboarding.NewChatValidator())
	proposal := `{"endpoint":"` + modelServer1354(t, "") + `","api_key":" ","model":"m"}`

	code, body := setupPost1354(t, srv, "models", proposal)
	require.Equal(t, http.StatusOK, code, body)
	code, body = setupPost1354(t, srv, "session/s1/validate", proposal)
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"ping_ok":true`)
	code, body = setupPost1354(t, srv, "session/s1/commit", proposal)
	require.Equal(t, http.StatusOK, code, body)

	// The saved key is not empty: the daemon refuses to start on an empty one,
	// because that is what a lost key looks like (#1036).
	secret, err := os.ReadFile(filepath.Join(secretsDir, "chat.env"))
	require.NoError(t, err)
	require.Contains(t, string(secret), "VORNIK_CHAT_API_KEY="+onboarding.KeylessAPIKey)
	cfg, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.Contains(t, string(cfg), "${VORNIK_CHAT_API_KEY}")
}

func TestSetup_1354_AServiceThatNeedsAKeySaysSo(t *testing.T) {
	srv, _, _, secretsDir := newCommitServer(t, onboarding.NewChatValidator())
	code, body := setupPost1354(t, srv, "session/s1/commit", `{"endpoint":"`+modelServer1354(t, "sk-real")+`","api_key":"","model":"m"}`)
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, "key_rejected")
	require.Contains(t, body, "This service needs an API key")
	_, err := os.Stat(filepath.Join(secretsDir, "chat.env"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestSetup_1354_AnInterruptedSetupGoesOn(t *testing.T) {
	srv, sessions, _, _ := newCommitServer(t, onboarding.NewChatValidator())
	srv.setupMemoryValidator = onboarding.NewMemoryValidator()
	open := func(body string) (id, useCase string) {
		code, out := setupPost1354(t, srv, "session", body)
		require.Equal(t, http.StatusOK, code, out)
		var s struct {
			ID      string `json:"id"`
			UseCase string `json:"selected_use_case"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &s))
		return s.ID, s.UseCase
	}
	id, _ := open(`{}`)
	require.Equal(t, "s1", id, "a reload goes on with the open setup")
	id, useCase := open(`{"selected_use_case":"companion"}`)
	require.Equal(t, "s1", id)
	require.Equal(t, "companion", useCase)
	_, useCase = open(`{}`)
	require.Equal(t, "companion", useCase, "a reload keeps the choice")

	// Somebody else's setup is not taken over, however recent.
	require.NoError(t, sessions.Insert(context.Background(), &persistence.InstallationOnboardingSession{
		ID: "other", OperatorID: "somebody-else", CurrentStep: "configure-chat", SelectedUseCase: "x", Transcript: []byte("[]")}))
	id, _ = open(`{}`)
	require.Equal(t, "s1", id)

	// A finished setup is not opened again.
	code, out := setupPost1354(t, srv, "session/s1/memory/commit", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, code, out)
	id, _ = open(`{}`)
	require.NotEqual(t, "s1", id)
}
