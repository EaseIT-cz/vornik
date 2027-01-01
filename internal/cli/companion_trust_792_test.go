package cli

// GitHub #792 (design 27 §C4): trust-github posts the trust with this
// Vornik's URL as the default audience; trusts and untrust reach the same
// project-scoped route.
//
// Found at: review (#792), observed at unit (no verb existed).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompanionTrust792_Verbs(t *testing.T) {
	var posted map[string]any
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		switch r.Method {
		case http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&posted)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"ktrust_1","keyId":"akey-ci","repository":"acme/app","repositoryId":4242,"jobWorkflowRef":"acme/app/.github/workflows/review.yml@refs/heads/main","events":["push"],"audience":"x"}`))
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"trusts":[]}`))
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "test-admin-key")

	trustKey, trustProject, trustRepo, trustRepoID = "akey-ci", "ci-proj", "acme/app", 4242
	trustRef, trustWorkflow, trustEvents, trustAudience = "refs/heads/main", ".github/workflows/review.yml", "push", ""
	require.NoError(t, runCompanionTrustGitHub(nil, nil))
	assert.Equal(t, srv.URL, posted["audience"], "the default audience is this Vornik's URL")
	assert.Equal(t, float64(4242), posted["repositoryId"])
	assert.Equal(t, []any{"push"}, posted["events"])

	trustsProject, untrustProject = "ci-proj", "ci-proj"
	require.NoError(t, runCompanionTrusts(nil, nil))
	require.NoError(t, runCompanionUntrust(nil, []string{"ktrust_1"}))
	assert.Equal(t, []string{
		"POST /api/v1/companion/trusts",
		"GET /api/v1/companion/trusts?projectId=ci-proj",
		"DELETE /api/v1/companion/trusts?projectId=ci-proj&id=ktrust_1",
	}, seen)
}

// Found at: review (the #792 acceptance audit, 2026-12-23). The command that
// grant --oidc-only prints had no --audience, so on the daemon's own host it
// asked for http://localhost and was refused as printed.
func TestCompanionTrust792_TheGrantPrintsACommandWithAnAudience(t *testing.T) {
	t.Cleanup(resetCompanionFlags)
	t.Cleanup(func() { companionGrantOIDCOnly = false })
	srv, _ := captureGrantRequest(t, `{"id":"akey-ci","projectId":"ci-proj","clientKind":"ci","secret":"sk-vornik-ci.xxx","createdAt":"2026-12-23T10:00:00Z"}`)
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "test-admin-key")
	companionGrantProject, companionGrantClient, companionGrantOIDCOnly = "ci-proj", "ci", true

	out, err := captureStdoutFunc(t, func() error { return runCompanionGrant(nil, nil) })
	require.NoError(t, err)
	assert.Contains(t, out, "--audience https://<this Vornik's public address>")
	assert.NotContains(t, out, "sk-vornik-ci.xxx")
}

// Found at: review (re-reading design 24, 2026-12-23). For a hermes key the
// grant returned before the --oidc-only branch: it printed an empty token line
// for the .env file and never the command to run next.
func TestCompanionTrust792_AHermesGrantWithoutASecretPrintsTheNextCommand(t *testing.T) {
	t.Cleanup(resetCompanionFlags)
	t.Cleanup(func() { companionGrantOIDCOnly = false })
	srv, _ := captureGrantRequest(t, `{"id":"akey-h","projectId":"ci-proj","clientKind":"hermes","secret":"sk-vornik-h.xxx","createdAt":"2026-12-23T10:00:00Z"}`)
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "test-admin-key")
	companionGrantProject, companionGrantClient, companionGrantOIDCOnly = "ci-proj", "hermes", true

	out, err := captureStdoutFunc(t, func() error { return runCompanionGrant(nil, nil) })
	require.NoError(t, err)
	assert.Contains(t, out, "companion trust-github --key akey-h")
	assert.NotContains(t, out, "_TOKEN=")
}
