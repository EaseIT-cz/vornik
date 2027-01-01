package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/integrations"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1444, found at review, observed at production: the hub names a project's credential
// after the project's id in capitals, with "_" for every other character. The
// projects a-b and a_b share one name, so the second save replaced the first
// project's password.
func TestIntegrationSave_RefusesANameAnotherProjectUses(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"swarms/s.md":         "---\nswarmId: s\nroles:\n  - name: worker\n    runtime:\n      image: img:1\n---\n",
		"workflows/w.md":      "---\nworkflowId: w\nentrypoint: go\nsteps:\n  go:\n    type: agent\n    role: worker\n    on_success: done\n    on_fail: failed\nterminals:\n  done:\n    status: COMPLETED\n  failed:\n    status: FAILED\n---\n\n## Prompts\n\n### go\n\nGo.\n",
		"projects/a-b.yaml":   "projectId: a-b\nswarmId: s\ndefaultWorkflowId: w\n",
		"projects/a_b.yaml":   "projectId: a_b\nswarmId: s\ndefaultWorkflowId: w\n",
		"projects/other.yaml": "projectId: other\nswarmId: s\ndefaultWorkflowId: w\n",
	} {
		file := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
		require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	prober := &fakeIntegrationProber{result: integrations.ProbeResult{OK: true, Outcome: integrations.OutcomeOK, Summary: "ready"}}
	withFakeIntegrationsRegistry(t, fakeRegistryWithProber("email", prober))
	creds := newMemCreds626()
	creds.values["EMAIL_IMAP_PASSWORD_A_B"] = "first"
	s := NewServer(WithProjectRegistry(reg), WithOperatorCredentials(creds))

	save := func(project string) string {
		rec := httptest.NewRecorder()
		req := formRequest("/ui/integrations/email/save", url.Values{
			"project": {project}, "imap_host": {"imap.example.com"}, "imap_username": {"a@example.com"}, "imap_password_env": {"second"},
			"smtp_host": {"smtp.example.com"}, "smtp_username": {"a@example.com"}, "smtp_password_env": {"second"}, "from_address": {"a@example.com"},
		})
		s.IntegrationSave(rec, withProjectScope(req, project), "email")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	body := save("a_b")
	require.Equal(t, "first", creds.values["EMAIL_IMAP_PASSWORD_A_B"], "the other project's password was replaced")
	require.Contains(t, body, "rename this project, or ask an administrator")
	require.NotContains(t, body, "a-b", "a member reads another project's name")
	written, err := os.ReadFile(filepath.Join(root, "projects", "a_b.yaml"))
	require.NoError(t, err)
	require.NotContains(t, string(written), "imap.example.com")
	require.Zero(t, prober.calls, "the password was tried before the refusal")

	require.Contains(t, save("other"), "Saved")
	require.Equal(t, "second", creds.values["EMAIL_IMAP_PASSWORD_OTHER"])
}
