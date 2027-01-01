package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// communityServer1387 is wired as container_http.go wires Community: the
// operator's key arrives through WithAdminClassKeys only. The key repository
// answers every key with the same stored row, bound to proj-a without
// allow_push, so no refusal below is only "unknown key".
func communityServer1387(cfg *config.Config) *Server {
	return NewServer(
		WithLogger(zerolog.Nop()),
		WithConfig(cfg),
		WithAdminClassKeys(cfg.Admin),
		WithAPIKeyRepository(fakeKeyRepo{key: &persistence.APIKey{ID: "k-1", Name: "k", ProjectID: "proj-a"}}),
	)
}

func communityConfig1387() *config.Config {
	cfg := &config.Config{}
	cfg.API.AuthEnabled = true
	cfg.API.APIKeys = []string{"sk-plain"}
	cfg.Metrics.RequireAdmin = true
	cfg.Admin = config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-operator"}}
	return cfg
}

// GitHub #1387 (found by review, 2026-12-25): /metrics asked the admin
// surface's key list, which Community never fills, so the operator's admin key
// got 401 there although the settings reference says it works.
func TestMetrics_OperatorKeyInCommunity_1387(t *testing.T) {
	get := func(cfg *config.Config, key string) int {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		rec := httptest.NewRecorder()
		SetupRoutes(communityServer1387(cfg), cfg).ServeHTTP(rec, req)
		return rec.Code
	}
	cfg := communityConfig1387()
	require.Equal(t, http.StatusOK, get(cfg, "sk-operator"), "the operator's admin key")
	assert.Equal(t, http.StatusUnauthorized, get(cfg, ""), "no key")
	assert.Equal(t, http.StatusUnauthorized, get(cfg, "sk-plain"), "a configured key that is not an admin key")
	assert.Equal(t, http.StatusUnauthorized, get(cfg, "sk-project"), "a stored key limited to a project")

	scraped := communityConfig1387()
	scraped.Metrics.ScrapeToken = "sk-scrape"
	assert.Equal(t, http.StatusOK, get(scraped, "sk-scrape"), "the scrape token still works")
	assert.Equal(t, http.StatusOK, get(scraped, "sk-operator"), "beside the scrape token")
	assert.Equal(t, http.StatusUnauthorized, get(scraped, "sk-plain"))

	off := communityConfig1387()
	off.Admin.Enabled = false
	assert.Equal(t, http.StatusUnauthorized, get(off, "sk-operator"), "admin.enabled: false turns the key off")
}

// GitHub #1387, decided: git over HTTPS does not widen who can push. In
// Community a key in admin.allowed_keys is an ordinary git credential: its own
// project only, and a push needs allow_push. This passes before and after the
// /metrics fix; it holds the line when someone unifies the two checks.
func TestGitHTTP_OperatorKeyInCommunityStaysAnOrdinaryKey_1387(t *testing.T) {
	cfg := communityConfig1387()
	// proj-b exists, so a 404 for it is the refusal and not a missing repository.
	cfg.Runtime.ProjectWorkspacePath = t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(cfg.Runtime.ProjectWorkspacePath, "proj-b"), 0o755))
	mustGit(t, filepath.Join(cfg.Runtime.ProjectWorkspacePath, "proj-b"), "init")
	mux := http.NewServeMux()
	registerGitRoutes(mux, communityServer1387(cfg), true, config.NodeCapabilities{ServeAPI: true, RunWorkers: true})
	for path, want := range map[string]int{
		"/api/v1/git/proj-b.git/info/refs?service=git-upload-pack":  http.StatusNotFound,
		"/api/v1/git/proj-b.git/info/refs?service=git-receive-pack": http.StatusNotFound,
		"/api/v1/git/proj-a.git/info/refs?service=git-receive-pack": http.StatusForbidden,
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("operator", "sk-operator")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		assert.Equal(t, want, rec.Code, path)
	}
}
