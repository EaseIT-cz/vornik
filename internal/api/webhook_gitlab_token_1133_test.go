package api

// GitHub #1133 (forge-provider-design.md §10.1.3): GitLab sends a shared
// secret in X-Gitlab-Token rather than an HMAC, so a webhook source gains
// verify: gitlab_token. Without it no GitLab delivery could be verified.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

func TestVerifyWebhookSignature_GitLabTokenMode_1133(t *testing.T) {
	src := registry.ProjectWebhookSource{Name: "gl", Secret: "glsecret", Verify: registry.WebhookVerifyGitLabToken}
	body := []byte(`{"object_kind":"merge_request"}`)
	req := func(h map[string]string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/p/gl", bytes.NewReader(body))
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return r
	}
	if err := verifyWebhookSignature(req(map[string]string{"X-Gitlab-Token": "glsecret"}), body, src); err != nil {
		t.Fatalf("the right token must pass: %v", err)
	}
	for name, h := range map[string]map[string]string{
		"wrong token":                  {"X-Gitlab-Token": "glsecreT"},
		"a prefix of the token":        {"X-Gitlab-Token": "glsec"},
		"no token":                     {},
		"an HMAC instead of the token": {"X-Vornik-Signature": signWebhook(body, "glsecret")},
	} {
		if err := verifyWebhookSignature(req(h), body, src); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	// No downgrade: an HMAC source does not accept the token header.
	hmacSrc := registry.ProjectWebhookSource{Name: "gh", Secret: "glsecret"}
	if err := verifyWebhookSignature(req(map[string]string{"X-Gitlab-Token": "glsecret"}), body, hmacSrc); err == nil {
		t.Error("an hmac source must refuse a token-only delivery")
	}
}

func TestServer_IngestWebhook_GitLabToken_1133(t *testing.T) {
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	server := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(taskRepo), WithProjectRegistry(reg), WithWebhookEventRepository(webhookRepo))
	router := NewRouter(server, &config.Config{})

	bad := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/gitlab", strings.NewReader(`{"id":"evt-9"}`))
	bad.Header.Set("X-Gitlab-Token", "wrong")
	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, bad)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Len(t, webhookRepo.events, 1)
	// Its own reason, so operators can see which sources run the token mode.
	assert.Equal(t, "invalid_gitlab_token", webhookRepo.events[0].ErrorCode)

	good := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/gitlab", strings.NewReader(`{"id":"evt-10"}`))
	good.Header.Set("X-Gitlab-Token", "glsecret")
	rec = httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, good)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	assert.Equal(t, 1, taskRepo.CallCount.Create)
	assert.Equal(t, persistence.WebhookEventStatusAccepted, webhookRepo.events[1].Status)
}

func TestProjectValidate_WebhookVerifyMode_1133(t *testing.T) {
	p := &registry.Project{ID: "p", DisplayName: "P", SwarmID: "s", DefaultWorkflowID: "w",
		Webhooks: registry.ProjectWebhooks{Sources: []registry.ProjectWebhookSource{{Name: "x", Secret: "s", Verify: "plaintext"}}}}
	if err := p.Validate("p.yaml"); err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("an unknown verify mode must be refused, got %v", err)
	}
}

// GitHub #1133 (found at review, writing the GitLab docs; a user observes it
// at production): the repository scope read only GitHub's
// repository.full_name, so every GitLab delivery counted as having no
// repository and passed a source scoped to other projects.
func TestServer_IngestWebhook_GitLabRepoScope_1133(t *testing.T) {
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	server := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(taskRepo), WithProjectRegistry(reg), WithWebhookEventRepository(webhookRepo))
	router := NewRouter(server, &config.Config{})
	raw, err := os.ReadFile("../forge/gitlab/testdata/hooks/mr_open.json")
	require.NoError(t, err)
	var f struct {
		Body json.RawMessage `json:"body"`
	}
	require.NoError(t, json.Unmarshal(raw, &f))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/gitlab-scoped", bytes.NewReader(f.Body))
	req.Header.Set("X-Gitlab-Token", "glsecret")
	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, 0, taskRepo.CallCount.Create)
	require.Len(t, webhookRepo.events, 1)
	assert.Equal(t, "repo_not_in_scope", webhookRepo.events[0].ErrorCode)
}
