package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/listener"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1212 (operations-api-contract-design.md §7.2.3c): the companion
// page serves every signed-in console user on every install, asks which
// project, and is linked from Manage; an unknown console path is a 404
// page. Found at: production (2026-12-21: /ui/companion/ landed on the
// dashboard, and only a managed instance's owner could open the page).

// sessionBackend1212 is a session backend whose identity carries projects.
type sessionBackend1212 struct {
	role     string
	projects []string
}

func (b sessionBackend1212) Name() string { return "session" }
func (b sessionBackend1212) Authenticate(context.Context, auth.Credential) (*auth.Identity, error) {
	return &auth.Identity{Backend: "session", Projects: b.projects, Extra: map[string]any{auth.ExtraSessionRole: b.role}}, nil
}

func sessionRequest1212(method, target, role string, projects ...string) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	req.AddCookie(&http.Cookie{Name: "vornik_session", Value: "session"})
	req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("session"))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	var captured *http.Request
	api.AuthMiddleware(api.AuthConfig{Enabled: true, SessionBackend: sessionBackend1212{role: role, projects: projects}})(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = r })).ServeHTTP(httptest.NewRecorder(), req)
	return captured
}

func companionServer1212(managed bool, projects ...string) *Server {
	reg := registry.New()
	m := map[string]*registry.Project{}
	for _, p := range projects {
		m[p] = &registry.Project{ID: p}
	}
	registry.SeedForTest(reg, m)
	return NewServer(WithManagedHosting(managed), WithProjectRegistry(reg), WithWebUIBaseURL("https://vornik.example"))
}

func serve1212(s *Server, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func TestCompanionPage1212_EverySignedInUser(t *testing.T) {
	for _, tc := range []struct {
		name         string
		managed      bool
		role         string
		scope        []string
		l            listener.Name
		wantOptions  []string
		notOptions   []string
		wantSelected string
	}{
		{"a self-hosted admin sees every project, companion-* preselected", false, auth.RoleAdmin, []string{"*"}, "",
			[]string{"companion-ana", "assistant-project"}, nil, "companion-ana"},
		{"a project user sees only their projects", false, auth.RoleUser, []string{"companion-ana"}, "",
			[]string{"companion-ana"}, []string{"assistant-project", "companion-bob"}, "companion-ana"},
		{"a managed instance's owner keeps companion preselected", true, auth.RoleTenantAdmin, []string{"*"}, listener.Public,
			[]string{"companion", "companion-ana"}, nil, "companion"},
	} {
		s := companionServer1212(tc.managed, "companion", "companion-ana", "companion-bob", "assistant-project")
		if !tc.managed {
			s = companionServer1212(false, "companion-ana", "companion-bob", "assistant-project")
		}
		req := sessionRequest1212(http.MethodGet, "/companion", tc.role, tc.scope...)
		if tc.l != "" {
			req = req.WithContext(listener.With(req.Context(), tc.l))
		}
		rec := serve1212(s, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d, want 200", tc.name, rec.Code)
			continue
		}
		body := rec.Body.String()
		for _, p := range tc.wantOptions {
			if !strings.Contains(body, `<option value="`+p+`"`) {
				t.Errorf("%s: no option for %s", tc.name, p)
			}
		}
		for _, p := range tc.notOptions {
			if strings.Contains(body, `value="`+p+`"`) {
				t.Errorf("%s: offers %s, which the session may not use", tc.name, p)
			}
		}
		if !strings.Contains(body, `<option value="`+tc.wantSelected+`" selected`) {
			t.Errorf("%s: %s is not preselected", tc.name, tc.wantSelected)
		}
		if !strings.Contains(body, `id="companion-create"`) || strings.Contains(body, "sk-vornik") {
			t.Errorf("%s: no create button, or a key in the HTML", tc.name)
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Errorf("%s: Cache-Control %q", tc.name, cc)
		}
	}
}

func TestCompanionPage1212_NoProjectSaysHowToGetOne(t *testing.T) {
	s := companionServer1212(false, "assistant-project")
	user := serve1212(s, sessionRequest1212(http.MethodGet, "/companion", auth.RoleUser)).Body.String()
	if !strings.Contains(user, "Ask your operator") || strings.Contains(user, `id="companion-create"`) {
		t.Error("a user with no project is not told to ask the operator, or is shown the create button")
	}
	empty := companionServer1212(false)
	admin := serve1212(empty, sessionRequest1212(http.MethodGet, "/companion", auth.RoleAdmin, "*")).Body.String()
	if !strings.Contains(admin, "vornikctl init project --template companion companion-") || strings.Contains(admin, `id="companion-create"`) {
		t.Error("an admin with no project is not shown how to create one")
	}
}

func TestCompanionPage1212_OnlyGETAndTheSlash(t *testing.T) {
	s := companionServer1212(false, "companion-ana")
	if rec := serve1212(s, sessionRequest1212(http.MethodPost, "/companion", auth.RoleAdmin, "*")); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /companion: %d, want 405", rec.Code)
	}
	rec := serve1212(s, sessionRequest1212(http.MethodGet, "/companion/", auth.RoleAdmin, "*"))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/ui/companion" {
		t.Errorf("GET /companion/: %d to %q, want 301 to /ui/companion", rec.Code, rec.Header().Get("Location"))
	}
}

// An unknown console path is a 404 page, for an admin and for a project
// user (who used to be redirected to the inbox); "/" is unchanged.
func TestConsole1212_UnknownPathIs404(t *testing.T) {
	s := companionServer1212(false, "companion-ana")
	for _, role := range []string{auth.RoleAdmin, auth.RoleUser} {
		req := sessionRequest1212(http.MethodGet, "/no-such-page", role, "*")
		req.Header.Set("Sec-Fetch-Dest", "document") // a page load gets the console's 404 page (#1089)
		rec := serve1212(s, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `href="/ui/"`) {
			t.Errorf("%s on an unknown path: %d, want 404 with a link home", role, rec.Code)
		}
	}
	if rec := serve1212(s, sessionRequest1212(http.MethodGet, "/", auth.RoleUser, "companion-ana")); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/ui/inbox" {
		t.Errorf("a user on /: %d to %q, want the inbox redirect", rec.Code, rec.Header().Get("Location"))
	}
}

func TestManage1212_ConnectAnAssistantForEveryone(t *testing.T) {
	s := companionServer1212(false, "companion-ana")
	for _, role := range []string{auth.RoleAdmin, auth.RoleUser, auth.RoleTenantAdmin} {
		found := false
		for _, c := range s.manageCards(sessionRequest1212(http.MethodGet, "/manage", role, "*"), func(string) bool { return false }) {
			if c.Key == "companion" && c.Href == "/ui/companion" && c.Purpose != "" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no Connect an assistant card", role)
		}
	}
}

// The script sends the chosen project in its three calls, not a fixed one.
func TestCompanionPage1212_TheScriptUsesTheChosenProject(t *testing.T) {
	b, err := staticFS.ReadFile("static/companion.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{"getElementById('companion-project')", "encodeURIComponent(project())"} {
		if !strings.Contains(js, want) {
			t.Errorf("companion.js does not contain %q", want)
		}
	}
	if strings.Contains(js, "projectId=companion'") || strings.Contains(js, "projectId: 'companion'") {
		t.Error("companion.js still fixes the project to companion")
	}
}
