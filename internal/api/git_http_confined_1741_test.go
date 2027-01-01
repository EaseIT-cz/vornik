package api

// GitHub #1741 (security audit #1697): git over HTTPS reads the key of the
// request itself. When a session cookie came along, AuthMiddleware took the
// session and never judged the key, so a companion key, an agent's key, a key
// limited to workflows and the key of a disabled owner cloned the project's
// workspace. Alone, each of them is refused.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/ratelimit"
)

const project1741 = "proj_1741"

// The callers of the audit, through the production router: every key may push,
// so the only thing that can stop it is what it is.
func TestGitHTTP1741_AConfinedKeyStaysConfinedBesideASession(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, project1741)
	mustGit(t, "", "init", "-q", repo)
	gitWriteFile(t, filepath.Join(repo, "f.txt"), "hello")
	mustGit(t, repo, "-c", "user.email=a@b.c", "-c", "user.name=t", "add", "-A")
	mustGit(t, repo, "-c", "user.email=a@b.c", "-c", "user.name=t", "commit", "-q", "-m", "init")

	db := sqlitetest.Memory(t)
	keys := sqlite.NewAPIKeyRepository(db.DB)
	mint := func(project, id string, shape func(*persistence.APIKey)) string {
		raw, err := apikey.Generate(project)
		require.NoError(t, err)
		row := &persistence.APIKey{ID: id, ProjectID: project, Name: "laptop " + id, AllowPush: true,
			KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw), CreatedAt: time.Now().UTC()}
		if shape != nil {
			shape(row)
		}
		require.NoError(t, keys.Create(ctx, row))
		return raw
	}
	owner := func(user, key string, disabled bool) {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		var at any
		if disabled {
			at = now
		}
		_, err := db.ExecContext(ctx, `INSERT INTO users (id, display_name, created_at, disabled_at) VALUES (?, ?, ?, ?)`, user, user, now, at)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO user_identities (id, user_id, channel, external_id, created_at) VALUES (?, ?, 'api_key', ?, ?)`, "idn-"+user, user, key, now)
		require.NoError(t, err)
	}

	srv := newTestServerWithWorkspaceRoot(t, root)
	srv.logger = zerolog.Nop()
	srv.apiKeyRepo = keys
	srv.adminAuditRepo = &fakeAdminAuditRepo{}
	srv.accounts = authz.NewAccounts(sqlite.NewIdentityRepository(db.DB), nil)
	srv.apiKeyLimiter = ratelimit.NewAPIKeyLimiter()
	// A person of another project: the cookie must add nothing.
	srv.sessionBackend = &stubSessionBackend{token: "s-1741", projects: []string{"elsewhere"}, role: "user", sessID: "s", userID: "u"}
	cfg := minimalConfigWithWorkspace(root)
	cfg.API.AuthEnabled = true
	h := NewRouter(srv, cfg).Handler()
	do := func(service, bearer string, cookie bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/git/"+project1741+".git/info/refs?service="+service, nil)
		if bearer != "" {
			req.SetBasicAuth("git", bearer)
		}
		if cookie {
			req.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "s-1741"})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	refused := map[string]struct {
		key  string
		want int
		code string
	}{
		"companion":                    {mint(project1741, "k-co", func(k *persistence.APIKey) { k.ClientKind = "claude-code" }), http.StatusForbidden, "FORBIDDEN"},
		"companion of another project": {mint("proj_other", "k-co2", func(k *persistence.APIKey) { k.ClientKind = "codex" }), http.StatusForbidden, "FORBIDDEN"},
		"agent task":                   {mint(project1741, "k-ag", func(k *persistence.APIKey) { k.Name = "agent:task_task_1" }), http.StatusForbidden, "AGENT_KEY_NOT_OPERATOR"},
		"agent, warm":                  {mint(project1741, "k-wa", func(k *persistence.APIKey) { k.Name = "agent:warm_p:coder" }), http.StatusForbidden, "AGENT_KEY_NOT_OPERATOR"},
		"preview":                      {mint(project1741, "k-pr", func(k *persistence.APIKey) { k.Name = "agent:task_preview_1" }), http.StatusForbidden, "PREVIEW_NOT_RUNNING"},
		"A2A caller":                   {mint(project1741, "k-a2a", func(k *persistence.APIKey) { k.AllowedWorkflows = []string{"wf"} }), http.StatusForbidden, "KEY_WORKFLOW_SCOPED"},
		"disabled owner":               {mint(project1741, "k-dis", nil), http.StatusUnauthorized, "UNAUTHORIZED"},
		"owner without the project":    {mint(project1741, "k-lost", nil), http.StatusUnauthorized, "UNAUTHORIZED"},
	}
	owner("ana", "k-dis", true)
	owner("ben", "k-lost", false)
	for name, c := range refused {
		for _, service := range []string{"git-upload-pack", "git-receive-pack"} {
			for _, cookie := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/cookie=%v", name, service, cookie), func(t *testing.T) {
					rec := do(service, c.key, cookie)
					require.Equal(t, c.want, rec.Code, "SECURITY: %s", rec.Body.String())
					require.Contains(t, rec.Body.String(), `"`+c.code+`"`)
				})
			}
		}
	}

	plain := mint(project1741, "k-plain", nil)
	readOnly := mint(project1741, "k-ro", func(k *persistence.APIKey) { k.AllowPush = false })
	foreign := mint("proj_other", "k-foreign", nil)
	for _, cookie := range []bool{false, true} {
		t.Run(fmt.Sprintf("allowed/cookie=%v", cookie), func(t *testing.T) {
			for _, service := range []string{"git-upload-pack", "git-receive-pack"} {
				rec := do(service, plain, cookie)
				require.Equal(t, http.StatusOK, rec.Code, "%s: %s", service, rec.Body.String())
			}
			require.Equal(t, http.StatusOK, do("git-upload-pack", readOnly, cookie).Code)
			require.Equal(t, http.StatusForbidden, do("git-receive-pack", readOnly, cookie).Code)
			require.Equal(t, http.StatusNotFound, do("git-upload-pack", foreign, cookie).Code)
		})
	}
	require.Equal(t, http.StatusUnauthorized, do("git-upload-pack", "", true).Code, "a session alone is no git credential")

	now := time.Now()
	restore := rateLimitNow
	rateLimitNow = func() time.Time { return now }
	t.Cleanup(func() { rateLimitNow = restore })
	// A key's own rate limit counts each request once, with and without a cookie.
	one, two := 1, 2
	for _, cookie := range []bool{false, true} {
		limited := mint(project1741, fmt.Sprintf("k-limit-%v", cookie), func(k *persistence.APIKey) { k.RateLimitRPS, k.RateLimitBurst = &one, &two })
		codes := []int{do("git-upload-pack", limited, cookie).Code, do("git-upload-pack", limited, cookie).Code, do("git-upload-pack", limited, cookie).Code}
		require.Equal(t, []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests}, codes, "cookie=%v", cookie)
	}
}
