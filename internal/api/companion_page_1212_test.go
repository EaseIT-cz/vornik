package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1212 (operations-api-contract-design.md §7.2.3c): the console's
// companion page opens to every signed-in user, and mints only what the API
// already allows. This drives the three routes the page calls through the
// real router with a project user's browser session: a key in the user's
// project, none in another, and the user's own key revoked (the design's
// open question, settled here). Found at: production (2026-12-21, the page
// was unreachable for anyone but a managed instance's owner).
func TestCompanionPage1212_AProjectUsersSessionMintsAndRevokesInItsProjectOnly(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{
		"companion-ana": {ID: "companion-ana"},
		"companion-bob": {ID: "companion-bob"},
	})
	srv.projectRegistry = reg
	srv.sessionBackend = &stubSessionBackend{token: "ana-session", projects: []string{"companion-ana"}, role: auth.RoleUser, sessID: "s1", userID: "ana"}
	cfg := &config.Config{}
	cfg.API.AuthEnabled = true
	h := NewRouter(srv, cfg).Handler()

	send := func(method, path string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost:8080"+path, bytes.NewReader(body))
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Origin", "http://localhost:8080")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "ana-session"})
		r.AddCookie(&http.Cookie{Name: authsession.CSRFCookieName, Value: authsession.CSRFToken("ana-session")})
		r.Header.Set("X-Vornik-CSRF", authsession.CSRFToken("ana-session"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	grant := func(project string) []byte {
		return []byte(`{"projectId":"` + project + `","clientKind":"claude-code","sessionLabel":"web 2026-12-21","memoryRead":true,"memoryWrite":true,"skillRead":true,"skillWrite":true,"budgetCapUsd":25}`)
	}

	rec := send(http.MethodPost, "/api/v1/companion/grant", grant("companion-bob"))
	require.Equal(t, http.StatusNotFound, rec.Code, "a grant in a project the session may not use: %s", rec.Body.String())

	rec = send(http.MethodPost, "/api/v1/companion/grant", grant("companion-ana"))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var out struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.True(t, strings.HasPrefix(out.Secret, "sk-vornik"))

	rec = send(http.MethodGet, "/api/v1/companion/keys?projectId=companion-ana", nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), out.ID)

	rec = send(http.MethodGet, "/api/v1/companion/keys?projectId=companion-bob", nil)
	require.Equal(t, http.StatusNotFound, rec.Code, "listing another project's keys: %s", rec.Body.String())

	// Another project's path cannot revoke this key (code review e639 F2).
	rec = send(http.MethodDelete, "/api/v1/projects/companion-bob/keys/"+out.ID, nil)
	require.GreaterOrEqual(t, rec.Code, 400, "revoking through another project's path: %d %s", rec.Code, rec.Body.String())
	keys, err := keyRepo.ListCompanionByProject(t.Context(), "companion-ana")
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.Nil(t, keys[0].RevokedAt, "a refused revoke left the key live")

	rec = send(http.MethodDelete, "/api/v1/projects/companion-ana/keys/"+out.ID, nil)
	require.Less(t, rec.Code, 300, "a project user revoking their own companion key: %d %s", rec.Code, rec.Body.String())
	keys, err = keyRepo.ListCompanionByProject(t.Context(), "companion-ana")
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.NotNil(t, keys[0].RevokedAt, "the key is revoked")
}
