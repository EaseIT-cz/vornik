package api

// GitHub #1133 (forge-provider-design.md §10.1.3, amended 2026-12-17):
// GitLab 19.7 signs deliveries the Standard Webhooks way. These tests run
// the verifier on a real signed delivery recorded from GitLab CE 19.7.0.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// signedFixtureKey is the signing token of the throwaway GitLab instance
// the fixture was recorded on (deleted after recording); it protects
// nothing.
const signedFixtureKey = "whsec_SZqR7b7yW9s08C7d2IHbYHGaakkf2zpzFSw1T8Aq4xI="

type signedFixture struct {
	Headers map[string]string `json:"headers"`
	Raw     string            `json:"raw"`
}

func loadSignedFixture(t *testing.T) (signedFixture, time.Time) {
	t.Helper()
	b, err := os.ReadFile("../forge/gitlab/testdata/hooks/issue_open_signed.json")
	require.NoError(t, err)
	var f signedFixture
	require.NoError(t, json.Unmarshal(b, &f))
	ts, err := strconv.ParseInt(headerOf(f.Headers, "Webhook-Timestamp"), 10, 64)
	require.NoError(t, err)
	return f, time.Unix(ts, 0)
}

func headerOf(h map[string]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func signedRequest(f signedFixture, body string, edit map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/project-1/gitlab-signed", strings.NewReader(body))
	for k, v := range f.Headers {
		r.Header.Set(k, v)
	}
	for k, v := range edit {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	return r
}

func setWebhookNow(t *testing.T, at time.Time) {
	t.Helper()
	prev := webhookNow
	webhookNow = func() time.Time { return at }
	t.Cleanup(func() { webhookNow = prev })
}

func TestVerifyWebhookSignature_StandardWebhooks_1133(t *testing.T) {
	f, at := loadSignedFixture(t)
	src := registry.ProjectWebhookSource{Name: "gls", Secret: signedFixtureKey, Verify: registry.WebhookVerifyStandardWebhooks}
	setWebhookNow(t, at.Add(time.Minute))
	ok := func(r *http.Request, body string) error { return verifyWebhookSignature(r, []byte(body), src) }

	if err := ok(signedRequest(f, f.Raw, nil), f.Raw); err != nil {
		t.Fatalf("GitLab's own signed delivery must verify: %v", err)
	}
	// Several signatures, one of them right (key rotation).
	both := "v1,AAAA " + headerOf(f.Headers, "Webhook-Signature")
	if err := ok(signedRequest(f, f.Raw, map[string]string{"Webhook-Signature": both}), f.Raw); err != nil {
		t.Fatalf("one matching signature among several must verify: %v", err)
	}
	tampered := strings.Replace(f.Raw, "signed delivery", "signed deliverX", 1)
	require.NotEqual(t, f.Raw, tampered)
	for name, c := range map[string]struct {
		body string
		edit map[string]string
	}{
		"an altered body":     {tampered, nil},
		"no signature":        {f.Raw, map[string]string{"Webhook-Signature": ""}},
		"another delivery id": {f.Raw, map[string]string{"Webhook-Id": "00000000-0000-0000-0000-000000000000"}},
		"a v2 signature":      {f.Raw, map[string]string{"Webhook-Signature": strings.Replace(headerOf(f.Headers, "Webhook-Signature"), "v1,", "v2,", 1)}},
		"only the token":      {f.Raw, map[string]string{"Webhook-Signature": "", "Webhook-Id": "", "Webhook-Timestamp": ""}},
	} {
		if err := ok(signedRequest(f, c.body, c.edit), c.body); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	// The window: 6 minutes after signing is refused, and the HMAC is
	// checked first, so a forged stale delivery is told only "signature".
	setWebhookNow(t, at.Add(6*time.Minute))
	if err := ok(signedRequest(f, f.Raw, nil), f.Raw); err == nil || !strings.Contains(err.Error(), "timestamp") {
		t.Errorf("a delivery 6 minutes old must be refused for its timestamp, got %v", err)
	}
	if err := ok(signedRequest(f, tampered, nil), tampered); err == nil || strings.Contains(err.Error(), "timestamp") {
		t.Errorf("a forged stale delivery must be refused for its signature first, got %v", err)
	}
	setWebhookNow(t, at.Add(-6*time.Minute))
	if err := ok(signedRequest(f, f.Raw, nil), f.Raw); err == nil {
		t.Error("a delivery from 6 minutes in the future must be refused")
	}
}

func TestServer_IngestWebhook_StandardWebhooks_1133(t *testing.T) {
	f, at := loadSignedFixture(t)
	setWebhookNow(t, at)
	reg := testWebhookRegistry(t)
	taskRepo := &mocks.MockTaskRepository{}
	webhookRepo := &mockWebhookEventRepo{}
	server := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(taskRepo), WithProjectRegistry(reg), WithWebhookEventRepository(webhookRepo))
	router := NewRouter(server, &config.Config{})

	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, signedRequest(f, f.Raw+" ", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Len(t, webhookRepo.events, 1)
	assert.Equal(t, "invalid_standard_webhook", webhookRepo.events[0].ErrorCode)

	rec = httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, signedRequest(f, f.Raw, nil))
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	// With no event_id_path the delivery id is GitLab's webhook-id, which
	// GitLab keeps across retries.
	created := taskRepo.LastCall.Task
	require.NotNil(t, created)
	assert.Equal(t, "webhook:gitlab-signed:"+headerOf(f.Headers, "Webhook-Id"), *created.IdempotencyKey)
}
