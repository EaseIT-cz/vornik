package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

const endpointKey819 = "abcdefghijklmnopqrstuvwxyz0123456789ABCD"

func endpointsConfig819() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Chat.Router.Endpoints = map[string]config.ChatEndpointConfig{
		"gpu-box": {Endpoint: "http://192.0.2.10:8080/v1", Model: "unpriced-819"},
		"hosted":  {Endpoint: "https://api.example.com/v1", APIKey: endpointKey819},
	}
	return cfg
}

// `vornikctl config show` names each endpoint and never prints its key
// (GitHub #819), in the plain and in the provenance view.
func TestGetConfig_NamedEndpointsShownWithoutTheirKeys819(t *testing.T) {
	cfg := endpointsConfig819()
	prov := &config.Provenance{Path: "config.yaml", Values: map[string]config.ValueOrigin{
		"chat.router.endpoints": {Origin: config.OriginFile, Source: "config.yaml"},
	}}
	var holder config.SnapshotHolder
	holder.Store(cfg, prov)
	s := NewServer(WithLogger(zerolog.Nop()), WithConfig(cfg), WithConfigSnapshot(&holder))
	for _, url := range []string{"/api/v1/config", "/api/v1/config?provenance=true"} {
		rec := httptest.NewRecorder()
		s.GetConfig(rec, authDisabledReq(httptest.NewRequest(http.MethodGet, url, nil)))
		require.Equal(t, http.StatusOK, rec.Code)
		body := rec.Body.String()
		assert.Contains(t, body, "gpu-box", url)
		assert.Contains(t, body, "http://192.0.2.10:8080/v1", url)
		assert.NotContains(t, body, endpointKey819, url)
	}
}

// The doctor's configuration checks read every named endpoint and name it by
// its config key (GitHub #819).
func TestDoctor_NamesTheEndpoint819(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	write := func(key string) {
		body := "chat:\n  router:\n    endpoints:\n      hosted: {api_key: \"" + key + "\"}\n"
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	h := &DoctorHandlers{configPath: path}
	h.SetServerConfig(endpointsConfig819())
	assert.Equal(t, "unpriced-819", h.modelRefs["chat.router.endpoints.gpu-box.model"])

	write(endpointKey819)
	pasted := h.checkConfigSecretHygiene()
	assert.Contains(t, strings.Join(pasted.Items, "\n"), "chat.router.endpoints.hosted.api_key")
	assert.NotContains(t, strings.Join(pasted.Items, "\n"), endpointKey819)

	// A key read from the environment is not a pasted one.
	write("${HOSTED_KEY}")
	assert.NotContains(t, strings.Join(h.checkConfigSecretHygiene().Items, "\n"), "chat.router.endpoints")

	var found bool
	for _, r := range h.secretRefs {
		found = found || r == secretRef{"chat.router.endpoints.hosted.api_key", "LLM provider", endpointKey819}
	}
	assert.True(t, found, "the shared-credential check reads the endpoint's key")
}

// The output-cap check tells the operator the endpoint's own setting.
func TestRoleOutputCap_NamesTheEndpointsSetting819(t *testing.T) {
	items, _ := roleOutputCapFindings([]*registry.Swarm{{ID: "s", Roles: []registry.SwarmRole{{Name: "r", Model: "a", ModelFallback: "gpu-box/m"}}}},
		roleCapInputs{base: 16384,
			routeOf:  func(string) string { return "http:gpu-box" },
			routeCap: func(string) int { return 4096 },
		})
	require.Len(t, items, 1)
	assert.Contains(t, items[0], "chat.router.endpoints.gpu-box.max_tokens")
}
