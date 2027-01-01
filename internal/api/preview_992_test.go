package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #992: whatever route a preview's key asks for, AuthMiddleware hands
// it to the preview's own handler, or refuses it; the daemon's router never
// sees it. The same key name without a running preview reaches nothing.
func TestPreviewKey992_NeverReachesTheDaemonsRoutes(t *testing.T) {
	rig := newRig467(t, persistence.TaskStatusRunning)
	raw, key := newKey992(t, persistence.TaskKeyNamePrefix+"preview_run_1")
	keys, ok := rig.keyDB.(persistence.APIKeyRepository)
	require.True(t, ok)
	require.NoError(t, keys.Create(context.Background(), key))

	paths := []string{"GET /api/v1/projects", "GET /api/v1/whoami", "POST /api/v1/chat/completions", "POST /api/v1/projects/" + tcProjectID + "/tasks", "GET /nowhere"}
	for _, p := range paths {
		method, path, _ := strings.Cut(p, " ")
		if rec := rig.do(method, path, raw, "{}"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "PREVIEW_NOT_RUNNING") {
			t.Errorf("%s with no preview running: %d %s", p, rec.Code, rec.Body.String())
		}
	}

	var seen []string
	preview := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	})
	srv := NewServer(WithAPIKeyRepository(keys), WithPreviewHandler(func(id string) http.Handler {
		if id == "preview_run_1" {
			return preview
		}
		return nil
	}))
	srv.logger = zerolog.Nop()
	cfg := &config.Config{}
	cfg.API.AuthEnabled = true
	h := NewRouter(srv, cfg).Handler()
	for _, p := range paths {
		method, path, _ := strings.Cut(p, " ")
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+raw)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s was not handed to the preview: %d", p, rec.Code)
		}
	}
	if !slices.Equal(seen, paths) {
		t.Errorf("the preview saw %q", seen)
	}
}

// The allow-list itself: a route that is not named is refused, for an agent
// route that exists in the daemon as for one nobody wrote yet.
func TestPreviewRoutes992_AreAnAllowList(t *testing.T) {
	h := NewServer().PreviewRoutes()
	for _, p := range []string{"POST /api/v1/internal/llm-usage", "POST /api/v1/projects/p/memory/search", "GET /api/v1/projects/p/api/query",
		"POST /api/v1/projects/p/api/query/more", "POST /api/v1/projects/p/future", "GET /", "POST /api/v1/messages"} {
		method, path, _ := strings.Cut(p, " ")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "NOT_IN_A_PREVIEW") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body.String())
		}
	}
}

func TestBrokerTaskPayload992(t *testing.T) {
	wf := &registry.Workflow{ID: "w", Entrypoint: "s", Steps: map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "r", Prompt: "Do it."}},
		Broker: &registry.WorkflowBroker{InputSchema: map[string]any{"type": "object", "additionalProperties": false,
			"properties": map[string]any{"month": map[string]any{"type": "string", "maxLength": float64(7)}}}}}
	raw, err := BrokerTaskPayload(wf, json.RawMessage(`{"month":"2026-11"}`))
	require.NoError(t, err)
	require.Contains(t, string(raw), `"broker_inputs":{"month":"2026-11"}`)
	_, err = BrokerTaskPayload(wf, json.RawMessage(`{"year":"2026"}`))
	require.Error(t, err, "inputs outside the schema")
}

func newKey992(t *testing.T, name string) (string, *persistence.APIKey) {
	t.Helper()
	raw, err := apikey.Generate(tcProjectID)
	require.NoError(t, err)
	return raw, &persistence.APIKey{ID: persistence.GenerateID("akey"), ProjectID: tcProjectID, Name: name,
		KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw), CreatedBy: "executor", CreatedAt: time.Now().UTC()}
}
