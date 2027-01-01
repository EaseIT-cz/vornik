package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/config"
)

const base1164 = "# keep me\nmemory:\n  enabled: false\napi:\n  auth_enabled: false\n"

func connect1164(t *testing.T, cfg string, enterprise bool, body map[string]any) (*httptest.ResponseRecorder, config.CompanionOAuthConfig, string, *Server) {
	t.Helper()
	srv, configPath, _ := newMemoryCommitServer(t, stubMemoryValidator{})
	srv.config = &config.Config{}
	srv.projectRegistry = seedRegistry(t)
	if enterprise {
		srv.oauthMembers = &identities673{bound: map[string]string{}}
	}
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	NewRouter(srv, &config.Config{}).Handler().ServeHTTP(rec, memReq(t, "/api/v1/setup/connect-apps", string(b)))
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Companion struct {
			OAuth config.CompanionOAuthConfig `yaml:"oauth"`
		} `yaml:"companion"`
	}
	if err := yaml.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return rec, got.Companion.OAuth, string(raw), srv
}

func project1164(t *testing.T) (id string, workflows []string) {
	t.Helper()
	reg := seedRegistry(t)
	for _, p := range reg.ListProjects() {
		if w := reg.WorkflowsUsedBy(p); len(w) > 0 {
			return p.ID, w
		}
	}
	t.Fatal("the fixture has no project with a workflow")
	return "", nil
}

// GitHub #1164 (found at production, demo instance, 2026-12-18): nothing in
// setup turned app sign-in on, so Claude found no sign-in service.
func TestSetupApps1164_WritesWhatWasChosen(t *testing.T) {
	project, workflows := project1164(t)
	kept := base1164 + "companion:\n  oauth:\n    member_default:\n      project: by-hand\n      workflows: [only-this]\n      budget_usd: 2\n"
	for name, c := range map[string]struct {
		cfg        string
		enterprise bool
		body       map[string]any
		want       *config.CompanionOAuthMemberDefault
	}{
		"memory only": {base1164, true, map[string]any{"project_id": project, "remember": true, "budget_usd": 50},
			&config.CompanionOAuthMemberDefault{Project: project, Workflows: []string{}, MemoryRead: true, MemoryWrite: true}},
		"recall only": {base1164, true, map[string]any{"project_id": project},
			&config.CompanionOAuthMemberDefault{Project: project, Workflows: []string{}, MemoryRead: true}},
		"start work": {base1164, true, map[string]any{"project_id": project, "start_work": true, "budget_usd": 7},
			&config.CompanionOAuthMemberDefault{Project: project, Workflows: workflows, BudgetUSD: 7, MemoryRead: true}},
		"an entry written by hand is kept": {kept, true, map[string]any{"project_id": project, "start_work": true, "budget_usd": 900},
			&config.CompanionOAuthMemberDefault{Project: "by-hand", Workflows: []string{"only-this"}, BudgetUSD: 2}},
		"Community": {base1164, false, map[string]any{"project_id": project, "start_work": true, "budget_usd": 7}, nil},
	} {
		c.body["public_url"] = " https://v.example:8443/ "
		rec, got, raw, srv := connect1164(t, c.cfg, c.enterprise, c.body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"connector_url":"https://v.example:8443/api/v1/mcp/companion"`) {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		if !got.Enabled || got.PublicURL != "https://v.example:8443" || !reflect.DeepEqual(got.MemberDefault, c.want) {
			t.Errorf("%s: wrote %+v (entry %+v), want entry %+v", name, got, got.MemberDefault, c.want)
		}
		if !strings.Contains(raw, "# keep me") || !srv.setupSaved.Load() {
			t.Errorf("%s: a comment was lost or no restart is waiting", name)
		}
	}
}

func TestSetupApps1164_RefusalsWriteNothing(t *testing.T) {
	project, _ := project1164(t)
	ok := map[string]any{"public_url": "https://v.example", "project_id": project}
	with := func(kv ...any) map[string]any {
		m := map[string]any{}
		for k, v := range ok {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	type refusal struct {
		cfg  string
		body map[string]any
		code string
	}
	cases := map[string]refusal{
		"no project":      {base1164, with("project_id", ""), "PROJECT_REQUIRED"},
		"unknown project": {base1164, with("project_id", "ghost"), "PROJECT_UNKNOWN"},
		"no budget":       {base1164, with("start_work", true), "BUDGET_REQUIRED"},
		"negative budget": {base1164, with("start_work", true, "budget_usd", -1), "BUDGET_REQUIRED"},
		"huge budget":     {base1164, with("start_work", true, "budget_usd", 10001), "BUDGET_REQUIRED"},
		"already listed":  {base1164 + "companion:\n  oauth:\n    member_projects:\n      - project: " + project + "\n", with(), "PROJECT_LISTED"},
	}
	for _, u := range []string{"", "http://v.example", "https://localhost", "https://127.0.0.1", "https://192.168.1.4", "https://u:p@v.example",
		"https://v.example/vornik", "https://v.example?x=1", "https://v.example#f", "v.example"} {
		cases["address "+u] = refusal{base1164, with("public_url", u), "PUBLIC_URL_INVALID"}
	}
	for name, c := range cases {
		rec, _, raw, srv := connect1164(t, c.cfg, true, c.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.code) {
			t.Errorf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body.String(), c.code)
		}
		if raw != c.cfg || srv.setupSaved.Load() {
			t.Errorf("%s: a refusal wrote the config:\n%s", name, raw)
		}
	}
}

func TestSetupApps1164_ALiveSurfaceIsNotEdited(t *testing.T) {
	srv, configPath, _ := newMemoryCommitServer(t, stubMemoryValidator{})
	srv.config = &config.Config{}
	srv.config.Companion.OAuth.Enabled = true
	before, _ := os.ReadFile(configPath)
	rec := httptest.NewRecorder()
	srv.SetupConnectApps(rec, memReq(t, "/api/v1/setup/connect-apps", `{"public_url":"https://v.example"}`))
	after, _ := os.ReadFile(configPath)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "APPS_ALREADY_ON") || string(before) != string(after) {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}

// The companion endpoint tells an app that brings no credential why it finds
// no sign-in, and nobody else.
func TestSetupApps1164_OffSurfaceSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		on        bool
		path, key string
		says      bool
	}{
		"off, no credential": {false, companionMCPPath, "", true},
		"off, a bad key":     {false, companionMCPPath, "sk-bad", false},
		"off, another path":  {false, "/api/v1/tasks", "", false},
		"on":                 {true, companionMCPPath, "", false},
	} {
		req := httptest.NewRequest(http.MethodPost, c.path, nil)
		if c.key != "" {
			req.Header.Set("Authorization", "Bearer "+c.key)
		}
		rec := httptest.NewRecorder()
		AuthConfig{CompanionOAuthState: func() (bool, string) { return c.on, "https://v.example" }}.respondUnauthorizedTo(rec, req, "no")
		if got := strings.Contains(rec.Body.String(), "App sign-in is off"); got != c.says || rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d says so = %v", name, rec.Code, got)
		}
		if challenge := rec.Header().Get("WWW-Authenticate"); strings.HasPrefix(challenge, "Basic") == c.on {
			t.Errorf("%s: challenge %q", name, challenge)
		}
	}
}
