package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/listener"
	"vornik.io/vornik/internal/registry"
)

// GitHub #587 (operations-api-contract-design.md §7.2.3, §7.2.3a): the
// companion page. Since #1212 (§7.2.3c) it serves every signed-in user; a
// GET-only page whose script calls the existing grant, list and revoke
// routes, so no key is ever in its HTML.

// companionPageRequest is a session with every project ("*"), as an admin's
// and a managed instance owner's are.
func companionPageRequest(role string, l listener.Name) *http.Request {
	req := sessionRequest1212(http.MethodGet, "/companion", role, "*")
	return req.WithContext(listener.With(req.Context(), l))
}

func companionServer(managed, withProject bool) *Server {
	reg := registry.New()
	if withProject {
		registry.SeedForTest(reg, map[string]*registry.Project{"companion": {ID: "companion"}})
	}
	return NewServer(WithManagedHosting(managed), WithProjectRegistry(reg), WithWebUIBaseURL("https://acme.vornik.cloud"))
}

func TestCompanionPage587_Gate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		managed bool
		role    string
		l       listener.Name
		want    int
	}{
		// #1212: every signed-in user, on every install. Minting stays gated
		// per project by the API (TestCompanionPage1212_AProjectUsersSession…).
		{"self-hosted", false, auth.RoleAdmin, listener.Public, http.StatusOK},
		{"a user session", true, auth.RoleUser, listener.Public, http.StatusOK},
		{"an admin session", true, auth.RoleAdmin, listener.Public, http.StatusOK},
		{"the operations listener", true, auth.RoleTenantAdmin, listener.Operations, http.StatusOK},
		{"the owner", true, auth.RoleTenantAdmin, listener.Public, http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		companionServer(tc.managed, true).Handler().ServeHTTP(rec, companionPageRequest(tc.role, tc.l))
		if rec.Code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestCompanionPage587_OnlyGET(t *testing.T) {
	req := sessionRequest1212(http.MethodPost, "/companion", auth.RoleTenantAdmin, "*")
	req = req.WithContext(listener.With(req.Context(), listener.Public))
	rec := httptest.NewRecorder()
	companionServer(true, true).Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /companion: %d, want 405 (the page mints nothing itself)", rec.Code)
	}
}

func TestCompanionPage587_TheOwnersPage(t *testing.T) {
	rec := httptest.NewRecorder()
	companionServer(true, true).Handler().ServeHTTP(rec, companionPageRequest(auth.RoleTenantAdmin, listener.Public))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "sk-vornik") {
		t.Fatal("the page's HTML holds a key")
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control %q, want no-store", cc)
	}
	for _, want := range []string{
		`<script src="/ui/static/companion.js"></script>`,
		"claude plugin marketplace add EaseIT-cz/vornik",
		"claude plugin install vornik-companion@vornik",
		`data-vornik-url="https://acme.vornik.cloud"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}

// The page's script calls the three existing routes with the fixed grant,
// and writes API values only through textContent.
func TestCompanionPage587_TheScript(t *testing.T) {
	b, err := staticFS.ReadFile("static/companion.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{
		"'/api/v1/companion/grant'",
		// #1212: the chosen project, not a fixed one.
		"'/api/v1/companion/keys?projectId=' + encodeURIComponent(project())",
		"'/api/v1/projects/' + encodeURIComponent(project()) + '/keys/'",
		"projectId: project(), clientKind: 'claude-code'",
		// #1222: the cap the person entered (the field defaults to 25 USD).
		"budgetCapUsd: mintCap()",
		"textContent",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("companion.js does not contain %q", want)
		}
	}
	// "skillAdmin: true": the page never grants approval rights; it may read
	// k.skillAdmin to show a key's grants (#846).
	for _, refused := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "skillAdmin: true", "localStorage", "console.log"} {
		if strings.Contains(js, refused) {
			t.Errorf("companion.js uses %q", refused)
		}
	}
}

func TestCompanionPage587_NoCompanionProject(t *testing.T) {
	rec := httptest.NewRecorder()
	companionServer(true, false).Handler().ServeHTTP(rec, companionPageRequest(auth.RoleTenantAdmin, listener.Public))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Engineering") {
		t.Error("the page does not say the Engineering template was not chosen")
	}
	if strings.Contains(body, `id="companion-create"`) {
		t.Error("the create button is shown with no companion project")
	}
}
