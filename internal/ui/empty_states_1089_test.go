package ui

// GitHub #1089, proposal 6 (ui-phone-first-design.md, "two empty states say
// why and point somewhere"). Found at: production (the #1089 audit: the
// account page under key authentication said only "sign in to see your
// account"; Now running with nothing running said nothing of the next run).
// Regression test at: integration (the console handlers).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
)

func TestAccountUnderAPIKeySaysWhy_1089(t *testing.T) {
	srv := NewServer()
	srv.sessionUser = func(*http.Request) string { return "" } // sessions exist; this request has none
	for _, c := range []struct {
		name, keyID, want string
	}{
		{"authenticated with a key", "akey_test", "This request used an API key"},
		{"no key", "", "sign in to see your account"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/account", nil)
		if c.keyID != "" {
			// As the auth middleware records a validated key.
			req = req.WithContext(api.ContextWithAPIKeyIDForTesting(req.Context(), c.keyID))
		}
		rec := httptest.NewRecorder()
		srv.MyAccount(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: status %d, body %q; want 401 with %q", c.name, rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
		}
	}
}

// A session wins over a key: the account page renders.
func TestAccountSessionPlusKeyRenders_1089(t *testing.T) {
	srv := NewServer()
	srv.sessionUser = func(*http.Request) string { return "user_1" }
	req := httptest.NewRequest(http.MethodGet, "/account", nil)
	req = req.WithContext(api.ContextWithAPIKeyIDForTesting(req.Context(), "akey_test"))
	rec := httptest.NewRecorder()
	srv.MyAccount(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "This request used an API key") {
		t.Errorf("a request with a session and a key got %d; the session wins", rec.Code)
	}
}

func TestLiveEmptyShowsNextScheduled_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	rec := httptest.NewRecorder()
	srv.LiveNow(rec, httptest.NewRequest(http.MethodGet, "/live", nil))
	if body := rec.Body.String(); strings.Contains(body, "Next scheduled") || !strings.Contains(body, "Nothing running") {
		t.Error("with nothing scheduled, Live keeps its empty state and names no next run")
	}

	p := srv.projectReg.GetProject("p1")
	p.Autonomy.Enabled = true
	p.Autonomy.PollInterval = "10m"
	srv.autonomyEvalRepo = &fakeAutonomyEvalRepo{rows: []*persistence.AutonomyEvaluation{
		{ProjectID: "p1", Outcome: "noop", CreatedAt: time.Now().Add(-2 * time.Minute)},
	}}
	rec = httptest.NewRecorder()
	srv.LiveNow(rec, httptest.NewRequest(http.MethodGet, "/live", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Next scheduled") || !strings.Contains(body, `href="/ui/projects/p1"`) {
		t.Error("with nothing running and p1 scheduled, Live does not name the next run and link the project")
	}
	// A request scoped to another project sees no next run of p1.
	scoped := httptest.NewRequest(http.MethodGet, "/live", nil)
	scoped = scoped.WithContext(api.ContextWithProjectScope(scoped.Context(), "other-project"))
	rec = httptest.NewRecorder()
	srv.LiveNow(rec, scoped)
	if strings.Contains(rec.Body.String(), "Next scheduled") {
		t.Error("a request scoped to another project is told p1's next run")
	}
}
