package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1551: a fault in another project's file refused every save. A fault
// that the edit itself adds is still refused.
func TestProjectConfigSave1551_AnotherProjectsFaultDoesNotRefuseASave(t *testing.T) {
	root := writeUIRegistryFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "broken.yaml"),
		[]byte("projectId: broken\nswarmId: swarm-1\ndefaultWorkflowId: missing\n"), 0o600))
	reg := registry.New()
	warnings, err := reg.LoadUsable(root)
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	server := NewServer(WithProjectRegistry(reg), WithConfigReloader(&mockConfigReloader{}))
	path := filepath.Join(root, "projects", "project-1.yaml")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	save := func(content string) *httptest.ResponseRecorder {
		form := url.Values{"content": {content}}
		req := withAdminUI(httptest.NewRequest(http.MethodPost, "/projects/project-1/config", strings.NewReader(form.Encode())))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		server.ProjectConfigSave(rec, req, "project-1")
		return rec
	}

	bad := save(string(before) + "\nmissions:\n  workflows: [no-such-workflow]\n")
	assert.Equal(t, http.StatusBadRequest, bad.Code)
	assert.Contains(t, bad.Body.String(), "no-such-workflow")
	assert.NotContains(t, bad.Body.String(), "&#39;broken&#39;", "the other project's fault is not this save's")

	good := strings.Replace(string(before), "displayName: Project One", "displayName: Renamed", 1)
	assert.Equal(t, http.StatusOK, save(good).Code)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, good, string(after))
}
