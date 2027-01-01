package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/aimark"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
)

// testWebhookRegistryWithAllowSecrets is a copy of testWebhookRegistry
// that flips allow_secrets on the github source. Used to verify the
// per-source opt-out pathway (secrets Phase 2, shipped 1e9e0ef49).
func testWebhookRegistryWithAllowSecrets(t *testing.T) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "projects"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "swarms"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "workflows"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "project.yaml"), []byte(`
projectId: project-1
displayName: Project
swarmId: swarm-1
defaultWorkflowId: wf-1
defaultPriority: 42
webhooks:
  sources:
    - name: github
      secret: topsecret
      event_id_path: id
      task_type_template: "GitHub issue: ${issue.title}"
      allow_secrets: true
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "swarms", "swarm.md"), []byte(`---
swarmId: swarm-1
roles:
  - name: worker
    runtime:
      image: test-image
---
`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "workflows", "wf.md"), []byte(`---
workflowId: wf-1
entrypoint: run
steps:
  run:
    type: agent
    prompt: "do work"
    role: worker
    on_success: done
terminals:
  done:
    status: COMPLETED
---
`), 0o644))
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	return reg
}

// newSecretsServer wires the secret-leak detector + the webhook
// scaffolding shared by every test in this file.
func newSecretsServer(t *testing.T, reg *registry.Registry, taskRepo *mocks.MockTaskRepository, webhookRepo *mockWebhookEventRepo) *Server {
	t.Helper()
	det, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	return NewServer(
		WithLogger(zerolog.Nop()),
		WithTaskRepository(taskRepo),
		WithProjectRegistry(reg),
		WithWebhookEventRepository(webhookRepo),
		WithSecrets(det, nil),
	)
}

// TestIngestWebhook_SecretLeakBlocked — headline behaviour: a signed,
// otherwise-valid payload that contains an OpenAI key gets refused at
// the secret-leak gate. No task is created and the event audit row
// records secret_leak.
func TestIngestWebhook_SecretLeakBlocked(t *testing.T) {
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	server := newSecretsServer(t, reg, taskRepo, webhookRepo)
	router := NewRouter(server, &config.Config{})

	body := []byte(`{"id":"evt-1","issue":{"title":"key=sk-proj1234567890abcdefghijklmnopqrstuv"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
	req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
	rec := httptest.NewRecorder()

	router.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Equal(t, 0, taskRepo.CallCount.Create,
		"block-mode must refuse before task creation")
	require.Len(t, webhookRepo.events, 1)
	assert.Equal(t, persistence.WebhookEventStatusRejected, webhookRepo.events[0].Status)
	assert.Equal(t, "secret_leak", webhookRepo.events[0].ErrorCode)
	assert.Contains(t, rec.Body.String(), "SECRET_LEAK")
}

// TestIngestWebhook_AllowSecretsBypassesScan — when a source legitimately
// carries long high-entropy tokens (signed JWT delivery payloads, GitHub
// installation tokens), operators opt out via allow_secrets: true. The
// task gets created normally and no scan finding is logged in audit.
func TestIngestWebhook_AllowSecretsBypassesScan(t *testing.T) {
	reg := testWebhookRegistryWithAllowSecrets(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	server := newSecretsServer(t, reg, taskRepo, webhookRepo)
	router := NewRouter(server, &config.Config{})

	body := []byte(`{"id":"evt-1","issue":{"title":"key=sk-proj1234567890abcdefghijklmnopqrstuv"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
	req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
	rec := httptest.NewRecorder()

	router.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, 1, taskRepo.CallCount.Create)
	require.Len(t, webhookRepo.events, 1)
	assert.Equal(t, persistence.WebhookEventStatusAccepted, webhookRepo.events[0].Status)
}

// TestIngestWebhook_CleanPayloadPasses — sanity check that the
// detector wiring doesn't break the existing happy path. A signed
// payload with no findings flows through to task creation as before.
func TestIngestWebhook_CleanPayloadPasses(t *testing.T) {
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	server := newSecretsServer(t, reg, taskRepo, webhookRepo)
	router := NewRouter(server, &config.Config{})

	body := []byte(`{"id":"evt-1","issue":{"title":"Fix login"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
	req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
	rec := httptest.NewRecorder()

	router.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, 1, taskRepo.CallCount.Create)
	require.Len(t, webhookRepo.events, 1)
	assert.Equal(t, persistence.WebhookEventStatusAccepted, webhookRepo.events[0].Status)
}

// TestIngestWebhook_DetectModeStillCreatesTask — operators staging the
// detector against a noisy upstream may set the webhook checkpoint to
// detect-only; the scan logs but doesn't refuse. Verifies the override
// pathway works and the body reaches task creation unmodified (as a
// signed payload couldn't be safely rewritten to a different shape
// anyway — that's why Block is the default).
func TestIngestWebhook_DetectModeStillCreatesTask(t *testing.T) {
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	det, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	server := NewServer(
		WithLogger(zerolog.Nop()),
		WithTaskRepository(taskRepo),
		WithProjectRegistry(reg),
		WithWebhookEventRepository(webhookRepo),
		WithSecrets(det, map[string]secrets.Action{
			secrets.CheckpointWebhook: secrets.ActionDetect,
		}),
	)
	router := NewRouter(server, &config.Config{})

	body := []byte(`{"id":"evt-1","issue":{"title":"key=sk-proj1234567890abcdefghijklmnopqrstuv"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
	req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
	rec := httptest.NewRecorder()

	router.Handler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, 1, taskRepo.CallCount.Create)
}

// GitHub #1381: the forge sends back what Vornik wrote. Vornik's own AI mark
// at the end of a draft's text looked like two secrets, so the event that asks
// for the draft's review was refused. A secret beside the mark, or in a comment
// that only looks like one, is still refused.
func TestIngestWebhook_TheOwnAIMarkIsNoSecret(t *testing.T) {
	text := "Closes #7.\n\n---\nWritten by an AI."
	compact, _, err := aimark.NewSigner(bytes.Repeat([]byte{7}, 32)).Sign(aimark.ForContent([]byte(text), "github", "2027.1.0", time.Now()))
	require.NoError(t, err)
	// The same length and the same characters, but no mark in it.
	payload, signature, _ := strings.Cut(compact, ".")
	noMark := strings.ToUpper(payload) + "." + signature

	for name, c := range map[string]struct {
		text string
		want int
	}{
		"a draft with its mark":       {text + aimark.HiddenComment(compact), http.StatusAccepted},
		"a secret beside the mark":    {"key=sk-proj1234567890abcdefghijklmnopqrstuv" + aimark.HiddenComment(compact), http.StatusBadRequest},
		"something dressed as a mark": {text + aimark.HiddenComment(noMark), http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			server := newSecretsServer(t, testWebhookRegistry(t), &mocks.MockTaskRepository{}, &mockWebhookEventRepo{})
			body, err := json.Marshal(map[string]any{"id": "evt-1", "issue": map[string]any{"title": "A draft", "body": c.text}})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
			req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
			rec := httptest.NewRecorder()
			NewRouter(server, &config.Config{}).Handler().ServeHTTP(rec, req)
			assert.Equal(t, c.want, rec.Code, rec.Body.String())
		})
	}
}

// GitHub #1433: a signed delivery that holds one of Vornik's own keys is
// refused, and the sender is told why. A delivery that names a key by the
// characters the console shows is taken.
func TestIngestWebhook_VornikKeyInBody_1433(t *testing.T) {
	for title, want := range map[string]int{
		"please check sk-vornik-ops.Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU":                    http.StatusBadRequest,
		"a connector's token (#1438) vo_at_Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StUv1Wx3Yz5Ab7C": http.StatusBadRequest,
		"a token begins with vo_at_":                                                     http.StatusAccepted,
		"please check the key sk-vornik-Ab":                                              http.StatusAccepted,
	} {
		taskRepo := &mocks.MockTaskRepository{}
		router := NewRouter(newSecretsServer(t, testWebhookRegistry(t), taskRepo, &mockWebhookEventRepo{}), &config.Config{})
		body, err := json.Marshal(map[string]any{"id": "evt-1433", "issue": map[string]string{"title": title}})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
		req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
		rec := httptest.NewRecorder()
		router.Handler().ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, rec.Body.String())
		if want == http.StatusBadRequest {
			assert.Contains(t, rec.Body.String(), "SECRET_LEAK")
			assert.NotContains(t, rec.Body.String(), "Qr9StU")
			assert.Zero(t, taskRepo.CallCount.Create)
		}
	}
}

// GitHub #1498: allow_secrets takes a delivery with one of Vornik's own keys too,
// as its description says, and the scan of the sources without it stays on.
func TestIngestWebhook_VornikKeyWithAllowSecrets_1498(t *testing.T) {
	taskRepo, webhookRepo := &mocks.MockTaskRepository{}, &mockWebhookEventRepo{}
	router := NewRouter(newSecretsServer(t, testWebhookRegistryWithAllowSecrets(t), taskRepo, webhookRepo), &config.Config{})
	body := []byte(`{"id":"evt-1498","issue":{"title":"please check sk-vornik-ops.Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU"}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/github", bytes.NewReader(body))
	req.Header.Set("X-Vornik-Signature", signWebhook(body, "topsecret"))
	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, 1, taskRepo.CallCount.Create)
	require.Len(t, webhookRepo.events, 1)
	assert.Equal(t, persistence.WebhookEventStatusAccepted, webhookRepo.events[0].Status)
	assert.NotContains(t, rec.Body.String(), "Qr9StU", "the answer does not repeat the key")
}
