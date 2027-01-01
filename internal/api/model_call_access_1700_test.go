package api

// GitHub #1700 (audit #1697): any signed-in account, also one still waiting
// for access, could call the installation's models with no project. The
// sign-in callback does give a first-time user a session (loginflow
// TestCallback_AwaitingAccess), so signing in once was enough. Found at:
// review; a user would observe it at the HTTP surface, so the tests go through
// the production router (NewRouter: AuthMiddleware, ProjectAuthMiddleware, the
// real handlers).
// Design: 2026-11-29-openai-chat-proxy-design.md, amendment 2026-12-31.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// modelRoutes1700 is every route that answers with a model, with a minimal
// valid body.
var modelRoutes1700 = map[string]string{
	"/v1/chat/completions":          `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
	"/api/v1/chat/completions":      `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
	"/v1/messages":                  `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`,
	"/api/v1/messages":              `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`,
	"/v1/messages/count_tokens":     `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
	"/api/v1/messages/count_tokens": `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
	"/v1/responses":                 `{"model":"m","input":"hi"}`,
	"/api/v1/responses":             `{"model":"m","input":"hi"}`,
	"/api/chat":                     `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`,
	"/api/generate":                 `{"model":"m","stream":false,"prompt":"hi"}`,
}

type modelRig1700 struct {
	h     http.Handler
	usage *recordingUsageRepo
	audit *stubChatAuditRepoAPI
	keys  persistence.APIKeyRepository
}

func newModelRig1700(t *testing.T, authOn bool, session *stubSessionBackend) modelRig1700 {
	t.Helper()
	r := modelRig1700{usage: &recordingUsageRepo{}, audit: newStubChatAuditRepoAPI(),
		keys: sqlite.NewAPIKeyRepository(sqlitetest.Memory(t).DB)}
	opts := []ServerOption{
		WithChatProvider(stubChatProviderWithUsage{model: "m", respModel: "m", promptToks: 10, completToks: 5}),
		WithLLMUsageRepository(r.usage), WithAPIKeyRepository(r.keys),
		WithAdminClassKeys(config.AdminConfig{Enabled: true, AllowedKeys: []string{"operator-key"}}),
	}
	if session != nil {
		opts = append(opts, WithServerSessionBackend(session))
	}
	srv := NewServer(opts...)
	srv.chatAuditRepo = r.audit
	srv.projectRegistry = registryOfModel1756("p1", "m")
	cfg := &config.Config{}
	cfg.API.AuthEnabled = authOn
	cfg.API.APIKeys = []string{"operator-key", "plain-static-key"}
	r.h = NewRouter(srv, cfg).Handler()
	return r
}

// mint stores a key of project p1 and returns its secret.
func (r modelRig1700) mint(t *testing.T, name, createdBy string) string {
	t.Helper()
	raw, err := apikey.Generate("p1")
	require.NoError(t, err)
	require.NoError(t, r.keys.Create(context.Background(), &persistence.APIKey{
		ID: persistence.GenerateID("akey"), ProjectID: "p1", Name: name,
		KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw),
		CreatedBy: createdBy, CreatedAt: time.Now().UTC(),
	}))
	return raw
}

// call sends one request; bearer "" sends the session cookie instead.
func (r modelRig1700) call(path, bearer string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(modelRoutes1700[path]))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else {
		req.AddCookie(&http.Cookie{Name: "vornik_session", Value: "good"})
		req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("good"))
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	return rec
}

func (r modelRig1700) usageRows() []persistence.TaskLLMUsage {
	r.usage.mu.Lock()
	defer r.usage.mu.Unlock()
	return append([]persistence.TaskLLMUsage(nil), r.usage.rows...)
}

func session1700(role string, projects ...string) *stubSessionBackend {
	return &stubSessionBackend{token: "good", projects: projects, role: role, sessID: "s", userID: "u"}
}

func TestModelAccess1700_WhoMayCall(t *testing.T) {
	project := func(p string) map[string]string { return map[string]string{"X-Vornik-Project-ID": p} }
	for name, tc := range map[string]struct {
		session *stubSessionBackend
		bearer  string
		headers map[string]string
		status  int
		says    string
	}{
		"waiting for access":                      {session: session1700("user"), status: 403, says: "need access to a project"},
		"waiting for access, names a project":     {session: session1700("user"), headers: project("p1"), status: 403},
		"one project, no header":                  {session: session1700("user", "p1"), status: 200},
		"one project, named":                      {session: session1700("user", "p1"), headers: project("p1"), status: 200},
		"one project, names another":              {session: session1700("user", "p1"), headers: project("p2"), status: 403},
		"two projects, no header":                 {session: session1700("user", "p1", "p2"), status: 400, says: "X-Vornik-Project-ID"},
		"two projects, one named":                 {session: session1700("user", "p1", "p2"), headers: project("p2"), status: 200},
		"every project":                           {session: session1700("user", "*"), status: 200},
		"administrator's session":                 {session: session1700("admin", "*"), status: 200},
		"operator's key":                          {bearer: "operator-key", status: 200},
		"static key for every project":            {bearer: "plain-static-key", status: 200},
		"static key for every project, names one": {bearer: "plain-static-key", headers: project("p1"), status: 200},
	} {
		t.Run(name, func(t *testing.T) {
			r := newModelRig1700(t, true, tc.session)
			for path := range modelRoutes1700 {
				rec := r.call(path, tc.bearer, tc.headers)
				require.Equal(t, tc.status, rec.Code, "%s: %s", path, rec.Body.String())
				if tc.says != "" {
					require.Regexp(t, tc.says, rec.Body.String(), path)
				}
			}
			if tc.status != 200 {
				time.Sleep(20 * time.Millisecond) // the recorders run after the reply
				require.Empty(t, r.usageRows(), "a refused call reached the provider")
			}
		})
	}
}

func TestModelAccess1700_ProjectKeysAndAuthOffStillWork(t *testing.T) {
	for _, authOn := range []bool{true, false} {
		r := newModelRig1700(t, authOn, nil)
		laptop := r.mint(t, "laptop", "operator")
		agent := r.mint(t, persistence.TaskKeyNamePrefix+"t1", executorKeyCreator)
		for path := range modelRoutes1700 {
			require.Equal(t, 200, r.call(path, laptop, nil).Code, "project key on %s, auth %v", path, authOn)
			if IsAgentRoute(path) {
				rec := r.call(path, agent, map[string]string{"X-Vornik-Project-ID": "p1", "X-Vornik-Task-ID": "t1"})
				require.Equal(t, 200, rec.Code, "agent on %s, auth %v: %s", path, authOn, rec.Body.String())
			}
			if !authOn {
				require.Equal(t, 200, r.call(path, "anything", nil).Code, "single-user install on %s", path)
			}
		}
	}
}

// A call that names no project is paid by the one the caller holds, not by the
// shared "_external" bucket, which no project's limit counts.
func TestModelAccess1700_TheOnlyProjectPays(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/messages", "/v1/responses", "/api/chat", "/api/generate"} {
		r := newModelRig1700(t, true, session1700("user", "p1"))
		require.Equal(t, 200, r.call(path, "", nil).Code)
		require.Eventually(t, func() bool { return len(r.usageRows()) == 1 }, 5*time.Second, 5*time.Millisecond, path)
		require.Equal(t, "p1", r.usageRows()[0].ProjectID, path)
	}
}

// An identity of a backend this rule does not know is refused, and naming a
// project in the header does not help it: it holds none.
func TestModelAccess1700_AnUnknownIdentityIsRefusedWhateverItNames(t *testing.T) {
	s := NewServer()
	for _, project := range []string{"", "p1"} {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		r = r.WithContext(context.WithValue(r.Context(), identityKey, &auth.Identity{Backend: "added-later"}))
		if project != "" {
			r.Header.Set("X-Vornik-Project-ID", project)
		}
		rec := httptest.NewRecorder()
		if s.authorizeModelCall(rec, r, respondError) || rec.Code != http.StatusForbidden {
			t.Errorf("SECURITY: project %q: status %d, want a refusal with 403", project, rec.Code)
		}
	}
}
