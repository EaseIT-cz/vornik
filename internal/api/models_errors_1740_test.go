package api

// GitHub #1740 (security audit #1697): GET /api/v1/models gave every signed-in
// caller the providers' error texts (an internal address, a gateway's 401 body)
// and the path of the price list on the host.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

const (
	providerError1740 = "dial tcp gateway.internal.example:4000: connection refused"
	pricingPath1740   = "/srv/vornik-1740/pricing.yaml"
	adminKey1740      = "sk-admin-1740"
	staticKey1740     = "sk-static-1740"
)

type brokenLister1740 struct{ openaiStub }

func (brokenLister1740) ListModels(context.Context) ([]chat.ModelInfo, error) {
	return nil, errors.New(providerError1740)
}

func TestModels1740_OnlyAnOperatorReadsProviderErrorsAndThePricePath(t *testing.T) {
	keys := sqlite.NewAPIKeyRepository(sqlitetest.Memory(t).DB)
	projectKey, err := apikey.Generate("proj-a")
	require.NoError(t, err)
	require.NoError(t, keys.Create(context.Background(), &persistence.APIKey{
		ID: "akey-1740", ProjectID: "proj-a", Name: "laptop", KeyHash: apikey.Hash(projectKey),
		KeyPrefix: apikey.DisplayPrefix(projectKey), CreatedAt: time.Now().UTC(),
	}))
	call := func(t *testing.T, authOn bool, role string, bearer string) (map[string]string, string, string) {
		t.Helper()
		srv := NewServer(WithAPIKeyRepository(keys), WithPricingPath(pricingPath1740),
			WithChatProvider(brokenLister1740{openaiStub{model: "x"}}))
		srv.logger = zerolog.Nop()
		srv.sessionBackend = &stubSessionBackend{token: "cookie-1740", projects: []string{"proj-a"}, role: role, sessID: "s", userID: "u"}
		cfg := &config.Config{}
		cfg.API.AuthEnabled = authOn
		cfg.API.APIKeys = []string{staticKey1740}
		cfg.Admin.Enabled = true
		cfg.Admin.AllowedKeys = []string{adminKey1740}
		cfg.API.APIKeys = append(cfg.API.APIKeys, adminKey1740)
		srv.adminConfig = cfg.Admin
		req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if role != "" {
			req.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "cookie-1740"})
		}
		rec := httptest.NewRecorder()
		NewRouter(srv, cfg).Handler().ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var got modelsResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		return got.Errors, got.PricingPath, rec.Body.String()
	}

	for name, c := range map[string]struct {
		authOn       bool
		role, bearer string
	}{
		"auth off":      {false, "", ""},
		"admin key":     {true, "", adminKey1740},
		"admin session": {true, "admin", ""},
	} {
		t.Run("operator/"+name, func(t *testing.T) {
			errs, path, _ := call(t, c.authOn, c.role, c.bearer)
			require.Len(t, errs, 1)
			for _, text := range errs {
				require.Contains(t, text, providerError1740)
			}
			require.Equal(t, pricingPath1740, path)
		})
	}
	for name, c := range map[string]struct{ role, bearer string }{
		"project key":          {"", projectKey},
		"unscoped static key":  {"", staticKey1740},
		"project session":      {"user", ""},
		"tenant admin session": {"tenant_admin", ""},
	} {
		t.Run("other/"+name, func(t *testing.T) {
			errs, path, body := call(t, true, c.role, c.bearer)
			require.Len(t, errs, 1, "which provider failed is still said")
			for provider, text := range errs {
				require.NotEmpty(t, provider)
				require.Equal(t, modelListFailedText, text)
			}
			require.Empty(t, path)
			require.NotContains(t, body, "gateway.internal")
			require.NotContains(t, body, pricingPath1740)
		})
	}
}
