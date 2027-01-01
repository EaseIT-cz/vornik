package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

const (
	adminKey1699  = "sk-vornik-operator-1699admin0123456789abcdef"
	staticKey1699 = "sk-vornik-script-1699plain0123456789abcdef"
	project1699   = "companion-ana"
)

// rig1699 is the production router over one project. do sends a request as one
// of the callers: a session role (with the session's projects), "admin-key",
// "static-key" (an unscoped key that is not in admin.allowed_keys) or
// "auth-off".
type rig1699 struct {
	srv     *Server
	keys    *memAPIKeyRepo
	backend *stubSessionBackend
	h, open http.Handler
}

func newRig1699(t *testing.T) *rig1699 {
	t.Helper()
	srv, keys, _ := newCompanionMCPServer(t)
	srv.logger = zerolog.Nop()
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{project1699: {ID: project1699}, "other": {ID: "other"}})
	srv.projectRegistry = reg
	srv.adminAuditRepo = &stubAdminAuditRepo{}
	rig := &rig1699{srv: srv, keys: keys, backend: &stubSessionBackend{token: "s-1699", sessID: "s1"}}
	srv.sessionBackend = rig.backend
	cfg := &config.Config{}
	cfg.API.APIKeys = []string{adminKey1699, staticKey1699}
	cfg.Admin = config.AdminConfig{Enabled: true, AllowedKeys: []string{adminKey1699}}
	srv.adminClassKeys = cfg.Admin
	rig.open = NewRouter(srv, cfg).Handler()
	on := *cfg
	on.API.AuthEnabled = true
	rig.h = NewRouter(srv, &on).Handler()
	return rig
}

func (g *rig1699) do(caller, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost:8080"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	h := g.h
	session := func(role, user string, projects ...string) {
		g.backend.role, g.backend.userID, g.backend.projects = role, user, projects
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Origin", "http://localhost:8080")
		r.Header.Set("X-Vornik-CSRF", authsession.CSRFToken("s-1699"))
		r.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "s-1699"})
		r.AddCookie(&http.Cookie{Name: authsession.CSRFCookieName, Value: authsession.CSRFToken("s-1699")})
	}
	switch caller {
	case "member":
		session(auth.RoleUser, "ana", project1699)
	case "other member":
		session(auth.RoleUser, "bob", project1699)
	case "member of every project":
		session(auth.RoleUser, "eve", "*")
	case "instance owner":
		session(auth.RoleTenantAdmin, "owner", "*")
	case "administrator":
		session(auth.RoleAdmin, "root", "*")
	case "admin-key":
		r.Header.Set("Authorization", "Bearer "+adminKey1699)
	case "static-key":
		r.Header.Set("Authorization", "Bearer "+staticKey1699)
	case "auth-off":
		h = g.open
	default:
		panic("unknown caller " + caller)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func (g *rig1699) grant(caller, extra string) *httptest.ResponseRecorder {
	return g.do(caller, http.MethodPost, "/api/v1/companion/grant",
		`{"projectId":"`+project1699+`","clientKind":"claude-code","skillRead":true,"skillWrite":true`+extra+`}`)
}

func id1699(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	raw, _ := io.ReadAll(rec.Body)
	require.Equal(t, http.StatusCreated, rec.Code, string(raw))
	var out struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(raw, &out))
	return out.ID
}

// GitHub #1699 (audit #1697): the companion grant checked only the project, so
// a project member gave themselves skill_admin, and with it approved a global
// skill that every project's agents read. Only an administrator grants it.
func TestCompanionGrant1699_OnlyAnAdministratorGrantsSkillAdmin(t *testing.T) {
	for _, caller := range []string{"member", "member of every project", "instance owner", "static-key"} {
		g := newRig1699(t)
		rec := g.grant(caller, `,"skillAdmin":true`)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", caller, rec.Body.String())
		require.Contains(t, rec.Body.String(), "OPERATOR_CAPABILITY_REQUIRED", caller)
		require.Empty(t, g.keys.rows, "%s: a refused grant made a key", caller)
		// The same caller still connects an assistant without it.
		require.Equal(t, http.StatusCreated, g.grant(caller, "").Code, caller)
	}
	for _, caller := range []string{"administrator", "admin-key", "auth-off"} {
		g := newRig1699(t)
		id1699(t, g.grant(caller, `,"skillAdmin":true`))
		require.True(t, g.keys.rows[0].SkillAdmin, caller)
	}
}

func (g *rig1699) key(t *testing.T, id string) *persistence.APIKey {
	t.Helper()
	k, err := g.keys.GetByID(t.Context(), id)
	require.NoError(t, err)
	return k
}

// GitHub #1714 (audit #1697): the REST key routes asked only for access to the
// project, so a member made, rotated, widened and revoked any key of it. The
// console refused them each of these since 2026-06-10.
func TestProjectKeys1714_OnlyAnAdministratorChangesThem(t *testing.T) {
	base := "/api/v1/projects/" + project1699 + "/keys"
	seed := func(t *testing.T) *rig1699 {
		g := newRig1699(t)
		past := time.Now().Add(-time.Hour)
		for _, k := range []*persistence.APIKey{
			{ID: "akey-ops", Name: "ops", CreatedBy: "static"},
			{ID: "akey-ops-companion", Name: "ops companion", CreatedBy: "console:root", ClientKind: "claude-code", SkillAdmin: true},
			{ID: "akey-dead", Name: "dead", CreatedBy: "static", RevokedAt: &past},
		} {
			k.ProjectID, k.KeyHash = project1699, "hash-"+k.ID
			require.NoError(t, g.keys.Create(t.Context(), k))
		}
		return g
	}
	calls := []struct {
		name, method, path, body string
		want                     int
	}{
		{"create", http.MethodPost, base, `{"name":"x"}`, http.StatusCreated},
		{"rotate", http.MethodPost, base + "/akey-ops/rotate", "", http.StatusCreated},
		{"rotate a skill_admin key", http.MethodPost, base + "/akey-ops-companion/rotate", "", http.StatusCreated},
		{"allow push", http.MethodPut, base + "/akey-ops/allow-push", `{"allow_push":true}`, http.StatusOK},
		{"workflows", http.MethodPut, base + "/akey-ops/workflows", `{"allowed_workflows":[]}`, http.StatusOK},
		{"cap", http.MethodPut, base + "/akey-ops/budget", `{"budgetCapUsd":null}`, http.StatusOK},
		{"cap of a companion key", http.MethodPut, base + "/akey-ops-companion/budget", `{"budgetCapUsd":9}`, http.StatusOK},
		{"remove", http.MethodPost, base + "/akey-dead/remove", "", http.StatusOK},
		{"revoke", http.MethodDelete, base + "/akey-ops", "", http.StatusNoContent},
		{"revoke a companion key", http.MethodDelete, base + "/akey-ops-companion", "", http.StatusNoContent},
	}
	for _, c := range calls {
		for _, caller := range []string{"member", "member of every project", "static-key"} {
			g := seed(t)
			before, err := json.Marshal(g.keys.rows)
			require.NoError(t, err)
			rec := g.do(caller, c.method, c.path, c.body)
			require.Equal(t, http.StatusForbidden, rec.Code, "%s by %s: %s", c.name, caller, rec.Body.String())
			after, err := json.Marshal(g.keys.rows)
			require.NoError(t, err)
			require.JSONEq(t, string(before), string(after), "%s by %s changed a key", c.name, caller)
		}
		// The managed instance's owner has the console's keys page (#754).
		for _, caller := range []string{"administrator", "admin-key", "auth-off", "instance owner"} {
			rec := seed(t).do(caller, c.method, c.path, c.body)
			require.Equal(t, c.want, rec.Code, "%s by %s: %s", c.name, caller, rec.Body.String())
		}
	}
	// A member still reads the list.
	require.Equal(t, http.StatusOK, seed(t).do("member", http.MethodGet, base, "").Code)
}

// A member keeps what #1212 gave them: the companion key they made is theirs to
// cap and revoke, and nobody else's. The row names them, not "static".
func TestProjectKeys1714_AMemberManagesTheCompanionKeyTheyMade(t *testing.T) {
	for _, maker := range []string{"member", "static-key"} {
		g := newRig1699(t)
		id := id1699(t, g.grant(maker, ""))
		path := "/api/v1/projects/" + project1699 + "/keys/" + id
		if maker == "member" {
			require.Equal(t, "console:ana", g.key(t, id).CreatedBy)
		}
		manages := func(caller string) bool {
			rec := g.do(caller, http.MethodGet, "/api/v1/companion/keys?projectId="+project1699, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			return strings.Contains(rec.Body.String(), `"mayManage":true`)
		}
		require.False(t, manages("other member"))
		require.Equal(t, http.StatusForbidden, g.do("other member", http.MethodPut, path+"/budget", `{"budgetCapUsd":9}`).Code)
		require.Equal(t, http.StatusForbidden, g.do("other member", http.MethodDelete, path, "").Code)
		require.Nil(t, g.key(t, id).RevokedAt)

		require.True(t, manages(maker))
		require.Equal(t, http.StatusOK, g.do(maker, http.MethodPut, path+"/budget", `{"budgetCapUsd":9}`).Code)
		require.Equal(t, http.StatusForbidden, g.do(maker, http.MethodPut, path+"/allow-push", `{"allow_push":true}`).Code)
		require.Equal(t, http.StatusNoContent, g.do(maker, http.MethodDelete, path, "").Code)
	}
}

// A trust lets a workflow act as the key it names, and an app's grant is part
// of the key: both are changed by who may manage the key.
func TestProjectKeys1714_ATrustOnSomebodyElsesKeyIsRefused(t *testing.T) {
	g := newRig1699(t)
	db := sqlitetest.Memory(t).DB // a trust's project is read through its key
	g.srv.oidcTrusts, g.srv.apiKeyRepo = sqlite.NewCompanionOIDCTrustRepository(db), sqlite.NewAPIKeyRepository(db)
	trust := func(caller, key string) *httptest.ResponseRecorder {
		return g.do(caller, http.MethodPost, "/api/v1/companion/trusts", `{"projectId":"`+project1699+`","keyId":"`+key+`","repository":"acme/app",
			"repositoryId":4242,"ref":"refs/heads/main","workflow":".github/workflows/x.yml","audience":"https://vornik.example.org"}`)
	}
	untrust := func(caller, id string) int {
		return g.do(caller, http.MethodDelete, "/api/v1/companion/trusts?projectId="+project1699+"&id="+id, "").Code
	}
	ops := id1699(t, g.grant("administrator", `,"skillAdmin":true`))
	require.Equal(t, http.StatusForbidden, trust("member", ops).Code)
	opsTrust := id1699(t, trust("administrator", ops))
	require.Equal(t, http.StatusForbidden, untrust("member", opsTrust))
	require.Equal(t, http.StatusNoContent, untrust("administrator", opsTrust))

	own := id1699(t, g.grant("member", ""))
	ownTrust := id1699(t, trust("member", own))
	require.Equal(t, http.StatusForbidden, untrust("other member", ownTrust))
	require.Equal(t, http.StatusNoContent, untrust("member", ownTrust))
	require.Equal(t, http.StatusNotFound, untrust("member", "ktrust_none"))
}

// A member's companion key is tied to their account, so it stops with the
// account or its access; an administrator's is not. A key that cannot be tied
// is revoked, not handed out.
func TestCompanionGrant1714_AMembersKeyIsTiedToTheirAccount(t *testing.T) {
	g := newRig1699(t)
	people := newAccountsStubRepo()
	for _, id := range []string{"ana", "root"} {
		people.users[id] = &persistence.User{ID: id, DisplayName: id}
	}
	g.srv.accounts = authz.NewAccounts(people, &accountsStubAudit{}).WithAPIKeys(g.keys)
	owner := func(key string) string {
		a, err := g.srv.accounts.KeyOwnerAccess(t.Context(), key)
		require.NoError(t, err)
		return a.UserID
	}
	require.Equal(t, "ana", owner(id1699(t, g.grant("member", ""))))
	require.Empty(t, owner(id1699(t, g.grant("administrator", ""))))

	delete(people.users, "ana")
	rec := g.grant("member", "")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "sk-vornik")
	require.NotNil(t, g.keys.rows[len(g.keys.rows)-1].RevokedAt)
}
