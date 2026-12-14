package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/api"
)

// LLD 25 F5.3 (GitHub #1031): the OAuth consent and notice pages draw with
// the console's templates, carry the console CSP with framing forbidden,
// and escape what the client named itself.
func TestRenderOAuthPage_ConsentUsesTheConsole(t *testing.T) {
	s := NewServer()
	rec := httptest.NewRecorder()
	page := api.OAuthConsentPage{Title: "Connect an app to Vornik MCP", Flow: "flow-1", App: `<script>x</script>`,
		CSRF: "tok", CSRFName: "vornik_csrf", User: "ada", Project: "proj", Rights: []string{"read memory"}}
	if err := s.RenderOAuthPage(rec, http.StatusOK, "oauth_consent.html", page); err != nil {
		t.Fatal(err)
	}
	body := rec.Body.String()
	for _, want := range []string{"/ui/static/", "Connect an app to Vornik MCP - Vornik", "Signed in as", "read memory",
		`name="flow" value="flow-1"`, `name="vornik_csrf" value="tok"`, `action="/oauth/consent"`, "&lt;script&gt;x&lt;/script&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("consent page lacks %q", want)
		}
	}
	if strings.Contains(body, "<script>x</script>") {
		t.Error("the app's self-chosen name was not escaped")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "frame-ancestors 'self'") || strings.Contains(csp, "'unsafe-inline'; img") == false {
		t.Errorf("CSP %q", csp)
	}
	if strings.Contains(strings.Split(csp, "style-src")[0], "unsafe-inline") {
		t.Errorf("script-src admits unsafe-inline: %q", csp)
	}
}

func TestRenderOAuthPage_CommunityAndMessage(t *testing.T) {
	s := NewServer()
	rec := httptest.NewRecorder()
	if err := s.RenderOAuthPage(rec, http.StatusOK, "oauth_consent.html",
		api.OAuthConsentPage{Title: "t", Flow: "f", App: "Claude", CSRF: "c", CSRFName: "n", Community: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), `name="key"`) || strings.Contains(rec.Body.String(), "Signed in as") {
		t.Error("the Community page must ask for the companion key and name no signed-in person")
	}
	rec = httptest.NewRecorder()
	if err := s.RenderOAuthPage(rec, http.StatusBadRequest, "oauth_message.html", api.OAuthMessagePage{Title: "Vornik MCP", Message: "This sign-in has expired."}); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "This sign-in has expired.") {
		t.Errorf("message page: %d", rec.Code)
	}
}

func TestRenderOAuthPage_UnknownPageWritesNothing(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := NewServer().RenderOAuthPage(rec, http.StatusOK, "admin.html", nil); err == nil {
		t.Fatal("an unknown page was rendered")
	}
	if rec.Body.Len() != 0 || rec.Header().Get("Content-Security-Policy") != "" {
		t.Error("a refused page wrote output")
	}
}

// GitHub #1032: the console consent page carries the repo-scope field when
// the approval creates the key, and shows the key's scope read-only when it
// exists.
func TestRenderOAuthPage_RepoScopeField_1032(t *testing.T) {
	s := NewServer()
	for _, tc := range []struct {
		editable bool
		want     string
	}{{true, `name="repo_scope" value="github.com/acme/x"`}, {false, "change it on your"}} {
		rec := httptest.NewRecorder()
		if err := s.RenderOAuthPage(rec, http.StatusOK, "oauth_consent.html", api.OAuthConsentPage{Title: "t", Flow: "f", App: "Claude",
			CSRF: "c", CSRFName: "n", User: "ada", Project: "p", RepoScope: "github.com/acme/x", RepoScopeEditable: tc.editable}); err != nil {
			t.Fatal(err)
		}
		if body := rec.Body.String(); !strings.Contains(body, tc.want) || !strings.Contains(body, "github.com/acme/x") {
			t.Errorf("editable=%v: page lacks %q", tc.editable, tc.want)
		}
	}
}

// GitHub #1024 (LLD 25 F4.1 A): the device sign-in's code-entry page draws
// with the console's templates, with the problem line when a code was wrong.
func TestRenderOAuthPage_DeviceEntry_1024(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := NewServer().RenderOAuthPage(rec, http.StatusOK, "oauth_consent.html", api.OAuthConsentPage{Title: "Sign in a device to Vornik MCP",
		DeviceEntry: true, Problem: "That code is wrong", CSRF: "c", CSRFName: "vornik_csrf"}); err != nil {
		t.Fatal(err)
	}
	body := rec.Body.String()
	for _, want := range []string{`action="/oauth/device"`, `name="user_code"`, "That code is wrong", `name="vornik_csrf" value="c"`} {
		if !strings.Contains(body, want) {
			t.Errorf("device page lacks %q", want)
		}
	}
	if strings.Contains(body, `name="decision"`) {
		t.Error("the code-entry page shows approve or deny")
	}
}

// GitHub #1085: the console consent page offers the member's projects as
// links and posts the shown project and its entry hash.
func TestRenderOAuthPage_MemberProjects_1085(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := NewServer().RenderOAuthPage(rec, http.StatusOK, "oauth_consent.html", api.OAuthConsentPage{Title: "t", Flow: "f", App: "Claude",
		CSRF: "c", CSRFName: "n", User: "jane", Project: "proj-j", EntryHash: "abc123",
		Projects: []api.OAuthProjectChoice{{Project: "proj-m", Link: "/oauth/consent?flow=f&project=proj-m"}, {Project: "proj-j", Current: true}}}); err != nil {
		t.Fatal(err)
	}
	body := rec.Body.String()
	for _, want := range []string{`name="project" value="proj-j"`, `name="entry_hash" value="abc123"`, `href="/oauth/consent?flow=f&amp;project=proj-m"`} {
		if !strings.Contains(body, want) {
			t.Errorf("console consent page lacks %s", want)
		}
	}
}
